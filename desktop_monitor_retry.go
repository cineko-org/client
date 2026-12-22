package main

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/cineko-org/client/internal/adapters/cgv"
	"github.com/cineko-org/client/internal/application"
	"github.com/cineko-org/client/internal/logging"
)

const (
	// contestedLookLimit is how many looks a showtime gets at once within
	// contestedLookWindow after it lost seats to someone faster.
	contestedLookLimit  = 3
	contestedLookWindow = time.Minute
	// CGV lists a showtime shortly before it takes bookings for it. For
	// openingRetryWindow after the listing it is asked every
	// openingRetryInterval, afterwards like any other closed showtime.
	openingRetryInterval = 10 * time.Second
	openingRetryWindow   = 10 * time.Minute
	// canceledLookRetry keeps a look whose browser went away from starting
	// over and over while the browser is replaced.
	canceledLookRetry = 5 * time.Second
	// heldTabReadAfter is when a tab that stays on its showtime has certainly
	// read the seats it was opened for.
	heldTabReadAfter = time.Minute
)

// localMonitorRetry keeps one showtime from being opened before after.
type localMonitorRetry struct {
	after time.Time
	// since is when the look that caused the wait started. Only what happened
	// later can end the wait early.
	since    time.Time
	failures int
}

// waits reports whether the showtime has to wait for its retry. Seats freed
// and an opening since the failed look are worth a look at once: the failure
// says nothing about them.
func (runtime *localMonitorRuntime) waits(target *localMonitorTarget, now time.Time) bool {
	key := localMonitorTargetKey(target)
	retry := runtime.retries[key]
	if !now.Before(retry.after) || runtime.worker.newTargets[key].After(retry.since) {
		return false
	}
	_, grewAt := runtime.worker.urgentGrowth(target, now)
	return !grewAt.After(retry.since)
}

func (runtime *localMonitorRuntime) setRetry(key string, retry localMonitorRetry) {
	if runtime.retries == nil {
		runtime.retries = make(map[string]localMonitorRetry)
	}
	runtime.retries[key] = retry
}

// backOff has a showtime wait after a look that failed or found it closed. A
// failure must not consume a newly opened schedule, nor must the time CGV
// takes to open it.
func (runtime *localMonitorRuntime) backOff(ctx context.Context, key string, result localMonitorResult) {
	unavailable := errors.Is(result.err, application.ErrSeatUnavailable)
	notOpen := errors.Is(result.err, application.ErrBookingNotOpen)
	if !unavailable {
		runtime.worker.restoreNewSchedule(result.execution)
	}
	if !unavailable && !notOpen {
		runtime.worker.restoreFreedSeats(result.execution)
	}
	now := time.Now()
	retry := runtime.retries[key]
	retry.since = result.execution.startedAt
	delay := openingRetryInterval
	if !notOpen || result.signal != localMonitorSignalNewSchedule || now.Sub(result.execution.openedAt) >= openingRetryWindow {
		retry.failures++
		delay = min(30*time.Second*time.Duration(1<<min(retry.failures-1, 5)), 15*time.Minute)
	}
	retry.after = now.Add(delay)
	runtime.setRetry(key, retry)
	logMonitorRetry(ctx, result, retry, delay)
	if errors.Is(result.err, cgv.ErrAuthenticationRequired) {
		if reporter, ok := runtime.worker.server.(interface{ NotifyBookingPreparationFailed(error, bool) }); ok {
			reporter.NotifyBookingPreparationFailed(result.err, true)
		}
	}
}

// lookAgain sends the showtime of a lost race back to the front: other seats
// can still be free, and nothing but another look tells. Past the limit the
// next one waits until the window has room again.
func (runtime *localMonitorRuntime) lookAgain(ctx context.Context, key string, result localMonitorResult) {
	runtime.worker.restoreSignals(result.execution)
	runtime.worker.contested[key] = struct{}{}
	now := time.Now()
	recent := slices.DeleteFunc(runtime.contestedLooks[key], func(at time.Time) bool {
		return now.Sub(at) >= contestedLookWindow
	})
	next := now
	if len(recent) >= contestedLookLimit {
		next = recent[len(recent)-contestedLookLimit].Add(contestedLookWindow)
	}
	if runtime.contestedLooks == nil {
		runtime.contestedLooks = make(map[string][]time.Time)
	}
	runtime.contestedLooks[key] = append(recent, next)
	retry := localMonitorRetry{after: next, since: result.execution.startedAt}
	runtime.setRetry(key, retry)
	logMonitorRetry(ctx, result, retry, next.Sub(now))
}

func logMonitorRetry(ctx context.Context, result localMonitorResult, retry localMonitorRetry, delay time.Duration) {
	logging.Info(ctx, "monitor.execution.retry.scheduled", "event", "monitor.execution.retry.scheduled",
		"scenario", "booking_monitoring", "monitor_id", result.monitorID, "showtime_id", result.showtimeID,
		"retry_at", retry.after, "retry_after_ms", delay.Milliseconds(), "failures", retry.failures)
}

// cancelExecution ends an execution before its look did. What the look was
// for is still unread then, unless its tab stayed long enough.
func (runtime *localMonitorRuntime) cancelExecution(key string, execution *localMonitorExecution, reason string) {
	execution.cancel()
	if !execution.holdsTab() || time.Since(execution.startedAt) < heldTabReadAfter {
		runtime.worker.restoreSignals(execution)
	}
	logMonitorCancellation(execution.target, reason)
	delete(runtime.active, key)
}

// restoreSignals gives a showtime back what made its look urgent, after a look
// that did not read the seats or lost them.
func (worker *desktopMonitorWorker) restoreSignals(execution *localMonitorExecution) {
	worker.restoreNewSchedule(execution)
	worker.restoreFreedSeats(execution)
}

func (worker *desktopMonitorWorker) restoreNewSchedule(execution *localMonitorExecution) {
	worker.ensureTargetState()
	if key := localMonitorTargetKey(execution.target); key != "" && execution.target.signal == localMonitorSignalNewSchedule {
		worker.newTargets[key] = execution.openedAt
	}
}
