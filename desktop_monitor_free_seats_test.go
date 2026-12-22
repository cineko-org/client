package main

import (
	"errors"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/application"
)

// freeSeatRuntime rotates targets that start with the same free seats, as
// showtimes whose unpopular rows never sell out do.
func freeSeatRuntime(count int) (*roundServer, *localMonitorRuntime, []*localMonitorTarget) {
	server := &roundServer{result: application.ErrSeatUnavailable}
	runtime := newRotationRuntime(server, 1)
	targets := rotationTargets(count)
	for _, target := range targets {
		target.showtime.SetAvailableSeats(40)
	}
	runtime.worker.trackFreeSeats(targets, time.Now())
	return server, runtime, targets
}

func anyTarget(*localMonitorTarget) bool { return true }

func openNext(t *testing.T, server *roundServer, runtime *localMonitorRuntime, targets []*localMonitorTarget) string {
	t.Helper()
	runtime.startExecutions(t.Context(), targets)
	runtime.handleResult(t.Context(), <-runtime.done)
	opened := server.openedShowtimes()
	return opened[len(opened)-1]
}

func TestMonitorOpensAShowtimeThatFreedSeatsBeforeItsTurn(t *testing.T) {
	server, runtime, targets := freeSeatRuntime(20)
	targets[15].showtime.SetAvailableSeats(43)
	runtime.worker.trackFreeSeats(targets, time.Now())
	if got := openNext(t, server, runtime, targets); got != targets[15].showtime.GetId() {
		t.Fatalf("opened %s first, want the showtime that freed three seats", got)
	}
	runtime.worker.trackFreeSeats(targets, time.Now())
	if got := openNext(t, server, runtime, targets); got == targets[15].showtime.GetId() {
		t.Fatal("the same freed seats were looked at twice")
	}
}

func TestMonitorPrefersEnoughFreedSeatsThenTheLatest(t *testing.T) {
	_, runtime, targets := freeSeatRuntime(6)
	start := time.Now()
	for index, change := range []struct {
		target int
		seats  int32
	}{{1, 44}, {2, 43}, {3, 41}} {
		targets[change.target].showtime.SetAvailableSeats(change.seats)
		runtime.worker.trackFreeSeats(targets, start.Add(time.Duration(index+1)*time.Second))
	}
	// Four freed seats are worth no more to a party of three than three.
	if got := runtime.worker.mostFreedSeats(targets, start.Add(4*time.Second), anyTarget); got != 2 {
		t.Fatalf("chose target %d, want 2: enough for the party and freed later than target 1", got)
	}
}

func TestSeatsTakenAndGivenBackCountAsFreed(t *testing.T) {
	_, runtime, targets := freeSeatRuntime(2)
	for _, seats := range []int32{37, 40} {
		targets[1].showtime.SetAvailableSeats(seats)
		runtime.worker.trackFreeSeats(targets, time.Now())
	}
	if got := runtime.worker.freedSeats(targets[1]); got != 3 {
		t.Fatalf("freed seats = %d, want 3", got)
	}
	runtime.worker.trackFreeSeats(targets[:1], time.Now())
	if got := runtime.worker.freedSeats(targets[1]); got != 0 {
		t.Fatalf("a removed target still has %d freed seats", got)
	}
}

func TestFreedSeatsDoNotStarveTheRotation(t *testing.T) {
	server, runtime, targets := freeSeatRuntime(4)
	runtime.capacity = 2
	seats := int32(40)
	for range 12 {
		seats++
		targets[0].showtime.SetAvailableSeats(seats)
		runtime.worker.trackFreeSeats(targets, time.Now())
		runtime.startExecutions(t.Context(), targets)
		for len(runtime.active) > 0 {
			runtime.handleResult(t.Context(), <-runtime.done)
		}
		runtime.worker.trackFreeSeats(targets, time.Now())
	}
	rounds := make(map[string]int)
	for _, showtime := range server.openedShowtimes() {
		rounds[showtime]++
	}
	for _, target := range targets {
		if rounds[target.showtime.GetId()] < 2 {
			t.Fatalf("%s hardly got a turn: %v", target.showtime.GetId(), rounds)
		}
	}
}

func TestABrokenLookKeepsTheFreedSeatsInFront(t *testing.T) {
	server, runtime, targets := freeSeatRuntime(6)
	server.result = errors.New("the seat page did not load")
	targets[4].showtime.SetAvailableSeats(43)
	runtime.worker.trackFreeSeats(targets, time.Now())
	if got := openNext(t, server, runtime, targets); got != targets[4].showtime.GetId() {
		t.Fatalf("opened %s first, want the showtime that freed seats", got)
	}
	runtime.worker.trackFreeSeats(targets, time.Now())
	if got := runtime.worker.freedSeats(targets[4]); got != 3 {
		t.Fatalf("freed seats after a broken look = %d, want the 3 nobody read", got)
	}
	// Its own backoff still applies before the next try.
	if got := openNext(t, server, runtime, targets); got == targets[4].showtime.GetId() {
		t.Fatal("a broken showtime was opened again without a pause")
	}
	server.result = application.ErrSeatUnavailable
	clear(runtime.retries)
	if got := openNext(t, server, runtime, targets); got != targets[4].showtime.GetId() {
		t.Fatalf("opened %s, want the showtime whose freed seats were never read", got)
	}
}

func TestOnlyFreshGrowthWithRoomForThePartyIsUrgent(t *testing.T) {
	_, runtime, targets := freeSeatRuntime(3)
	start := time.Now()
	for _, target := range targets {
		target.showtime.SetAvailableSeats(0)
	}
	runtime.worker.trackFreeSeats(targets, start)
	targets[1].showtime.SetAvailableSeats(2)
	runtime.worker.trackFreeSeats(targets, start)
	if got := runtime.worker.mostFreedSeats(targets, start, anyTarget); got != -1 {
		t.Fatalf("chose target %d for two free seats, although the party is three", got)
	}
	targets[2].showtime.SetAvailableSeats(3)
	runtime.worker.trackFreeSeats(targets, start)
	if got := runtime.worker.mostFreedSeats(targets, start, anyTarget); got != 2 {
		t.Fatalf("chose target %d, want the one with room for the party", got)
	}
	if got := runtime.worker.mostFreedSeats(targets, start.Add(freedSeatsFresh), anyTarget); got != -1 {
		t.Fatalf("chose target %d for seats freed a minute ago", got)
	}
}

func TestTheSweepLeavesSoldOutShowtimesToTheScan(t *testing.T) {
	server, runtime, targets := freeSeatRuntime(4)
	targets[0].showtime.SetAvailableSeats(2)
	for range 8 { // the first turn covers all, the second only those with room
		openNext(t, server, runtime, targets)
	}
	rounds := make(map[string]int)
	for _, showtime := range server.openedShowtimes() {
		rounds[showtime]++
	}
	if rounds[targets[0].showtime.GetId()] != 1 {
		t.Fatalf("looks per showtime = %v, want one at the sold-out showtime", rounds)
	}
	runtime.worker.lastAttempt[localMonitorTargetKey(targets[0])] = time.Now().Add(-soldOutRecheck)
	if !runtime.worker.sweepDue(targets[0], time.Now()) {
		t.Fatal("a sold-out showtime is never looked at again")
	}
	for _, target := range targets {
		target.showtime.SetAvailableSeats(0)
		runtime.worker.markAttempt(target, time.Now())
	}
	if index, _ := runtime.nextCandidate(targets, true); index != -1 {
		t.Fatalf("chose target %d although every showtime is sold out", index)
	}
}

func TestAnUrgentLookDoesNotMoveTheShowtimeInTheSweep(t *testing.T) {
	server, runtime, targets := freeSeatRuntime(4)
	openNext(t, server, runtime, targets)
	targets[2].showtime.SetAvailableSeats(43)
	runtime.worker.trackFreeSeats(targets, time.Now())
	for turn, want := range []int{2, 1, 2, 3, 0} {
		if got := openNext(t, server, runtime, targets); got != targets[want].showtime.GetId() {
			t.Fatalf("look %d opened %s, want %s: the urgent look, then the days in order", turn, got, targets[want].showtime.GetId())
		}
	}
}

func TestGrowthDuringASharedPauseWaitsForItsLook(t *testing.T) {
	store := newMonitorExecutionStore(true, "one", "two")
	showtime := store.catalog.GetShowtimes()[1]
	paused := bookingHoldQueries
	worker := &desktopMonitorWorker{store: store, server: monitorWakeServer{}, hold: func() string { return paused }}
	runtime := &localMonitorRuntime{worker: worker, active: map[string]*localMonitorExecution{}}
	runtime.refresh(t.Context())
	showtime.SetAvailableSeats(5)
	runtime.refresh(t.Context())
	inventory, err := worker.inventory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	target, late := inventory.targets[1], time.Now().Add(time.Hour)
	if got := worker.mostFreedSeats(inventory.targets, late, anyTarget); got != 1 {
		t.Fatalf("chose %d after the pause, want the showtime that freed seats during it", got)
	}
	// A look that meets the next pause has not read them either.
	execution := &localMonitorExecution{target: target, freed: 5, grewAt: time.Now(), missed: missedInPause}
	worker.markAttempt(target, time.Now())
	worker.restoreFreedSeats(execution)
	if got := runtime.reason(target, late); got != lookFreed {
		t.Fatalf("freed seats that no look read are looked at for reason %d", got)
	}
	// Once CGV turned the browser away they only go first in the sweep.
	paused = bookingHoldRefused
	worker.keepFreedSeats(late)
	if index, urgent := runtime.nextCandidate(inventory.targets, true); index != 1 || !urgent {
		t.Fatalf("chose %d, urgent %t; want the fresh growth at once", index, urgent)
	}
	if got := runtime.reason(target, late); got != lookMissed || got.urgent() {
		t.Fatalf("seats freed during a refusal are looked at for reason %d", got)
	}
	worker.markAttempt(target, time.Now())
	if got := runtime.reason(target, late); got != lookSweep {
		t.Fatalf("the freed seats are looked at again for reason %d", got)
	}
}
