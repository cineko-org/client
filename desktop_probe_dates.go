package main

import (
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/cineko-org/client/internal/domain"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"
)

// idleDateEvery is the number of cycles from one read to the next of a date
// that holds nothing a monitor could book now. It is still read, because CGV
// may list the first such showtime on it at any time.
const idleDateEvery = 4

// scheduleScanTarget is what the active monitors of one theater watch.
type scheduleScanTarget struct {
	weekdays map[int32]struct{}
	movies   map[string]struct{}
	monitors []*clientpb.Monitor
}

// couldMatch reports whether a monitor could book a showtime of date, the
// date CGV lists it under. last is the last complete read of the date, nil
// when there is none: such a date may hold anything.
//
// A date on which the movie plays in other auditoriums only counts as well.
// The watched auditorium often opens last, and that is the moment to be fast.
func (target *scheduleScanTarget) couldMatch(date string, last *observationpb.Capture, now time.Time) bool {
	return slices.ContainsFunc(target.monitors, func(monitor *clientpb.Monitor) bool {
		return monitorAllowsDate(monitor, date, now) && (last == nil ||
			slices.ContainsFunc(last.GetShowtimes(), func(showtime *catalogpb.Showtime) bool {
				return showtime.GetMovie().GetId() == monitor.GetMovieId() && !showtimeStarted(showtime, now)
			}))
	})
}

func showtimeStarted(showtime *catalogpb.Showtime, now time.Time) bool {
	return showtime.GetStartsAt() != nil && !showtime.GetStartsAt().AsTime().After(now)
}

// monitorAllowsDate applies the monitor's days ahead and weekdays to a CGV
// date. The days ahead count from the listed date, as they do for booking,
// so tonight's 24:30 showtime is as near as tonight's others. The weekday is
// that of the real start, which for such a showtime is the day after.
func monitorAllowsDate(monitor *clientpb.Monitor, date string, now time.Time) bool {
	day, err := time.ParseInLocation(time.DateOnly, date, domain.KoreaLocation)
	if err != nil {
		// A date that cannot be judged is watched rather than neglected.
		return true
	}
	if !domain.MinDaysAhead(monitor.GetMinDaysAhead()).Allows(domain.Showtime{Date: date}, now) {
		return false
	}
	weekdays := make(map[int32]struct{}, 7)
	addMonitorProviderWeekdays(weekdays, monitor.GetTargetWeekdays())
	_, listed := weekdays[int32(day.Weekday())] // #nosec G115 -- a weekday is 0 to 6.
	return listed
}

// watchedDates chooses the dates each cycle reads of one theater's list.
// Only the scanner loop touches it.
type watchedDates struct {
	cycle  int
	listed []string
	// lastRead holds the cycle each listed date was last read in. A date
	// without an entry is new.
	lastRead map[string]int
	// lastCapture holds the last complete read of each listed date.
	lastCapture map[string]*observationpb.Capture
}

// next takes the dates CGV lists now and returns those to read before the
// list is read again, when parts more reads of the list, this one included,
// share the cycle.
//
// New dates come first, all of them at once: a cycle reads about one date a
// second, so CGV's newest date, the last of the list, would otherwise wait for
// all others. Next come the dates to read in every cycle, those that waited
// longest first, and then the idle ones whose turn it is.
func (dates *watchedDates) next(listed []string, target *scheduleScanTarget, now time.Time, parts int) []string {
	dates.keep(listed)
	var fresh, due, idle []string
	idleCount := 0
	for _, date := range listed {
		last, known := dates.lastRead[date]
		switch {
		case !known:
			fresh = append(fresh, date)
		case target.couldMatch(date, dates.lastCapture[date], now):
			if last < dates.cycle {
				due = append(due, date)
			}
		default:
			idleCount++
			if dates.cycle-last >= idleDateEvery {
				idle = append(idle, date)
			}
		}
	}
	dates.sortByLastRead(due)
	dates.sortByLastRead(idle)
	// Idle dates first seen together would all come due in the same cycle.
	idle = idle[:min(len(idle), ceilDivide(idleCount, idleDateEvery))]
	chosen := slices.Concat(fresh, due, idle)
	return chosen[:max(len(fresh), ceilDivide(len(chosen), parts))]
}

// left counts the dates of the last list still to be read in this cycle.
func (dates *watchedDates) left(target *scheduleScanTarget, now time.Time) int {
	return len(dates.next(dates.listed, target, now, 1))
}

// anyWatched reports whether a monitor could book on any listed date.
func (dates *watchedDates) anyWatched(target *scheduleScanTarget, now time.Time) bool {
	return slices.ContainsFunc(dates.listed, func(date string) bool {
		return target.couldMatch(date, dates.lastCapture[date], now)
	})
}

// keep remembers listed and forgets the dates that are no longer on it, so
// one that comes back counts as new.
func (dates *watchedDates) keep(listed []string) {
	dates.listed = slices.Clone(listed)
	for date := range dates.lastRead {
		if !slices.Contains(listed, date) {
			delete(dates.lastRead, date)
			delete(dates.lastCapture, date)
		}
	}
}

// read notes that this cycle read a date, even when the read is incomplete:
// asking again at once would only repeat the failure.
func (dates *watchedDates) read(capture *observationpb.Capture) {
	date := captureDate(capture)
	if dates.lastRead == nil {
		dates.lastRead = make(map[string]int)
		dates.lastCapture = make(map[string]*observationpb.Capture)
	}
	dates.lastRead[date] = dates.cycle
	if capture.GetComplete() {
		dates.lastCapture[date] = capture
	}
}

func (dates *watchedDates) sortByLastRead(values []string) {
	sort.SliceStable(values, func(i, j int) bool { return dates.lastRead[values[i]] < dates.lastRead[values[j]] })
}

// captureDate is the date of capture as CGV lists it, "" when it has none.
func captureDate(capture *observationpb.Capture) string {
	date := capture.GetTargetDate()
	if date == nil {
		return ""
	}
	return fmt.Sprintf("%04d-%02d-%02d", date.GetYear(), date.GetMonth(), date.GetDay())
}

func ceilDivide(value, by int) int { return (value + by - 1) / by }
