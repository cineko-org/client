package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/cineko-org/client/internal/adapters/cgv"
	"github.com/cineko-org/client/internal/application"
	"github.com/cineko-org/client/internal/logging"
)

const (
	// CGV lists a showtime before it takes bookings for its date, by minutes or
	// by hours. One look asks for all openings of a date, and one every
	// closedDateInterval for all dates of a person. After openingRetryWindow
	// the looks go on every lateDateInterval, which costs CGV two loads a
	// minute: the good seats go in the first minutes, whenever those come.
	// After lateDateWindow the date waits longer each time, like any other
	// closed showtime.
	closedDateInterval = 15 * time.Second
	openingRetryWindow = 10 * time.Minute
	lateDateInterval   = 30 * time.Second
	lateDateWindow     = 48 * time.Hour
	// canceledLookRetry keeps a look whose browser went away from starting
	// over and over while the browser is replaced.
	canceledLookRetry = 5 * time.Second
	// heldTabReadAfter is when a tab that stays on its showtime has certainly
	// read the seats it was opened for.
	heldTabReadAfter = time.Minute
)

// lostRaceGaps are the waits before the looks that follow lost races in a row.
// Others who lost the same race give seats back within seconds. After the last
// one the showtime takes its turn in the sweep until it frees seats again.
var lostRaceGaps = []time.Duration{0, 5 * time.Second, 15 * time.Second, 45 * time.Second}

// localMonitorRetry keeps one showtime, or the openings of one closed date,
// from being opened before after.
type localMonitorRetry struct {
	after time.Time
	// since is when the look that caused the wait started. Only what happened
	// later can end the wait early.
	since    time.Time
	failures int
	// lost counts the races for seats that the showtime lost in a row.
	lost int
	// closed marks a date that CGV did not take bookings for.
	closed bool
}

// lookReason says why a showtime is looked at, the most pressing first.
type lookReason int

const (
	// lookOpening is the first look at a newly opened schedule.
	lookOpening lookReason = iota
	// lookFreed follows free seats that just grew.
	lookFreed
	// lookLostRace follows a race that someone faster won.
	lookLostRace
	// lookClosedDate asks again whether CGV takes bookings for a date.
	lookClosedDate
	// lookMissed reads seats freed while CGV refused the browser.
	lookMissed
	lookSweep
)

// urgent reports whether the look cannot wait for a turn in the sweep.
func (reason lookReason) urgent() bool { return reason <= lookLostRace }

func (runtime *localMonitorRuntime) reason(target *localMonitorTarget, now time.Time) lookReason {
	retry := runtime.retryOf(target)
	freed, grewAt := runtime.worker.urgentGrowth(target, now)
	switch {
	case target.signal == localMonitorSignalNewSchedule && !retry.closed && retry.lost == 0:
		return lookOpening
	case freed > 0 && (!retry.closed || grewAt.After(retry.since)):
		return lookFreed
	case retry.lost > 0 && retry.lost <= len(lostRaceGaps):
		return lookLostRace
	case retry.closed:
		return lookClosedDate
	case runtime.worker.missedGrowth(target):
		return lookMissed
	default:
		return lookSweep
	}
}

// retryOf returns what holds the showtime back. An opening shares the wait of
// its date, unless it was listed after the date was found closed.
func (runtime *localMonitorRuntime) retryOf(target *localMonitorTarget) localMonitorRetry {
	key := localMonitorTargetKey(target)
	retry := runtime.retries[key]
	if target.signal != localMonitorSignalNewSchedule {
		return retry
	}
	listedAt := runtime.worker.newTargets[key]
	if listedAt.After(retry.since) {
		retry = localMonitorRetry{}
	}
	date := runtime.retries[openingDateKey(target)]
	if !date.closed || listedAt.After(date.since) {
		return retry
	}
	if retry.after.After(date.after) {
		date.after = retry.after
	}
	return date
}

// openingDateKey names the theater and service date of a showtime among the
// retries.
func openingDateKey(target *localMonitorTarget) string {
	identity := target.showtime.GetIdentity().GetCgv()
	date := identity.GetScheduleDate()
	if date == nil {
		return "date\x00" + localMonitorTargetKey(target)
	}
	return fmt.Sprintf("date\x00%s\x00%04d-%02d-%02d", identity.GetSiteNo(), date.GetYear(), date.GetMonth(), date.GetDay())
}

// waits reports whether the showtime has to wait for its retry. Seats freed
// since the failed look are worth a look at once: the failure says nothing
// about them.
func (runtime *localMonitorRuntime) waits(target *localMonitorTarget, now time.Time) bool {
	retry := runtime.retryOf(target)
	if !now.Before(retry.after) {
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
// takes to open it, for which all openings of the date wait.
func (runtime *localMonitorRuntime) backOff(ctx context.Context, key string, result localMonitorResult) {
	unavailable := errors.Is(result.err, application.ErrSeatUnavailable)
	notOpen := errors.Is(result.err, application.ErrBookingNotOpen)
	if !unavailable {
		runtime.worker.restoreNewSchedule(result.execution)
	}
	if !unavailable && !notOpen {
		runtime.worker.restoreFreedSeats(result.execution)
	}
	closedDate := notOpen && result.signal == localMonitorSignalNewSchedule
	if closedDate {
		delete(runtime.retries, key)
		key = openingDateKey(result.execution.target)
	}
	now := time.Now()
	retry := runtime.retries[key]
	retry.since, retry.closed = result.execution.startedAt, closedDate
	listedFor := now.Sub(result.execution.openedAt)
	delay := closedDateWait(listedFor)
	if !closedDate || listedFor >= lateDateWindow {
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

// closedDateWait is the time between two looks at a closed date whose showtime
// was listed listedFor ago.
func closedDateWait(listedFor time.Duration) time.Duration {
	if listedFor < openingRetryWindow {
		return closedDateInterval
	}
	return lateDateInterval
}

// closedDateDue reports whether a closed date may be asked for now, whichever
// date the look before asked for.
func (runtime *localMonitorRuntime) closedDateDue(target *localMonitorTarget, now time.Time) bool {
	listedFor := now.Sub(runtime.worker.newTargets[localMonitorTargetKey(target)])
	return now.Sub(runtime.closedDateAsked) >= closedDateWait(listedFor)
}

// datesOpened ends the wait of every closed date of the theater after a look
// at target got as far as the seats: CGV opens the dates of a week together,
// so the others are looked at as the openings they are.
func (runtime *localMonitorRuntime) datesOpened(target *localMonitorTarget) {
	date := openingDateKey(target)
	if !runtime.retries[date].closed {
		return
	}
	theater := date[:strings.LastIndex(date, "\x00")+1]
	maps.DeleteFunc(runtime.retries, func(key string, _ localMonitorRetry) bool {
		return strings.HasPrefix(key, theater)
	})
}

// lookAgain has the showtime of a lost race looked at again after the next of
// lostRaceGaps: other seats can still be free, and nothing but another look
// tells. Seats freed since the last race start the gaps over.
func (runtime *localMonitorRuntime) lookAgain(ctx context.Context, key string, result localMonitorResult) {
	retry := localMonitorRetry{since: result.execution.startedAt, lost: runtime.retries[key].lost + 1}
	if result.execution.freed > 0 {
		retry.lost = 1
	}
	if retry.lost > len(lostRaceGaps) {
		runtime.setRetry(key, retry)
		return
	}
	runtime.worker.restoreNewSchedule(result.execution)
	gap := lostRaceGaps[retry.lost-1]
	retry.after = time.Now().Add(gap)
	runtime.setRetry(key, retry)
	logMonitorRetry(ctx, result, retry, gap)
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
// that did not read the seats.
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
