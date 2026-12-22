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
	// scannerPauses are the pauses after CGV refused (403) or throttled (429)
	// the scanner, one after the other while that goes on. Each ends with a
	// single read, not with full scanning. They are not shorter for a refusal,
	// although nobody notices a freed seat meanwhile: the probe reports a
	// refused exit, which may come back with another address, and asking again
	// soon from there would be dodging the refusal.
	scannerPauses = []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour}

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
	case errors.Is(err, probe.ErrProviderAccessBlocked), errors.Is(err, probe.ErrProviderThrottled):
		embedded.pauseScans(ctx, err)
	case embedded.recovery.probing && !errors.Is(err, context.Canceled):
		// Whatever failed, the single read did not show that CGV answers.
		embedded.recovery.pausedUntil = time.Now().Add(embedded.recovery.pause)
	}
}

func (embedded *embeddedProbe) pauseScans(ctx context.Context, err error) {
	recovery := &embedded.recovery
	recovery.pause = scannerPauses[min(recovery.refusals, len(scannerPauses)-1)]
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
