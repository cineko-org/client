package main

import (
	"testing"
	"time"

	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	commonpb "github.com/cineko-org/contracts/v3/gen/go/cineko/common"
)

// openingsOf observes one inventory of monitor-1 and counts its openings.
func openingsOf(t *testing.T, worker *desktopMonitorWorker, now time.Time, listed, matched []*localMonitorTarget) int {
	t.Helper()
	inventory := &localMonitorInventory{activeMonitorIDs: []string{"monitor-1"}, targets: matched}
	for _, target := range listed {
		inventory.listed = append(inventory.listed, target.showtime)
	}
	openings := worker.observeInventory(t.Context(), inventory, now)
	for _, target := range openings {
		worker.markAttempt(target, now)
	}
	return len(openings)
}

func TestAShowtimeListedAgainIsAnOpening(t *testing.T) {
	worker, now := &desktopMonitorWorker{}, time.Now()
	all := rotationTargets(2)
	openingsOf(t, worker, now, all, all)
	openingsOf(t, worker, now, all[:1], all[:1])
	if got := openingsOf(t, worker, now.Add(time.Minute), all, all); got != 0 {
		t.Fatal("a scan that missed a showtime for a minute made it new")
	}
	for _, at := range []time.Duration{2 * time.Minute, 2*time.Minute + delistedAfter} {
		openingsOf(t, worker, now.Add(at), all[:1], all[:1])
	}
	if got := openingsOf(t, worker, now.Add(3*time.Minute+delistedAfter), all, all); got != 1 {
		t.Fatalf("%d openings after CGV listed one showtime again, want 1", got)
	}
	// An empty catalog is no sign that CGV took its showtimes back.
	openingsOf(t, worker, now.Add(time.Hour), nil, nil)
	openingsOf(t, worker, now.Add(2*time.Hour), nil, nil)
	if got := openingsOf(t, worker, now.Add(3*time.Hour), all, all); got != 0 {
		t.Fatalf("%d openings after the catalog was empty", got)
	}
}

func TestAnEditedMonitorHasNoOpenings(t *testing.T) {
	worker, now := &desktopMonitorWorker{}, time.Now()
	all := rotationTargets(3)
	for step, matched := range [][]*localMonitorTarget{all[:1], all, all[1:], all} {
		if got := openingsOf(t, worker, now.Add(time.Duration(step)*time.Hour), all, matched); got != 0 {
			t.Fatalf("edit %d made %d old showtimes new", step, got)
		}
	}
}

func TestOpeningsWaitForAMonitorThatIsAway(t *testing.T) {
	worker, now := &desktopMonitorWorker{}, time.Now()
	all := rotationTargets(2)
	listed := []*catalogpb.Showtime{all[0].showtime, all[1].showtime}
	openingsOf(t, worker, now, all[:1], all[:1])
	// First the monitor is paused, then its preset cannot be read.
	worker.observeInventory(t.Context(), &localMonitorInventory{listed: listed}, now)
	worker.observeInventory(t.Context(), &localMonitorInventory{
		activeMonitorIDs: []string{"monitor-1"}, unresolved: map[string]bool{"monitor-1": true}, listed: listed,
	}, now)
	if got := openingsOf(t, worker, now, all, all); got != 1 {
		t.Fatalf("%d openings, want the showtime listed meanwhile", got)
	}
}

func TestOfManyOpeningsTheOneWithTheMostFreeSeatsGoesFirst(t *testing.T) {
	runtime := newRotationRuntime(&roundServer{}, 1)
	targets := rotationTargets(5)
	for index, seats := range []int32{600, 0, 610, 610, 40} {
		targets[index].showtime.SetAvailableSeats(seats)
		if index < 4 {
			targets[index].signal = localMonitorSignalNewSchedule
		}
	}
	next := func() int {
		t.Helper()
		index, urgent := runtime.nextCandidate(targets, true)
		if !urgent {
			t.Fatalf("target %d is not urgent", index)
		}
		runtime.worker.markAttempt(targets[index], time.Now())
		return index
	}
	for turn, want := range []int{2, 3, 0, 1} {
		if got := next(); got != want {
			t.Fatalf("turn %d opened %d, want %d", turn, got, want)
		}
	}
	// All had a look, so freed seats elsewhere come before asking them again.
	runtime.worker.trackFreeSeats(targets, time.Now())
	targets[4].showtime.SetAvailableSeats(43)
	runtime.worker.trackFreeSeats(targets, time.Now())
	for turn, want := range []int{4, 2, 3} {
		if got := next(); got != want {
			t.Fatalf("later turn %d opened %d, want %d", turn, got, want)
		}
	}
}

func TestMonitorHoursMayCrossMidnight(t *testing.T) {
	clock := func(hour int32) *commonpb.LocalTime {
		return commonpb.LocalTime_builder{Hour: &hour, Minute: new(int32(0))}.Build()
	}
	// 2026-12-26 is a Saturday.
	at := func(day, hour, minute int) time.Time {
		return time.Date(2026, 12, day, hour, minute, 0, 0, time.FixedZone("KST", 9*60*60)).UTC()
	}
	night := clientpb.Monitor_builder{EarliestTime: clock(21), LatestTime: clock(6)}.Build()
	day := clientpb.Monitor_builder{EarliestTime: clock(10), LatestTime: clock(18), TargetWeekdays: []int32{6}}.Build()
	for _, test := range []struct {
		monitor  *clientpb.Monitor
		startsAt time.Time
		want     bool
	}{
		{night, at(26, 21, 0), true}, {night, at(26, 25, 30), true}, {night, at(26, 6, 0), false}, {night, at(26, 13, 0), false},
		{day, at(26, 10, 0), true}, {day, at(26, 9, 59), false}, {day, at(26, 18, 0), false}, {day, at(27, 12, 0), false},
		{&clientpb.Monitor{}, at(26, 3, 0), true},
	} {
		if got := localMonitorTimeMatches(test.monitor, test.startsAt); got != test.want {
			t.Errorf("%s matches = %t, want %t", test.startsAt, got, test.want)
		}
	}
}
