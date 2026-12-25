package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/adapters/cgv"
	"github.com/cineko-org/client/internal/application"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
)

type failingMonitorServer struct{ calls int }

func (*failingMonitorServer) CanAcceptExecution() bool                  { return true }
func (*failingMonitorServer) RecordLocalSystemEvent(*clientpb.AppEvent) {}
func (s *failingMonitorServer) ExecuteAvailability(context.Context, string, *catalogpb.Showtime, bool) error {
	s.calls++
	return errors.New("provider temporarily unavailable")
}

func TestMonitorFailureDoesNotRestartEveryTick(t *testing.T) {
	server := &failingMonitorServer{}
	worker := &desktopMonitorWorker{server: server}
	runtime := &localMonitorRuntime{worker: worker, active: map[string]*localMonitorExecution{}, done: make(chan localMonitorResult, 1)}
	target := testLocalMonitorTarget("round", time.Now().Add(time.Hour))
	target.watchCancellations = true
	// Repeated catalog notifications can arrive faster than the 1-second tick.
	// A failure must not turn each notification into another browser navigation.
	for range 60 {
		runtime.startExecutions(t.Context(), []*localMonitorTarget{target})
		if len(runtime.active) != 0 {
			runtime.handleResult(t.Context(), <-runtime.done)
		}
	}
	t.Logf("60 immediate scheduler notifications, failed browser starts=%d", server.calls)
	if server.calls != 1 {
		t.Fatalf("failed browser restarted %d times; want 1 until retry deadline", server.calls)
	}
	// Once the deadline has elapsed there must be a real retry, not a stall.
	key := localMonitorTargetKey(target)
	retry := runtime.retries[key]
	retry.after = time.Now().Add(-time.Second)
	runtime.retries[key] = retry
	runtime.startExecutions(t.Context(), []*localMonitorTarget{target})
	runtime.handleResult(t.Context(), <-runtime.done)
	if server.calls != 2 || runtime.retries[key].failures != 2 {
		t.Fatalf("retry did not resume with increasing backoff: calls=%d retry=%+v", server.calls, runtime.retries[key])
	}
	if remaining := time.Until(runtime.retries[key].after); remaining < 59*time.Second {
		t.Fatalf("second failure backoff=%s; want 60s", remaining)
	}
}

func TestNewScheduleTransientFailureRetainsIntent(t *testing.T) {
	worker := &desktopMonitorWorker{}
	target := testLocalMonitorTarget("new-round", time.Now().Add(time.Hour))
	target.signal = localMonitorSignalNewSchedule
	execution := &localMonitorExecution{target: target, cancel: func() {}}
	key := localMonitorTargetKey(target)
	runtime := &localMonitorRuntime{worker: worker, active: map[string]*localMonitorExecution{key: execution}}
	runtime.handleResult(t.Context(), localMonitorResult{monitorID: target.monitorID, showtimeID: target.showtime.GetId(), signal: target.signal, execution: execution, err: errors.New("temporary provider failure")})
	if _, pending := worker.newTargets[key]; !pending {
		t.Fatal("new schedule lost after transient failure")
	}
}

func TestSharedQueryPauseRetainsNewScheduleAndUsesSharedDeadline(t *testing.T) {
	worker := &desktopMonitorWorker{}
	target := testLocalMonitorTarget("new-round", time.Now().Add(time.Hour))
	target.signal = localMonitorSignalNewSchedule
	execution := &localMonitorExecution{target: target, cancel: func() {}}
	key := localMonitorTargetKey(target)
	runtime := &localMonitorRuntime{worker: worker, active: map[string]*localMonitorExecution{key: execution}}
	paused := &bookingQueryPausedError{after: time.Now().Add(time.Minute), cause: cgv.ErrUIContractChanged}
	runtime.handleResult(t.Context(), localMonitorResult{monitorID: target.monitorID, showtimeID: target.showtime.GetId(), signal: target.signal, execution: execution, err: paused})
	if _, pending := worker.newTargets[key]; !pending {
		t.Fatal("shared pause consumed the new schedule")
	}
	if !runtime.retries[key].after.Equal(paused.after) || runtime.retries[key].failures != 0 {
		t.Fatal("queued round created a separate failure/backoff")
	}
}

// finishLook ends a look at target that started just now with err.
func finishLook(t *testing.T, runtime *localMonitorRuntime, target *localMonitorTarget, err error) string {
	t.Helper()
	key := localMonitorTargetKey(target)
	runtime.startExecution(t.Context(), key, target, true, true)
	result := <-runtime.done
	result.err = err
	runtime.handleResult(t.Context(), result)
	return key
}

func lostRace() error {
	return errors.Join(application.ErrSeatsContested, application.ErrSeatUnavailable)
}

func TestALostRaceIsLookedAtAgainWithGrowingGaps(t *testing.T) {
	_, runtime, targets := freeSeatRuntime(4)
	target := targets[2]
	key := localMonitorTargetKey(target)
	for range 2 { // new growth starts the gaps over
		seats := target.showtime.GetAvailableSeats() + 3
		runtime.worker.trackFreeSeats(targets, time.Now())
		target.showtime.SetAvailableSeats(seats)
		runtime.worker.trackFreeSeats(targets, time.Now())
		for lost, gap := range lostRaceGaps {
			finishLook(t, runtime, target, lostRace())
			if wait := time.Until(runtime.retries[key].after).Round(time.Second); wait != gap {
				t.Fatalf("look %d follows after %s, want %s", lost+1, wait, gap)
			}
			later := time.Now().Add(gap)
			if runtime.waits(target, later) || runtime.reason(target, later) != lookLostRace {
				t.Fatalf("look %d waits %t for reason %d", lost+1, runtime.waits(target, later), runtime.reason(target, later))
			}
			runtime.worker.trackFreeSeats(targets, time.Now())
		}
		for range 2 {
			finishLook(t, runtime, target, lostRace())
			if len(runtime.startable(targets)) != 4 || runtime.reason(target, time.Now()) != lookSweep {
				t.Fatal("a showtime that keeps losing does not take its ordinary turn")
			}
		}
	}
	finishLook(t, runtime, target, application.ErrSeatUnavailable)
	if _, kept := runtime.retries[key]; kept {
		t.Fatal("a look that found nothing free did not end the lost races")
	}
}

func TestLooksFollowTheirReasons(t *testing.T) {
	_, runtime, targets := freeSeatRuntime(6)
	now := time.Now()
	runtime.worker.ensureTargetState()
	for index, target := range targets {
		runtime.worker.lastTurn[localMonitorTargetKey(target)] = now.Add(time.Duration(index-10) * time.Minute)
	}
	targets[5].signal, targets[2].signal = localMonitorSignalNewSchedule, localMonitorSignalNewSchedule
	targets[4].showtime.SetAvailableSeats(43)
	targets[1].showtime.SetAvailableSeats(43)
	runtime.worker.trackFreeSeats(targets, now)
	runtime.worker.freeSeats[localMonitorTargetKey(targets[1])] = &freeSeatTrend{latest: 43, lowest: 40, missed: missedInRefusal}
	runtime.setRetry(localMonitorTargetKey(targets[3]), localMonitorRetry{lost: 1})
	runtime.setRetry(openingDateKey(targets[2]), localMonitorRetry{closed: true})
	candidates := append([]*localMonitorTarget(nil), targets...)
	for turn, want := range []int{5, 4, 3, 2, 1, 0} {
		index, urgent := runtime.nextCandidate(candidates, true)
		if index < 0 || candidates[index] != targets[want] || urgent != (turn < 3) {
			t.Fatalf("turn %d: candidate %d of %d, urgent %t; want target %d", turn, index, len(candidates), urgent, want)
		}
		candidates = append(candidates[:index], candidates[index+1:]...)
	}
}

func TestALostRaceKeepsTheNewSchedule(t *testing.T) {
	runtime := newRotationRuntime(&roundServer{}, 1)
	target := rotationTargets(1)[0]
	target.watchCancellations, target.signal = false, localMonitorSignalNewSchedule
	key := finishLook(t, runtime, target, lostRace())
	if _, pending := runtime.worker.newTargets[key]; !pending || len(runtime.startable([]*localMonitorTarget{target})) != 1 {
		t.Fatal("the opening was over after one lost race")
	}
}

func TestOneLookAsksForAllOpeningsOfAClosedDate(t *testing.T) {
	runtime := newRotationRuntime(&roundServer{}, 2)
	targets := rotationTargets(4)
	runtime.worker.ensureTargetState()
	openedAt := time.Now().Add(-time.Minute)
	for index, target := range targets {
		day := int32(24)
		if index == 3 {
			day = 25
		}
		target.showtime.SetIdentity(testSeatPageShowtime(day).GetIdentity())
		target.signal = localMonitorSignalNewSchedule
		runtime.worker.newTargets[localMonitorTargetKey(target)] = openedAt
	}
	finishLook(t, runtime, targets[0], application.ErrBookingNotOpen)
	if candidates := runtime.startable(targets); len(candidates) != 1 || candidates[0] != targets[3] {
		t.Fatalf("%d showtimes are asked for beside the closed date, want the other date", len(candidates))
	}
	date := openingDateKey(targets[0])
	if wait := time.Until(runtime.retries[date].after).Round(time.Second); wait != closedDateInterval {
		t.Fatalf("the date waits %s, want %s", wait, closedDateInterval)
	}
	due := runtime.retries[date]
	due.after = time.Now()
	runtime.setRetry(date, due)
	index, urgent := runtime.nextCandidate(targets[:3], true)
	if index != 1 || urgent {
		t.Fatalf("candidate %d asks for the date, urgent %t; want another showtime in the sweep", index, urgent)
	}
	// One date at a time.
	finishLook(t, runtime, targets[1], errors.New("the page did not load"))
	if index, _ := runtime.nextCandidate(targets[:3], true); index >= 0 {
		t.Fatalf("candidate %d asks again at once", index)
	}
	if !runtime.waits(targets[1], time.Now()) || runtime.waits(targets[2], time.Now()) {
		t.Fatal("a broken page holds up the showtime it broke for, and no other")
	}
	// Listed after the date was found closed, or freed seats since: a new sign.
	runtime.worker.newTargets[localMonitorTargetKey(targets[1])] = time.Now()
	if got := runtime.reason(targets[1], time.Now()); got != lookOpening {
		t.Fatalf("a new opening of the date is looked at for reason %d", got)
	}
	runtime.worker.trackFreeSeats(targets, time.Now())
	targets[2].showtime.SetAvailableSeats(600)
	runtime.worker.trackFreeSeats(targets, time.Now())
	if got := runtime.reason(targets[2], time.Now()); got != lookFreed {
		t.Fatalf("an opening that freed seats is looked at for reason %d", got)
	}
	finishLook(t, runtime, targets[1], application.ErrSeatUnavailable)
	if got := runtime.reason(targets[0], time.Now()); got != lookOpening || runtime.waits(targets[0], time.Now()) {
		t.Fatalf("the date takes bookings, and its other opening is looked at for reason %d", got)
	}
}

func TestADateThatOpensHoursLaterIsNoticedAtOnce(t *testing.T) {
	runtime := newRotationRuntime(&roundServer{}, 2)
	targets := rotationTargets(4)
	runtime.worker.ensureTargetState()
	for index, target := range targets {
		target.showtime.SetIdentity(testSeatPageShowtime(int32(24 + index/2)).GetIdentity())
		target.signal = localMonitorSignalNewSchedule
		runtime.worker.newTargets[localMonitorTargetKey(target)] = time.Now().Add(-5 * time.Hour)
	}
	finishLook(t, runtime, targets[0], application.ErrBookingNotOpen)
	finishLook(t, runtime, targets[2], application.ErrBookingNotOpen)
	finishLook(t, runtime, targets[0], application.ErrBookingNotOpen)
	// Two loads a minute for both dates together.
	for _, test := range []struct {
		asked time.Duration
		want  bool
	}{{lateDateInterval - time.Second, false}, {lateDateInterval, true}} {
		for _, target := range targets {
			date := runtime.retries[openingDateKey(target)]
			date.after = time.Now()
			runtime.setRetry(openingDateKey(target), date)
		}
		runtime.closedDateAsked = time.Now().Add(-test.asked)
		if index, _ := runtime.nextCandidate(targets, true); index >= 0 != test.want {
			t.Fatalf("candidate %d is asked for %s after the last closed date", index, test.asked)
		}
	}
	finishLook(t, runtime, targets[2], application.ErrSeatUnavailable)
	for index, target := range []*localMonitorTarget{targets[0], targets[1], targets[3]} {
		if got := runtime.reason(target, time.Now()); got != lookOpening || runtime.waits(target, time.Now()) {
			t.Fatalf("one date opened, and opening %d is looked at for reason %d", index, got)
		}
	}
}

func TestAnOpeningThatStaysClosedWaitsLonger(t *testing.T) {
	runtime := newRotationRuntime(&roundServer{}, 1)
	target := rotationTargets(1)[0]
	target.watchCancellations, target.signal = false, localMonitorSignalNewSchedule
	key := localMonitorTargetKey(target)
	for _, test := range []struct{ opened, want time.Duration }{
		{openingRetryWindow - time.Minute, closedDateInterval}, {openingRetryWindow - time.Minute, closedDateInterval},
		{openingRetryWindow, lateDateInterval}, {lateDateWindow - time.Minute, lateDateInterval},
		{lateDateWindow, 30 * time.Second}, {lateDateWindow, time.Minute},
	} {
		runtime.worker.ensureTargetState()
		openedAt := time.Now().Add(-test.opened)
		runtime.worker.newTargets[key] = openedAt
		finishLook(t, runtime, target, application.ErrBookingNotOpen)
		if !runtime.worker.newTargets[key].Equal(openedAt) {
			t.Fatal("the opening was forgotten or dated anew")
		}
		if got := time.Until(runtime.retryOf(target).after).Round(time.Second); got != test.want {
			t.Fatalf("a showtime listed %s ago waits %s, want %s", test.opened, got, test.want)
		}
	}
}

func TestOnlyLaterSignalsEndABackoff(t *testing.T) {
	_, runtime, targets := freeSeatRuntime(2)
	target := targets[1]
	observe := func(seats int32) {
		target.showtime.SetAvailableSeats(seats)
		runtime.worker.trackFreeSeats(targets, time.Now())
	}
	observe(43)
	key := finishLook(t, runtime, target, cgv.ErrUIContractChanged)
	observe(43)
	if runtime.worker.freedSeats(target) != 3 || len(runtime.startable(targets)) != 1 {
		t.Fatal("the seats the broken look was for ended its own backoff")
	}
	observe(44)
	if candidates := runtime.startable(targets); len(candidates) != 2 {
		t.Fatal("seats freed since then wait for the backoff")
	}
	finishLook(t, runtime, target, application.ErrBookingNotOpen)
	runtime.worker.newTargets[key], target.signal = time.Now(), localMonitorSignalNewSchedule
	if len(runtime.startable(targets)) != 2 {
		t.Fatal("a showtime listed again waits for its old backoff")
	}
}

func TestACanceledLookKeepsItsSignals(t *testing.T) {
	_, runtime, targets := freeSeatRuntime(3)
	target := targets[1]
	key := localMonitorTargetKey(target)
	signals := func() {
		t.Helper()
		if _, pending := runtime.worker.newTargets[key]; !pending || runtime.worker.freedSeats(target) != 3 {
			t.Fatalf("new schedule kept %t, freed seats %d", pending, runtime.worker.freedSeats(target))
		}
	}
	target.signal = localMonitorSignalNewSchedule
	target.showtime.SetAvailableSeats(43)
	runtime.worker.trackFreeSeats(targets, time.Now())
	finishLook(t, runtime, target, context.Canceled)
	signals()
	if len(runtime.startable(targets)) != 2 {
		t.Fatal("a canceled look starts again without a pause")
	}
	runtime.startExecution(t.Context(), key, target, true, true)
	runtime.removeStaleExecutions(nil)
	signals()
	runtime.startExecution(t.Context(), key, target, false, true)
	if !runtime.releaseHeldTab() {
		t.Fatal("the held tab was not released")
	}
	signals()
	// A tab that stayed on the showtime for long has read its seats.
	runtime.startExecution(t.Context(), key, target, false, true)
	runtime.active[key].startedAt = time.Now().Add(-heldTabReadAfter)
	runtime.cancelAll()
	if _, pending := runtime.worker.newTargets[key]; pending || runtime.worker.freedSeats(target) != 0 {
		t.Fatal("a showtime that was watched for a minute is new again")
	}
}
