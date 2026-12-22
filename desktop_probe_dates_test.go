package main

import (
	"slices"
	"testing"
	"time"

	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"

	"github.com/cineko-org/client/internal/domain"
)

func targetOf(monitors ...*clientpb.Resource) *scheduleScanTarget {
	target := &scheduleScanTarget{}
	for _, resource := range monitors {
		target.monitors = append(target.monitors, resource.GetMonitor())
	}
	return target
}

func TestADateIsWatchedWhenAMonitorCouldBookOnIt(t *testing.T) {
	// 2026-12-22 is a Tuesday.
	now := time.Date(2026, 12, 22, 23, 0, 0, 0, domain.KoreaLocation)
	fromTomorrow := watchingMonitor("yongsan", 1)
	onWednesdays := watchingMonitor("yongsan", 0)
	onWednesdays.GetMonitor().SetTargetWeekdays([]int32{int32(time.Wednesday)})
	anyDay := watchingMonitor("yongsan", 0)
	for _, test := range []struct {
		name    string
		monitor *clientpb.Resource
		date    string
		movies  []string
		unread  bool
		now     time.Time
		want    bool
	}{
		{name: "today is too near, its 24:30 showtime too", monitor: fromTomorrow, date: "2026-12-22", movies: []string{scannedMovie}, now: now},
		{name: "tomorrow", monitor: fromTomorrow, date: "2026-12-23", movies: []string{scannedMovie}, now: now, want: true},
		{name: "tomorrow has become today", monitor: fromTomorrow, date: "2026-12-23", movies: []string{scannedMovie}, now: now.Add(time.Hour)},
		{name: "Tuesday's 24:30 starts on Wednesday", monitor: onWednesdays, date: "2026-12-22", movies: []string{scannedMovie}, now: now, want: true},
		{name: "Thursday never reaches Wednesday", monitor: onWednesdays, date: "2026-12-24", unread: true, now: now},
		{name: "the day before still holds a 24:30 showtime", monitor: anyDay, date: "2026-12-22", movies: []string{scannedMovie}, now: now.Add(80 * time.Minute), want: true},
		{name: "everything has started", monitor: anyDay, date: "2026-12-22", movies: []string{scannedMovie}, now: now.Add(2 * time.Hour)},
		{name: "only another movie plays", monitor: anyDay, date: "2026-12-30", movies: []string{"movie-other"}, now: now},
		{name: "never read", monitor: anyDay, date: "2026-12-30", unread: true, now: now, want: true},
		{name: "unreadable date", monitor: fromTomorrow, date: "someday", unread: true, now: now, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var last *observationpb.Capture
			if !test.unread {
				last = dateCapture(test.date, true, test.movies...)
			}
			if got := targetOf(test.monitor).couldMatch(test.date, last, test.now); got != test.want {
				t.Fatalf("watched = %t, want %t", got, test.want)
			}
		})
	}
	if !targetOf(fromTomorrow, anyDay).couldMatch("2026-12-22", nil, now) {
		t.Fatal("one of two monitors is enough to watch a date")
	}
}

func TestDatesAreReadNewFirstAndIdleOnesRarely(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, domain.KoreaLocation)
	target := targetOf(watchingMonitor("yongsan", 1))
	dates := &watchedDates{}
	run := func(listed []string, parts int) []string {
		var read []string
		dates.cycle++
		for ; parts > 0; parts-- {
			for _, date := range dates.next(listed, target, now, parts) {
				read = append(read, date)
				dates.read(dateCapture(date, true, scannedMovie))
			}
		}
		return read
	}
	listed := scannedDates(now, 5)
	if got := dates.next(listed, target, now, 2); !slices.Equal(got, listed) {
		t.Fatalf("first part of the first cycle = %v, want every new date", got)
	}
	if got := run(listed, 2); !slices.Equal(got, listed) {
		t.Fatalf("first cycle = %v", got)
	}
	for cycle := 2; cycle <= 9; cycle++ {
		want := listed[1:]
		if cycle == 5 || cycle == 9 {
			want = append(slices.Clone(want), listed[0])
		}
		if got := run(listed, 2); !slices.Equal(got, want) {
			t.Fatalf("cycle %d = %v, want %v", cycle, got, want)
		}
	}
	// Half of the dates are read before the list is read again, and a new
	// date does not wait for the others, idle or not.
	dates.cycle++
	if got := dates.next(listed, target, now, 2); !slices.Equal(got, listed[1:3]) {
		t.Fatalf("first half = %v", got)
	}
	opened := append(slices.Clone(listed), "2027-01-09")
	if got := dates.next(opened, target, now, 1); got[0] != "2027-01-09" {
		t.Fatalf("after an opening = %v", got)
	}
	// A cycle that was cut short leaves its unread dates to the next one.
	dates.read(dateCapture(listed[1], true, scannedMovie))
	dates.cycle++
	if got := dates.next(listed, target, now, 1); got[len(got)-1] != listed[1] {
		t.Fatalf("after a cut cycle = %v, want %s last", got, listed[1])
	}
	// A date that was gone and comes back is new.
	dates.next(listed[:4], target, now, 1)
	if got := dates.next(listed, target, now, 1); got[0] != listed[4] {
		t.Fatalf("after a date came back = %v", got)
	}
}

func TestIdleDatesDoNotComeDueTogether(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, domain.KoreaLocation)
	target := targetOf(watchingMonitor("yongsan", 0))
	dates, listed := &watchedDates{}, scannedDates(now, 10)
	for cycle := range 20 {
		dates.cycle++
		chosen := dates.next(listed, target, now, 1)
		if cycle > 0 && len(chosen) > 3 {
			t.Fatalf("cycle %d reads %d idle dates", cycle, len(chosen))
		}
		for _, date := range chosen {
			dates.read(dateCapture(date, true, "movie-other"))
		}
	}
	for _, date := range listed {
		if age := dates.cycle - dates.lastRead[date]; age >= idleDateEvery {
			t.Fatalf("%s was last read %d cycles ago", date, age)
		}
	}
	// The first matching showtime makes the date watched again.
	dates.read(dateCapture(listed[3], true, "movie-other", scannedMovie))
	dates.cycle++
	if got := dates.next(listed, target, now, 1); got[0] != listed[3] {
		t.Fatalf("dates = %v, want %s among those of every cycle", got, listed[3])
	}
	// A failed read keeps what the last complete one found.
	dates.read(dateCapture(listed[3], false))
	if !target.couldMatch(listed[3], dates.lastCapture[listed[3]], now) || dates.lastRead[listed[3]] != dates.cycle {
		t.Fatal("a failed read forgot the date")
	}
}
