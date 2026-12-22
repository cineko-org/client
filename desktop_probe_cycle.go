package main

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"
	"github.com/cineko-org/probe/v2/probe"
)

const (
	// scheduleRequestPace is the time one schedule request takes of a cycle.
	// It keeps the scanner at no more than 64 requests a minute however many
	// dates and theaters are watched: more of them make the cycle longer.
	scheduleRequestPace = 940 * time.Millisecond
	// listReadsPerCycle is how often a cycle reads the date list of one
	// theater, so that a new date is noticed within half a cycle. The
	// theaters take turns: together they cost one request more a cycle.
	listReadsPerCycle = 2
	// surveyRound is the longest a surveyed theater's dates may take to be
	// read once. The opening statistics leave out showtimes found more than
	// 15 minutes after the read before; the rest is for skipped surveys.
	surveyRound = 12 * time.Minute
)

// scheduleRound is one read of a theater's date list and of some of its dates.
type scheduleRound struct {
	window  time.Duration
	movieNo string
	// choose picks the dates to read from those listed.
	choose func(listed []string) []string
	// read is told of every date read and stored. Nil when nobody asks.
	read func(*observationpb.Capture)
}

// scheduleSurvey schedules the theaters read for the opening statistics.
// Only the scanner loop touches it.
type scheduleSurvey struct {
	// wait counts the cycles until the next survey is due, and turn picks its
	// theater.
	wait, turn int
	// visited is when each theater was last surveyed, and reads how many of
	// its dates that took.
	visited map[string]time.Time
	reads   map[string]int
}

// requestPace is the time each request takes of a cycle now.
func (embedded *embeddedProbe) requestPace() time.Duration {
	if embedded.gentle() {
		return 2 * scheduleRequestPace
	}
	return scheduleRequestPace
}

func (embedded *embeddedProbe) scheduleInterval() time.Duration {
	if embedded.gentle() {
		return 2 * localScheduleInterval
	}
	return localScheduleInterval
}

// cycleTarget is how long the cycle may take, and at least takes, for the
// requests it has made.
func (embedded *embeddedProbe) cycleTarget() time.Duration {
	return max(embedded.scheduleInterval(), time.Duration(embedded.cycleRequests)*embedded.requestPace())
}

// runScheduleCycle runs one cycle, or notes that a pause withheld it, and
// returns when to come back.
func (embedded *embeddedProbe) runScheduleCycle(ctx context.Context) time.Duration {
	started := time.Now()
	embedded.cycleRequests = 0
	if embedded.pauseLeft() == 0 {
		embedded.captureActiveSchedules(ctx)
	} else {
		embedded.summary.scansWithheld(embedded.watchedTheaters)
	}
	if left := embedded.pauseLeft(); left > 0 {
		return min(left, localScheduleInterval)
	}
	return nextScheduleCycleDelay(time.Since(started), embedded.cycleTarget())
}

// Keep the start-to-start target without replaying missed cycles after slow
// responses, catalog work, machine sleep, or a provider cooldown. A cycle
// that ran long is followed by one cycle after a short rest, not by a full
// interval, so running two seconds late does not leave the dates unchecked
// for a minute. The rest is as long as one request takes of a cycle.
func nextScheduleCycleDelay(elapsed, target time.Duration) time.Duration {
	if elapsed >= target {
		return scheduleRequestPace
	}
	return target - max(elapsed, 0)
}

func sortedTheaters(targets map[string]*scheduleScanTarget) []string {
	theaterIDs := make([]string, 0, len(targets))
	for theaterID := range targets {
		theaterIDs = append(theaterIDs, theaterID)
	}
	sort.Strings(theaterIDs)
	return theaterIDs
}

// captureScheduleTargets reads the monitored dates of every target theater
// and then, when one is due, a few dates of a surveyed theater for the
// opening statistics. The survey only delays the next cycle by its own reads.
func (embedded *embeddedProbe) captureScheduleTargets(ctx context.Context, targets map[string]*scheduleScanTarget) {
	started := time.Now()
	wasLate := embedded.lateScheduleCycles > 0
	theaterIDs := sortedTheaters(targets)
	for index, theaterID := range theaterIDs {
		lists := 1
		if index == embedded.scheduleCycles%len(theaterIDs) {
			lists = listReadsPerCycle
		}
		embedded.captureWatchedTheater(ctx, theaterID, targets[theaterID], embedded.scheduleInterval()/time.Duration(len(theaterIDs)), lists)
		if ctx.Err() != nil || embedded.pauseLeft() > 0 {
			return
		}
	}
	embedded.scheduleCycles++
	embedded.noteScheduleCycle(ctx, time.Since(started), embedded.cycleTarget(), len(targets))
	busy := wasLate || embedded.lateScheduleCycles > 0 || embedded.gentle()
	if survey := embedded.nextSurveyTheater(busy); survey != "" {
		embedded.captureSurvey(ctx, survey)
	}
}

// captureWatchedTheater reads the dates of one theater that are due, in lists
// parts that each begin with the date list. share is the part of the interval
// the theater has at least.
func (embedded *embeddedProbe) captureWatchedTheater(ctx context.Context, theaterID string, target *scheduleScanTarget, share time.Duration, lists int) {
	dates := embedded.datesOf(theaterID, target)
	dates.cycle++
	pace := max(share/time.Duration(dates.left(target, time.Now())+lists), embedded.requestPace())
	for parts := lists; parts > 0; parts-- {
		window := share
		if dates.listed != nil {
			window = pace * time.Duration(ceilDivide(dates.left(target, time.Now()), parts)+1)
		}
		answered := embedded.readDates(ctx, theaterID, target, dates, window, func(listed []string) []string {
			return dates.next(listed, target, time.Now(), parts)
		})
		if !answered {
			return
		}
	}
}

// readDates reads the date list of a watched theater and the dates choose
// picks from it, and reports whether CGV answered.
func (embedded *embeddedProbe) readDates(ctx context.Context, theaterID string, target *scheduleScanTarget, dates *watchedDates, window time.Duration, choose func([]string) []string) bool {
	answered := embedded.captureTheaterSchedulesFor(ctx, theaterID, target.sortedWeekdays(), &scheduleRound{
		window: window, movieNo: singleScheduleMovie(target.movies), choose: choose,
		read: func(capture *observationpb.Capture) {
			dates.read(capture)
			if capture.GetComplete() && target.couldMatch(captureDate(capture), capture, time.Now()) {
				embedded.silence.heard(ctx, time.Now())
			}
		},
	})
	if answered && !dates.anyWatched(target, time.Now()) {
		// CGV lists no date to watch, which is an answer and not a silence.
		embedded.silence.heard(ctx, time.Now())
	}
	return answered
}

func (target *scheduleScanTarget) sortedWeekdays() []int32 {
	weekdays := make([]int32, 0, len(target.weekdays))
	for weekday := range target.weekdays {
		weekdays = append(weekdays, weekday)
	}
	slices.Sort(weekdays)
	return weekdays
}

// datesOf returns what is known of the dates of one scan. Monitors that change
// the scan start it over.
func (embedded *embeddedProbe) datesOf(theaterID string, target *scheduleScanTarget) *watchedDates {
	listing := fmt.Sprintf("%s %v %s", theaterID, target.sortedWeekdays(), singleScheduleMovie(target.movies))
	dates := embedded.dates[listing]
	if dates == nil {
		if embedded.dates == nil {
			embedded.dates = make(map[string]*watchedDates)
		}
		dates = &watchedDates{}
		embedded.dates[listing] = dates
	}
	return dates
}

// nextSurveyTheater takes the surveyed theaters in turn, one every surveyEvery
// cycles, and returns "" for the cycles between and when none is chosen. A
// survey that is due in a busy cycle waits for the next one that is not.
func (embedded *embeddedProbe) nextSurveyTheater(busy bool) string {
	survey := &embedded.survey
	due := survey.wait <= 0
	if !due {
		survey.wait--
	}
	if embedded.openings == nil || !due || busy {
		return ""
	}
	theaters := embedded.openings.SurveyTheaters()
	if len(theaters) == 0 {
		return ""
	}
	survey.turn %= len(theaters)
	theaterID := theaters[survey.turn]
	survey.turn++
	survey.wait = surveyEvery - 1
	return theaterID
}

func (embedded *embeddedProbe) captureSurvey(ctx context.Context, theaterID string) {
	survey := &embedded.survey
	if survey.visited == nil {
		survey.visited, survey.reads = make(map[string]time.Time), make(map[string]int)
	}
	now := time.Now()
	sinceVisit := time.Duration(0)
	if visited, known := survey.visited[theaterID]; known {
		sinceVisit = now.Sub(visited)
	}
	survey.visited[theaterID] = now
	expected := surveyDatesPerCycle
	if reads, known := survey.reads[theaterID]; known {
		expected = reads
	}
	embedded.captureTheaterSchedulesFor(ctx, theaterID, nil, &scheduleRound{
		window: time.Duration(expected+1) * embedded.requestPace(),
		choose: func(listed []string) []string {
			stale := embedded.openings.StalestDates(theaterID, listed, len(listed), time.Now().Add(-surveyFreshness))
			chosen := stale[:min(len(stale), surveyDates(len(stale), sinceVisit))]
			survey.reads[theaterID] = len(chosen)
			return chosen
		},
	})
}

// surveyDates is how many of count dates one visit reads for all of them to be
// read within surveyRound, when the visits are interval apart. The interval
// grows with the number of surveyed theaters.
func surveyDates(count int, interval time.Duration) int {
	visits := 1
	if interval < surveyRound {
		visits = int(surveyRound / max(interval, time.Minute))
	}
	return max(surveyDatesPerCycle, ceilDivide(count, visits))
}

// toProbe turns the round into the probe's cycle and counts its requests.
func (round *scheduleRound) toProbe(listed func([]string), chosen func(int), publish func(*observationpb.Capture) error) probe.ScheduleCycle {
	return probe.ScheduleCycle{
		Window: round.window, MovieNo: round.movieNo,
		SelectDates: func(dates []string) []string {
			listed(slices.Clone(dates))
			selected := round.choose(dates)
			chosen(len(selected))
			return selected
		},
		Publish: func(capture *observationpb.Capture) error {
			if err := publish(capture); err != nil {
				return err
			}
			if round.read != nil {
				round.read(capture)
			}
			return nil
		},
	}
}
