package main

import (
	"context"
	"sync"
	"time"

	"github.com/cineko-org/client/internal/logging"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
)

const (
	// scannerSilentAfter is how long no watched date may go unread before
	// people are told. Freed seats last about 43 seconds, so by then some
	// have come and gone unseen.
	scannerSilentAfter = 90 * time.Second
	// scannerSilenceCheck is how often the silence is measured. The scanner
	// loop cannot do it, because it waits for the scan that may hang.
	scannerSilenceCheck = 5 * time.Second
)

// scannerSilence notices when the watched dates are no longer read, for
// whatever reason, and reports each such incident once and its end once.
type scannerSilence struct {
	mu sync.Mutex
	// since is the last read of a watched date, or when watching began. It
	// is zero while no monitor is active.
	since    time.Time
	reported bool
	// tell passes a report on to people. Nil only logs it.
	tell func(silent bool)
}

func (silence *scannerSilence) tellTo(tell func(silent bool)) {
	silence.mu.Lock()
	silence.tell = tell
	silence.mu.Unlock()
}

// watching starts and ends the measurement with the active monitors.
func (silence *scannerSilence) watching(active bool, now time.Time) {
	silence.mu.Lock()
	defer silence.mu.Unlock()
	switch {
	case !active:
		silence.since, silence.reported = time.Time{}, false
	case silence.since.IsZero():
		silence.since = now
	}
}

// heard notes that a watched date was read.
func (silence *scannerSilence) heard(ctx context.Context, now time.Time) {
	silence.mu.Lock()
	since, recovered, tell := silence.since, silence.reported, silence.tell
	silence.since, silence.reported = now, false
	silence.mu.Unlock()
	if !recovered {
		return
	}
	logging.Info(ctx, "scanner.watch.recovered", "event", "scanner.watch.recovered", "scenario", "schedule_collection",
		"operation", "watch_dates", "outcome", "recovered", "silent_ms", now.Sub(since).Milliseconds())
	if tell != nil {
		tell(false)
	}
}

// check reports a silence that has lasted too long.
func (silence *scannerSilence) check(ctx context.Context, now time.Time) {
	silence.mu.Lock()
	since, tell := silence.since, silence.tell
	starts := !silence.reported && !since.IsZero() && now.Sub(since) >= scannerSilentAfter
	silence.reported = silence.reported || starts
	silence.mu.Unlock()
	if !starts {
		return
	}
	logging.WarnUnexpected(ctx, "scanner.watch.silent", "schedule_collection", "watch_dates",
		"a watched date read every "+scannerSilentAfter.String(), "no watched date was read; freed seats go unnoticed",
		"last_read_at", since)
	if tell != nil {
		tell(true)
	}
}

func (silence *scannerSilence) run(ctx context.Context) {
	ticker := time.NewTicker(scannerSilenceCheck)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			silence.check(ctx, now)
		}
	}
}

// announceScannerSilence tells everyone with an active monitor that the
// scanner stopped or resumed watching, in the app and through their webhooks.
// It uses the kind the webhook settings offer for a search that stopped.
func (runtimes *userRuntimes) announceScannerSilence(silent bool) {
	for _, runtime := range runtimes.live() {
		if !runtime.server.HasActiveMonitors(runtimes.ctx) {
			continue
		}
		event := scannerSilenceEvent(runtime.userID, silent)
		runtime.server.RecordLocalSystemEvent(event)
		if err := runtime.hooks.Publish(runtimes.ctx, event); err != nil {
			logging.Warn(runtimes.ctx, "Scanner notification was not queued", "event", "scanner.watch.notify_failed",
				"user_hash", userHash(runtime.userID), "error", err.Error())
		}
	}
}

func scannerSilenceEvent(userID string, silent bool) *clientpb.AppEvent {
	if silent {
		return desktopErrorEvent(userID, "monitor.failed",
			"상영 일정을 90초 넘게 읽지 못했습니다. 다시 읽을 때까지 취소된 자리를 찾지 못합니다.")
	}
	event := desktopErrorEvent(userID, "monitor.failed", "상영 일정을 다시 읽고 있습니다.")
	event.SetSuccess(&clientpb.EventSuccess{})
	return event
}
