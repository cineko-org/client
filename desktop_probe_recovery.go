package main

import (
	"context"
	"errors"
	"time"

	"github.com/cineko-org/client/internal/logging"
	"github.com/cineko-org/probe/v2/probe"
)

// gentlePeriod is how long the scanner runs at half its rate after CGV
// answers it again.
const gentlePeriod = 5 * time.Minute

var (
	// refusedPauses are the pauses after CGV refused the scanner (403), one
	// after the other while the refusals go on. Each ends with a single read,
	// not with full scanning. The first is short because CGV was seen to
	// answer again within minutes, and nobody notices a freed seat meanwhile.
	refusedPauses = []time.Duration{3 * time.Minute, 7 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour}
	// throttledPauses are the pauses after CGV asked for fewer requests (429).
	throttledPauses = []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour}

	errRecoveryReadIncomplete = errors.New("the single read after a refusal was incomplete")
)

// scannerRecovery leads the scanner from a refusal back to full scanning.
// Only the scanner loop touches it.
type scannerRecovery struct {
	// refusals counts the refusals since the scanner last ran at its full
	// rate. One during the gentle period continues the count.
	refusals int
	// pause is the length of the current pause and pausedUntil its end.
	pause       time.Duration
	pausedUntil time.Time
	// probing holds from a refusal until a single read is answered.
	probing     bool
	gentleUntil time.Time
}

// pauseLeft returns how much of the pause after a refusal is left.
func (embedded *embeddedProbe) pauseLeft() time.Duration {
	return max(time.Until(embedded.recovery.pausedUntil), 0)
}

func (embedded *embeddedProbe) gentle() bool {
	return time.Now().Before(embedded.recovery.gentleUntil)
}

// holdsOtherScans reports whether everything but the watched dates waits: the
// catalog, seat maps, and full theater reads come in bursts of requests.
func (embedded *embeddedProbe) holdsOtherScans() bool {
	return embedded.recovery.probing || embedded.gentle()
}

// noteRefusal stops the scanner once CGV refuses or throttles it, and lets it
// go on when a scan went through.
func (embedded *embeddedProbe) noteRefusal(ctx context.Context, err error) {
	switch {
	case err == nil:
		embedded.noteAnswer(ctx)
	case errors.Is(err, probe.ErrProviderAccessBlocked):
		embedded.pauseScans(ctx, refusedPauses, err)
	case errors.Is(err, probe.ErrProviderThrottled):
		embedded.pauseScans(ctx, throttledPauses, err)
	case embedded.recovery.probing && !errors.Is(err, context.Canceled):
		// Whatever failed, the single read did not show that CGV answers.
		embedded.recovery.pausedUntil = time.Now().Add(embedded.recovery.pause)
	}
}

func (embedded *embeddedProbe) pauseScans(ctx context.Context, pauses []time.Duration, err error) {
	recovery := &embedded.recovery
	recovery.pause = pauses[min(recovery.refusals, len(pauses)-1)]
	recovery.refusals++
	recovery.probing = true
	recovery.gentleUntil = time.Time{}
	recovery.pausedUntil = time.Now().Add(recovery.pause)
	logging.WarnUnexpected(ctx, "scanner.paused", "schedule_collection", "scan_provider",
		"CGV answers the scanner", "every scan stops for a while",
		"until", recovery.pausedUntil, "refusals", recovery.refusals, "error", err.Error())
}

func (embedded *embeddedProbe) noteAnswer(ctx context.Context) {
	recovery := &embedded.recovery
	switch {
	case recovery.probing:
		recovery.probing = false
		recovery.gentleUntil = time.Now().Add(gentlePeriod)
		logging.Info(ctx, "scanner.resumed", "event", "scanner.resumed", "scenario", "schedule_collection",
			"operation", "scan_provider", "outcome", "half_rate", "refusals", recovery.refusals,
			"half_rate_until", recovery.gentleUntil)
	case !embedded.gentle():
		recovery.refusals = 0
	}
}

// probeRecovery reads one date of one watched theater to learn whether CGV
// answers again. The probe package has no read without the date list, so the
// list is read as well, and the page is opened first.
func (embedded *embeddedProbe) probeRecovery(ctx context.Context, targets map[string]*scheduleScanTarget) {
	if len(targets) == 0 {
		// Nothing watched means no steady scanning to resume. The next scan
		// somebody asks for finds out by itself.
		embedded.recovery.probing = false
		return
	}
	theaterID := sortedTheaters(targets)[0]
	target := targets[theaterID]
	dates := embedded.datesOf(theaterID, target)
	dates.cycle++
	embedded.readDates(ctx, theaterID, target, dates, 2*embedded.requestPace(), func(listed []string) []string {
		chosen := dates.next(listed, target, time.Now(), 1)
		if len(chosen) == 0 {
			chosen = listed
		}
		return chosen[:min(len(chosen), 1)]
	})
}
