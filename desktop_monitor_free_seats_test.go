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
	if got := runtime.worker.mostFreedSeats(targets); got != 2 {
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
