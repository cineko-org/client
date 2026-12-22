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

func TestALostRaceIsLookedAtAgainAtOnceButNotForever(t *testing.T) {
	_, runtime, targets := freeSeatRuntime(4)
	target := targets[2]
	target.showtime.SetAvailableSeats(43)
	runtime.worker.trackFreeSeats(targets, time.Now())
	lost := errors.Join(application.ErrSeatsContested, application.ErrSeatUnavailable)
	for repeat := range contestedLookLimit {
		finishLook(t, runtime, target, lost)
		if got := runtime.worker.freedSeats(target); got != 3 {
			t.Fatalf("freed seats after a lost race = %d, want 3", got)
		}
		candidates := runtime.startable(targets)
		if index, urgent := runtime.nextCandidate(candidates, true); len(candidates) != 4 || candidates[index] != target || !urgent {
			t.Fatalf("repeat %d: opened %s, urgent %t", repeat+1, candidates[index].showtime.GetId(), urgent)
		}
	}
	key := finishLook(t, runtime, target, lost)
	if len(runtime.startable(targets)) != 3 {
		t.Fatal("the showtime was sent back a fourth time within a minute")
	}
	if remaining := time.Until(runtime.retries[key].after); remaining < contestedLookWindow-time.Second || remaining > contestedLookWindow {
		t.Fatalf("the next look waits %s, want the rest of the minute", remaining)
	}
	// A quiet minute gives the showtime its immediate looks back.
	for index := range runtime.contestedLooks[key] {
		runtime.contestedLooks[key][index] = time.Now().Add(-contestedLookWindow)
	}
	finishLook(t, runtime, target, lost)
	if len(runtime.startable(targets)) != 4 {
		t.Fatal("the limit outlasted its window")
	}
}

func TestALostRaceKeepsTheNewSchedule(t *testing.T) {
	runtime := newRotationRuntime(&roundServer{}, 1)
	target := rotationTargets(1)[0]
	target.watchCancellations, target.signal = false, localMonitorSignalNewSchedule
	key := finishLook(t, runtime, target, errors.Join(application.ErrSeatsContested, application.ErrSeatUnavailable))
	if _, pending := runtime.worker.newTargets[key]; !pending || len(runtime.startable([]*localMonitorTarget{target})) != 1 {
		t.Fatal("the opening was over after one lost race")
	}
}

func TestAnOpeningIsAskedOftenUntilCGVTakesBookings(t *testing.T) {
	for _, watching := range []bool{true, false} {
		runtime := newRotationRuntime(&roundServer{}, 1)
		target := rotationTargets(1)[0]
		target.watchCancellations, target.signal = watching, localMonitorSignalNewSchedule
		key := localMonitorTargetKey(target)
		wait := func(opened time.Duration) time.Duration {
			runtime.worker.ensureTargetState()
			openedAt := time.Now().Add(-opened)
			runtime.worker.newTargets[key] = openedAt
			finishLook(t, runtime, target, application.ErrBookingNotOpen)
			if !runtime.worker.newTargets[key].Equal(openedAt) {
				t.Fatal("the opening was forgotten or dated anew")
			}
			return time.Until(runtime.retries[key].after).Round(time.Second)
		}
		for range 3 {
			if got := wait(openingRetryWindow - time.Minute); got != openingRetryInterval {
				t.Fatalf("a new showtime waits %s, want %s", got, openingRetryInterval)
			}
		}
		for _, want := range []time.Duration{30 * time.Second, time.Minute} {
			if got := wait(openingRetryWindow); got != want {
				t.Fatalf("a showtime that stays closed waits %s, want %s", got, want)
			}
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
	runtime.worker.newTargets[key] = time.Now()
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
