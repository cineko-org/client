package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	commonpb "github.com/cineko-org/contracts/v3/gen/go/cineko/common"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/cineko-org/client/internal/application"
	"github.com/cineko-org/client/internal/domain"
	"github.com/cineko-org/client/internal/logging"
	"github.com/cineko-org/probe/v2/probe"
)

const scannedMovie, scannedMovieNo = "movie-dune", "30001323"

// cgvSchedule stands in for CGV and the probe: it answers one request after
// another in latency, spaced over the window as the probe does it.
type cgvSchedule struct {
	latency time.Duration
	// movieDates and otherDates are the dates the watched movie and only
	// other movies play on.
	movieDates, otherDates []string
	// answer decides the outcome of each request. Nil answers all.
	answer func(date string) error

	requests []time.Time
	lists    []time.Time
	reads    map[string][]time.Time
}

func (cgv *cgvSchedule) request(date string) error {
	now := time.Now()
	cgv.requests = append(cgv.requests, now)
	if date == "" {
		cgv.lists = append(cgv.lists, now)
	} else {
		if cgv.reads == nil {
			cgv.reads = make(map[string][]time.Time)
		}
		cgv.reads[date] = append(cgv.reads[date], now)
	}
	time.Sleep(cgv.latency)
	if cgv.answer != nil {
		return cgv.answer(date)
	}
	return nil
}

var errIncompleteDate = errors.New("incomplete date")

func (cgv *cgvSchedule) capture(ctx context.Context, _ *catalogpb.Theater, _ []int32, cycle probe.ScheduleCycle) ([]*observationpb.Capture, error) {
	started := time.Now()
	if err := cgv.request(""); err != nil {
		return nil, err
	}
	listed := slices.Clone(cgv.movieDates)
	if cycle.MovieNo == "" {
		listed = append(listed, cgv.otherDates...)
	}
	dates := cycle.SelectDates(listed)
	spacing := cycle.Window / time.Duration(len(dates)+1)
	var captures []*observationpb.Capture
	for _, date := range dates {
		time.Sleep(time.Until(started.Add(spacing)))
		if err := ctx.Err(); err != nil {
			return captures, err
		}
		started = time.Now()
		err := cgv.request(date)
		if err != nil && !errors.Is(err, errIncompleteDate) {
			return captures, err
		}
		movie := scannedMovie
		if slices.Contains(cgv.otherDates, date) {
			movie = "movie-other"
		}
		capture := dateCapture(date, err == nil, movie)
		if err := cycle.Publish(capture); err != nil {
			return captures, err
		}
		captures = append(captures, capture)
	}
	return captures, nil
}

func dateCapture(date string, complete bool, movies ...string) *observationpb.Capture {
	day, err := time.ParseInLocation(time.DateOnly, date, domain.KoreaLocation)
	if err != nil {
		panic(err)
	}
	year, month, dayOfMonth := int32(day.Year()), int32(day.Month()), int32(day.Day()) // #nosec G115 -- calendar numbers.
	showtimes := make([]*catalogpb.Showtime, 0, len(movies))
	for _, movie := range movies {
		id := date + movie
		showtimes = append(showtimes, catalogpb.Showtime_builder{
			Id: &id, Movie: catalogpb.Movie_builder{Id: &movie}.Build(), StartsAt: timestamppb.New(day.Add(24*time.Hour + 30*time.Minute)),
		}.Build())
	}
	return observationpb.Capture_builder{
		TargetDate: commonpb.LocalDate_builder{Year: &year, Month: &month, Day: &dayOfMonth}.Build(),
		Complete:   &complete, Showtimes: showtimes,
	}.Build()
}

type scannerStoreFake struct {
	localScannerStore
	monitors []*clientpb.Resource
}

func (store *scannerStoreFake) ListAllMonitors(context.Context) ([]*clientpb.Resource, error) {
	return store.monitors, nil
}

func (*scannerStoreFake) GetCatalog(context.Context) (*catalogpb.CatalogIndex, error) {
	id, number := scannedMovie, scannedMovieNo
	return catalogpb.CatalogIndex_builder{Movies: []*catalogpb.Movie{catalogpb.Movie_builder{
		Id: &id, Identity: catalogpb.MovieIdentity_builder{Cgv: catalogpb.CgvMovieIdentity_builder{MovieNo: &number}.Build()}.Build(),
	}.Build()}}.Build(), nil
}

// GetPreset takes the preset's ID for its theater's.
func (*scannerStoreFake) GetPreset(_ context.Context, id string) (*clientpb.Resource, error) {
	return clientpb.Resource_builder{Preset: clientpb.Preset_builder{TheaterId: &id}.Build()}.Build(), nil
}

func (*scannerStoreFake) GetTheater(_ context.Context, id string) (*catalogpb.Theater, error) {
	return catalogpb.Theater_builder{Id: &id}.Build(), nil
}

func (*scannerStoreFake) PutScheduleCaptures(context.Context, *catalogpb.Theater, []*observationpb.Capture) error {
	return nil
}

func watchingMonitor(theaterID string, daysAhead int32) *clientpb.Resource {
	movieID := scannedMovie
	return clientpb.Resource_builder{Monitor: clientpb.Monitor_builder{
		Id: &movieID, MovieId: &movieID, PresetId: &theaterID, MinDaysAhead: &daysAhead,
		State: clientpb.MonitorState_builder{Pending: clientpb.MonitorPending_builder{}.Build()}.Build(),
	}.Build()}.Build()
}

func scannedDates(first time.Time, count int) []string {
	dates := make([]string, 0, count)
	for offset := range count {
		dates = append(dates, first.In(domain.KoreaLocation).AddDate(0, 0, offset).Format(time.DateOnly))
	}
	return dates
}

func surveying(t *testing.T, theaters ...string) *application.ShowtimeOpenings {
	t.Helper()
	openings := application.NewShowtimeOpenings(&openingStoreFake{history: application.OpeningHistory{SurveyTheaterIDs: theaters}}, time.Now)
	if err := openings.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	return openings
}

func scannerOf(cgv *cgvSchedule, openings *application.ShowtimeOpenings, monitors ...*clientpb.Resource) *embeddedProbe {
	return &embeddedProbe{
		store: &scannerStoreFake{monitors: monitors}, captureCycle: cgv.capture, openings: openings,
		scheduleChanged: make(chan struct{}, 1), summary: newMonitoringSummary(time.Now()),
	}
}

// scan runs the schedule cycles of embedded for a while, as its loop does.
func scan(t *testing.T, embedded *embeddedProbe, duration time.Duration) {
	t.Helper()
	for end := time.Now().Add(duration); time.Now().Before(end); {
		time.Sleep(embedded.runScheduleCycle(t.Context()))
	}
}

func since(times []time.Time, start time.Time) []time.Time {
	index := slices.IndexFunc(times, func(at time.Time) bool { return !at.Before(start) })
	if index < 0 {
		return nil
	}
	return times[index:]
}

func gaps(times []time.Time) (mean, longest time.Duration) {
	for index := 1; index < len(times); index++ {
		longest = max(longest, times[index].Sub(times[index-1]))
	}
	return times[len(times)-1].Sub(times[0]) / time.Duration(len(times)-1), longest
}

// This is the deployed setting of 2026-12-22: one movie on 15 dates, today
// among them although the monitor starts tomorrow, and three more dates that
// only the survey reads. CGV took about 0.55 seconds a request.
func TestTheScannerSpendsItsRequestsOnTheWatchedDates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		restore := logging.SetOutput(&strings.Builder{})
		defer restore()
		cgv := &cgvSchedule{latency: 550 * time.Millisecond, movieDates: scannedDates(time.Now(), 15), otherDates: scannedDates(time.Now().AddDate(0, 0, 18), 3)}
		embedded := scannerOf(cgv, surveying(t, "yongsan"), watchingMonitor("yongsan", 1))
		scan(t, embedded, 2*time.Minute)
		start := time.Now()
		scan(t, embedded, time.Hour)

		minutes := time.Since(start).Minutes()
		rate := float64(len(since(cgv.requests, start))) / minutes
		if rate > 64 || rate < 60 {
			t.Fatalf("requests a minute = %.1f, want at most 64", rate)
		}
		for _, date := range cgv.movieDates[1:] {
			mean, longest := gaps(since(cgv.reads[date], start))
			if mean > 16*time.Second || longest > 21*time.Second {
				t.Fatalf("%s: mean gap %s, longest %s", date, mean, longest)
			}
		}
		mean, longest := gaps(since(cgv.reads[cgv.movieDates[0]], start))
		if mean < 60*time.Second || longest > 80*time.Second {
			t.Fatalf("today is read every %s, at most %s", mean, longest)
		}
		for _, date := range cgv.otherDates {
			if _, longest := gaps(since(cgv.reads[date], start)); longest > 3*time.Minute {
				t.Fatalf("surveyed date %s waited %s", date, longest)
			}
		}
		listMean, _ := gaps(since(cgv.lists, start))
		_, watchedLongest := gaps(since(cgv.reads[cgv.movieDates[14]], start))
		watchedMean, _ := gaps(since(cgv.reads[cgv.movieDates[14]], start))
		t.Logf("requests a minute %.1f, watched date every %s (longest %s), today every %s, date list every %s",
			rate, watchedMean, watchedLongest, mean, listMean)
	})
}

func TestMoreTheatersMakeTheCycleLongerNotTheRateHigher(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		restore := logging.SetOutput(&strings.Builder{})
		defer restore()
		cgv := &cgvSchedule{latency: 300 * time.Millisecond, movieDates: scannedDates(time.Now(), 14)}
		embedded := scannerOf(cgv, surveying(t, "yongsan", "a", "b", "c"), watchingMonitor("yongsan", 0), watchingMonitor("wangsimni", 0))
		scan(t, embedded, time.Minute)
		start := time.Now()
		scan(t, embedded, time.Hour)
		if rate := float64(len(since(cgv.requests, start))) / time.Since(start).Minutes(); rate > 64 {
			t.Fatalf("requests a minute = %.1f", rate)
		}
	})
}

func TestANewDateIsReadHalfACycleAfterItAppears(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		restore := logging.SetOutput(&strings.Builder{})
		defer restore()
		cgv := &cgvSchedule{latency: 550 * time.Millisecond, movieDates: scannedDates(time.Now(), 14)}
		embedded := scannerOf(cgv, nil, watchingMonitor("yongsan", 0))
		scan(t, embedded, time.Minute)
		fresh := scannedDates(time.Now().AddDate(0, 0, 14), 1)[0]
		opened := time.Now().Add(time.Second)
		cgv.answer = func(string) error {
			if time.Now().After(opened) && !slices.Contains(cgv.movieDates, fresh) {
				cgv.movieDates = append(cgv.movieDates, fresh)
			}
			return nil
		}
		scan(t, embedded, 30*time.Second)
		if len(cgv.reads[fresh]) == 0 || cgv.reads[fresh][0].Sub(opened) > 9*time.Second {
			t.Fatalf("new date first read at %v, opened %v", cgv.reads[fresh], opened)
		}
	})
}

func TestABrokenListingIsNotAskedForTwiceInACycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		restore := logging.SetOutput(&strings.Builder{})
		defer restore()
		cgv := &cgvSchedule{answer: func(string) error { return errors.New("page did not load") }}
		embedded := scannerOf(cgv, nil, watchingMonitor("yongsan", 0))
		embedded.runScheduleCycle(t.Context())
		if len(cgv.requests) != 1 {
			t.Fatalf("requests = %d", len(cgv.requests))
		}
	})
}

func TestALateCycleGetsNoSurvey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		restore := logging.SetOutput(&strings.Builder{})
		defer restore()
		surveyed := func(cgv *cgvSchedule) int { return len(cgv.reads["2030-01-01"]) }
		cgv := &cgvSchedule{latency: 3 * time.Second, movieDates: scannedDates(time.Now(), 10), otherDates: []string{"2030-01-01"}}
		embedded := scannerOf(cgv, surveying(t, "yongsan"), watchingMonitor("yongsan", 0))
		scan(t, embedded, 10*time.Minute)
		if surveyed(cgv) != 0 {
			t.Fatal("a survey ran beside late cycles")
		}
		cgv.latency = 500 * time.Millisecond
		embedded.runScheduleCycle(t.Context())
		if surveyed(cgv) != 0 {
			t.Fatal("a survey ran right after a late cycle")
		}
		embedded.runScheduleCycle(t.Context())
		if surveyed(cgv) != 1 {
			t.Fatal("the survey that was put off did not run")
		}
	})
}

// The statistics leave out a showtime found more than 15 minutes after the
// read before, so every surveyed date must come round sooner than that.
func TestSurveysKeepTheOpeningStatisticsPrecise(t *testing.T) {
	for _, theaters := range [][]string{{"a"}, {"a", "b"}, {"a", "b", "c", "d"}} {
		t.Run(fmt.Sprint(len(theaters)), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				restore := logging.SetOutput(&strings.Builder{})
				defer restore()
				openings := surveying(t, theaters...)
				cgv := &cgvSchedule{latency: 550 * time.Millisecond, movieDates: scannedDates(time.Now(), 15), otherDates: scannedDates(time.Now().AddDate(0, 0, 15), 5)}
				embedded := scannerOf(cgv, openings, watchingMonitor("yongsan", 0))
				scan(t, embedded, 40*time.Minute)
				for _, theater := range theaters {
					listed := slices.Concat(cgv.movieDates, cgv.otherDates)
					if stale := openings.StalestDates(theater, listed, len(listed), time.Now().Add(-14*time.Minute)); len(stale) > 0 {
						t.Fatalf("%s: not read for 14 minutes: %v", theater, stale)
					}
				}
			})
		})
	}
}
