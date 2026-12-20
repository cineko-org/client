package application

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type openingJournalFake struct {
	loaded  OpeningHistory
	loadErr error
	putErr  error
	puts    []OpeningHistory

	baseline        OpeningBaseline
	baselineLoadErr error
	baselinePutErr  error
	baselinePuts    []OpeningBaseline
}

func (journal *openingJournalFake) LoadOpeningBaseline(context.Context) (OpeningBaseline, error) {
	return journal.baseline, journal.baselineLoadErr
}

func (journal *openingJournalFake) PutOpeningBaseline(_ context.Context, baseline OpeningBaseline) error {
	journal.baselinePuts = append(journal.baselinePuts, baseline)
	if journal.baselinePutErr != nil {
		return journal.baselinePutErr
	}
	journal.baseline = baseline
	return nil
}

// restarted is the journal as the next run finds it: what this run last
// wrote, and nothing it only held in memory.
func (journal *openingJournalFake) restarted() *openingJournalFake {
	next := &openingJournalFake{loaded: journal.loaded, baseline: journal.baseline}
	if len(journal.puts) > 0 && journal.putErr == nil {
		next.loaded = journal.last()
	}
	return next
}

func (journal *openingJournalFake) LoadOpeningHistory(context.Context) (OpeningHistory, error) {
	return journal.loaded, journal.loadErr
}

func (journal *openingJournalFake) PutOpeningHistory(_ context.Context, history OpeningHistory) error {
	journal.puts = append(journal.puts, history)
	return journal.putErr
}

func (journal *openingJournalFake) last() OpeningHistory {
	if len(journal.puts) == 0 {
		return OpeningHistory{}
	}
	return journal.puts[len(journal.puts)-1]
}

// openingShowtime is showtime id of movieNo in auditorium of the theater.
func openingShowtime(id, movieNo, auditorium string) *catalogpb.Showtime {
	theater, movieID, title, name := "theater", "movie_"+movieNo, "영화 "+movieNo, auditorium+" 관"
	startsAt := timestamppb.New(time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC))
	return catalogpb.Showtime_builder{
		Id: &id, TheaterId: &theater, StartsAt: startsAt,
		Movie: catalogpb.Movie_builder{
			Id: &movieID, Title: &title,
			Identity: catalogpb.MovieIdentity_builder{Cgv: catalogpb.CgvMovieIdentity_builder{MovieNo: &movieNo}.Build()}.Build(),
		}.Build(),
		Auditorium: catalogpb.Auditorium_builder{Id: &auditorium, Name: &name}.Build(),
	}.Build()
}

func openingCapture(date string, observedAt time.Time, showtimes ...*catalogpb.Showtime) *observationpb.Capture {
	var year, month, day int32
	if _, err := fmt.Sscanf(date, "%d-%d-%d", &year, &month, &day); err != nil {
		panic(err)
	}
	complete := true
	return observationpb.Capture_builder{
		TargetDate: localDate(year, month, day), Complete: &complete,
		ObservedAt: timestamppb.New(observedAt), Showtimes: showtimes,
	}.Build()
}

func failedCapture(date string) *observationpb.Capture {
	capture := openingCapture(date, time.Time{})
	capture.SetComplete(false)
	capture.ClearObservedAt()
	return capture
}

func loadedOpenings(t *testing.T, journal *openingJournalFake, now *time.Time) *ShowtimeOpenings {
	t.Helper()
	openings := NewShowtimeOpenings(journal, func() time.Time { return *now })
	if err := openings.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	return openings
}

func observe(t *testing.T, openings *ShowtimeOpenings, scan ScheduleScan, capture *observationpb.Capture) {
	t.Helper()
	if err := openings.Observe(t.Context(), scan, capture); err != nil {
		t.Fatal(err)
	}
}

func openingsEqual(a, b Opening) bool {
	return a.TheaterID == b.TheaterID && a.TheaterName == b.TheaterName && a.AuditoriumID == b.AuditoriumID &&
		a.AuditoriumName == b.AuditoriumName && a.NotBefore.Equal(b.NotBefore) && a.FirstSeen.Equal(b.FirstSeen) &&
		slices.Equal(a.Dates, b.Dates) && slices.Equal(a.Movies, b.Movies) && a.Showtimes == b.Showtimes
}

func TestOpeningsAreDatedByTheLastReadWithoutThem(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	journal := &openingJournalFake{}
	openings := loadedOpenings(t, journal, &start)
	scan := ScheduleScan{TheaterID: "theater", TheaterName: "용산", StartedAt: start, MovieNo: "1"}

	observe(t, openings, scan, openingCapture("2026-12-26", start, openingShowtime("a", "1", "imax")))
	if history := journal.last(); !history.TrackingSince.Equal(start) || len(history.Openings) != 0 {
		t.Fatalf("first read history = %+v, want tracking to start with no opening", history)
	}

	later := start.Add(30 * time.Second)
	observe(t, openings, scan, openingCapture("2026-12-26", later, openingShowtime("a", "1", "imax"), openingShowtime("b", "1", "imax")))
	want := Opening{
		TheaterID: "theater", TheaterName: "용산", AuditoriumID: "imax", AuditoriumName: "imax 관",
		NotBefore: start, FirstSeen: later, Dates: []string{"2026-12-26"}, Movies: []string{"영화 1"}, Showtimes: 1,
	}
	if history := journal.last(); len(history.Openings) != 1 || !openingsEqual(history.Openings[0], want) || !history.TrackingSince.Equal(start) {
		t.Fatalf("history = %+v, want %+v", history, want)
	}

	puts := len(journal.puts)
	observe(t, openings, scan, openingCapture("2026-12-26", later.Add(time.Minute), openingShowtime("b", "1", "imax"), &catalogpb.Showtime{}))
	if len(journal.puts) != puts {
		t.Fatal("a read with nothing new rewrote the journal")
	}
}

func TestOpeningsOnANewDateAreDatedByTheScanThatDidNotListIt(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	previous := ScheduleScan{TheaterID: "theater", StartedAt: start, MovieNo: "1", Weekdays: []int32{6}, Listed: []string{"2026-12-19"}}
	current := previous
	current.StartedAt = start.Add(30 * time.Second)
	seen := current.StartedAt.Add(2 * time.Second)
	every := ScheduleScan{TheaterID: "theater", StartedAt: start, Listed: []string{"2026-12-26"}}
	tests := []struct {
		name     string
		previous *ScheduleScan
		current  ScheduleScan
		date     string
		movieNo  string
		dated    bool
	}{
		{name: "the watched movie on a listed weekday", previous: &previous, current: current, date: "2026-12-26", movieNo: "1", dated: true},
		{name: "another movie on the new date", previous: &previous, current: current, date: "2026-12-26", movieNo: "2"},
		{name: "a weekday the previous scan left out", previous: &previous, current: current, date: "2026-12-27", movieNo: "1"},
		{name: "a previous scan of another movie", previous: &ScheduleScan{TheaterID: "theater", StartedAt: start, MovieNo: "2"}, current: current, date: "2026-12-26", movieNo: "1"},
		{name: "a previous scan of every movie and weekday", previous: &every, current: ScheduleScan{TheaterID: "theater"}, date: "2026-12-27", movieNo: "3", dated: true},
		{name: "a date listed but not read before", previous: &every, current: ScheduleScan{TheaterID: "theater"}, date: "2026-12-26", movieNo: "3"},
		{name: "no previous scan", current: current, date: "2026-12-26", movieNo: "1"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			journal := &openingJournalFake{}
			now := seen
			openings := loadedOpenings(t, journal, &now)
			if test.previous != nil {
				openings.FinishScan(*test.previous)
			}
			observe(t, openings, test.current, openingCapture(test.date, seen, openingShowtime("a", test.movieNo, "imax")))
			got := journal.last().Openings
			if test.dated != (len(got) == 1) || (test.dated && !got[0].NotBefore.Equal(start)) {
				t.Fatalf("openings = %+v, dated = %v", got, test.dated)
			}
		})
	}
}

func TestADateThatCouldNotBeReadDatesNothingOnItsNextRead(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	journal := &openingJournalFake{}
	openings := loadedOpenings(t, journal, &start)
	scan := ScheduleScan{TheaterID: "theater", StartedAt: start}
	openings.FinishScan(ScheduleScan{TheaterID: "theater", StartedAt: start.Add(-time.Minute)})

	observe(t, openings, scan, failedCapture("2026-12-26"))
	observe(t, openings, scan, openingCapture("2026-12-26", start, openingShowtime("a", "1", "imax")))
	if got := journal.last().Openings; len(got) != 0 {
		t.Fatalf("openings after an unread listing = %+v, want none", got)
	}

	// A failed read after a full one keeps the window from the full one.
	observe(t, openings, scan, failedCapture("2026-12-26"))
	observe(t, openings, scan, openingCapture("2026-12-26", start.Add(time.Minute), openingShowtime("b", "1", "imax")))
	if got := journal.last().Openings; len(got) != 1 || !got[0].NotBefore.Equal(start) {
		t.Fatalf("openings = %+v, want b dated from the last full read", got)
	}
	observe(t, openings, scan, nil)
	observe(t, openings, scan, &observationpb.Capture{})
}

func TestOpeningsWithAWideWindowAreNotCounted(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	journal := &openingJournalFake{}
	openings := loadedOpenings(t, journal, &start)
	scan := ScheduleScan{TheaterID: "theater", StartedAt: start}
	observe(t, openings, scan, openingCapture("2026-12-26", start))
	observe(t, openings, scan, openingCapture("2026-12-26", start.Add(openingPrecision+time.Second), openingShowtime("a", "1", "imax")))
	if got := journal.last().Openings; len(got) != 0 {
		t.Fatalf("openings = %+v, want none after a stopped scanner", got)
	}
}

func TestShowtimesOpenedTogetherFormOneOpening(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	journal := &openingJournalFake{}
	openings := loadedOpenings(t, journal, &start)
	monitor := ScheduleScan{TheaterID: "theater", StartedAt: start, MovieNo: "1"}
	survey := ScheduleScan{TheaterID: "theater", StartedAt: start}
	for _, date := range []string{"2026-12-26", "2026-12-27"} {
		observe(t, openings, monitor, openingCapture(date, start))
	}
	observe(t, openings, survey, openingCapture("2026-12-28", start.Add(-4*time.Minute)))

	// The monitored dates show the opening within 30 seconds; the surveyed
	// date only four minutes later, inside a wider window.
	opened := start.Add(30 * time.Second)
	observe(t, openings, monitor, openingCapture("2026-12-26", opened, openingShowtime("a", "1", "imax"), openingShowtime("b", "1", "imax")))
	observe(t, openings, monitor, openingCapture("2026-12-27", opened.Add(3*time.Second), openingShowtime("c", "1", "imax"), openingShowtime("x", "1", "4dx")))
	observe(t, openings, survey, openingCapture("2026-12-28", start.Add(4*time.Minute), openingShowtime("d", "2", "imax")))
	// The same date read again a minute later shows a separate opening.
	observe(t, openings, monitor, openingCapture("2026-12-26", opened.Add(time.Minute), openingShowtime("e", "1", "imax")))

	got := journal.last().Openings
	want := []Opening{
		{TheaterID: "theater", AuditoriumID: "imax", AuditoriumName: "imax 관", NotBefore: start, FirstSeen: opened,
			Dates: []string{"2026-12-26", "2026-12-27", "2026-12-28"}, Movies: []string{"영화 1", "영화 2"}, Showtimes: 4},
		{TheaterID: "theater", AuditoriumID: "4dx", AuditoriumName: "4dx 관", NotBefore: start, FirstSeen: opened.Add(3 * time.Second),
			Dates: []string{"2026-12-27"}, Movies: []string{"영화 1"}, Showtimes: 1},
		{TheaterID: "theater", AuditoriumID: "imax", AuditoriumName: "imax 관", NotBefore: opened, FirstSeen: opened.Add(time.Minute),
			Dates: []string{"2026-12-26"}, Movies: []string{"영화 1"}, Showtimes: 1},
	}
	if len(got) != len(want) {
		t.Fatalf("openings = %+v, want %+v", got, want)
	}
	for index := range want {
		if !openingsEqual(got[index], want[index]) {
			t.Fatalf("opening %d = %+v, want %+v", index, got[index], want[index])
		}
	}
}

func TestASurveyOpeningSeenBeforeTheMonitorNarrowsToTheMonitorWindow(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	history := OpeningHistory{}
	history.add(Opening{TheaterID: "t", AuditoriumID: "a", NotBefore: start, FirstSeen: start.Add(4 * time.Minute), Dates: []string{"2026-12-28"}, Showtimes: 1})
	history.add(Opening{TheaterID: "t", AuditoriumID: "a", NotBefore: start.Add(time.Minute), FirstSeen: start.Add(90 * time.Second),
		Dates: []string{"2026-12-26"}, Showtimes: 1, TheaterName: "용산", AuditoriumName: "IMAX"})
	got := history.Openings
	if len(got) != 1 || !got[0].NotBefore.Equal(start.Add(time.Minute)) || !got[0].FirstSeen.Equal(start.Add(90*time.Second)) ||
		got[0].TheaterName != "용산" || got[0].AuditoriumName != "IMAX" || !slices.Equal(got[0].Dates, []string{"2026-12-26", "2026-12-28"}) {
		t.Fatalf("openings = %+v", got)
	}
}

func TestOpeningsAreNotRecordedUntilTheJournalLoads(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	journal := &openingJournalFake{loadErr: errors.New("unreadable")}
	openings := NewShowtimeOpenings(journal, func() time.Time { return start })
	if err := openings.Load(t.Context()); err == nil {
		t.Fatal("Load() succeeded with an unreadable journal")
	}
	observe(t, openings, ScheduleScan{TheaterID: "theater"}, openingCapture("2026-12-26", start, openingShowtime("a", "1", "imax")))
	if len(journal.puts) != 0 {
		t.Fatal("recorded before the journal loaded")
	}
	if err := openings.SetSurveyTheaters(t.Context(), []string{"theater"}); err == nil {
		t.Fatal("SetSurveyTheaters() succeeded before the journal loaded")
	}
}

func TestAJournalWriteFailureIsReturned(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	journal := &openingJournalFake{putErr: errors.New("disk full")}
	openings := loadedOpenings(t, journal, &start)
	if err := openings.Observe(t.Context(), ScheduleScan{TheaterID: "theater"}, openingCapture("2026-12-26", start)); err == nil {
		t.Fatal("Observe() hid a journal write failure")
	}
}

func TestOldOpeningsAndPastShowtimesAreForgotten(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	old := Opening{TheaterID: "t", AuditoriumID: "a", NotBefore: now.Add(-openingRetention - time.Hour), FirstSeen: now.Add(-openingRetention - time.Minute), Dates: []string{"2025-12-30"}}
	kept := Opening{TheaterID: "t", AuditoriumID: "a", NotBefore: now.Add(-time.Hour), FirstSeen: now.Add(-time.Minute), Dates: []string{"2026-12-30"}}
	journal := &openingJournalFake{loaded: OpeningHistory{TrackingSince: old.FirstSeen, Openings: []Opening{old, kept}}}
	openings := loadedOpenings(t, journal, &now)
	scan := ScheduleScan{TheaterID: "theater", StartedAt: now}
	observe(t, openings, scan, openingCapture("2026-12-20", now, openingShowtime("a", "1", "imax")))
	observe(t, openings, scan, openingCapture("2026-12-20", now.Add(time.Minute), openingShowtime("b", "1", "imax")))
	if got := journal.last().Openings; len(got) != 2 || !openingsEqual(got[0], kept) {
		t.Fatalf("openings = %+v, want the old one dropped", got)
	}

	// Two days on, the showtimes and reads of the 20th are forgotten.
	now = now.Add(48 * time.Hour)
	observe(t, openings, scan, openingCapture("2026-12-22", now))
	openings.mu.Lock()
	_, knownA := openings.known["a"]
	_, readOld := openings.read["theater\x002026-12-20"]
	_, readNew := openings.read["theater\x002026-12-22"]
	openings.mu.Unlock()
	if knownA || readOld || !readNew {
		t.Fatalf("known a = %v, read of the 20th = %v, of the 22nd = %v", knownA, readOld, readNew)
	}
}

func TestStalestDatesComeFirst(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	journal := &openingJournalFake{}
	openings := loadedOpenings(t, journal, &start)
	scan := ScheduleScan{TheaterID: "theater"}
	observe(t, openings, scan, openingCapture("2026-12-21", start.Add(time.Minute)))
	observe(t, openings, scan, openingCapture("2026-12-22", start))
	observe(t, openings, ScheduleScan{TheaterID: "other"}, openingCapture("2026-12-23", start))
	listed := []string{"2026-12-21", "2026-12-22", "2026-12-23", "2026-12-24"}
	later := start.Add(time.Hour)
	if got := openings.StalestDates("theater", listed, 3, later); !slices.Equal(got, []string{"2026-12-23", "2026-12-24", "2026-12-22"}) {
		t.Fatalf("StalestDates() = %v", got)
	}
	if got := openings.StalestDates("theater", listed, 4, start.Add(time.Minute)); !slices.Equal(got, []string{"2026-12-23", "2026-12-24", "2026-12-22"}) {
		t.Fatalf("StalestDates() leaving out a fresh read = %v", got)
	}
	if got := openings.StalestDates("theater", listed, -1, later); len(got) != 0 {
		t.Fatalf("StalestDates() with no room = %v", got)
	}
}

func TestSurveyTheatersAreKeptInTheJournal(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	journal := &openingJournalFake{}
	openings := loadedOpenings(t, journal, &start)
	if openings.SurveyTheaters() != nil {
		t.Fatal("a never-chosen survey list is not nil")
	}
	for _, invalid := range [][]string{{"a", "b", "c", "d", "e"}, {"a", "a"}, {""}} {
		if err := openings.SetSurveyTheaters(t.Context(), invalid); !errors.Is(err, ErrInvalidSurvey) {
			t.Fatalf("SetSurveyTheaters(%v) = %v, want ErrInvalidSurvey", invalid, err)
		}
	}
	if err := openings.SetSurveyTheaters(t.Context(), []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if got := journal.last().SurveyTheaterIDs; !slices.Equal(got, []string{"a", "b"}) || !slices.Equal(openings.SurveyTheaters(), got) {
		t.Fatalf("survey theaters = %v", got)
	}
	journal.putErr = errors.New("disk full")
	if err := openings.SetSurveyTheaters(t.Context(), []string{}); err == nil {
		t.Fatal("SetSurveyTheaters() hid a journal write failure")
	}
	if got := openings.SurveyTheaters(); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("survey theaters after a failed write = %v, want the previous list", got)
	}
}

func TestTheReportGroupsOpeningsByTheaterAndAuditorium(t *testing.T) {
	t.Parallel()
	korea := time.FixedZone("KST", 9*60*60)
	opening := func(theater, auditorium string, notBefore time.Time, dates ...string) Opening {
		return Opening{
			TheaterID: theater, TheaterName: theater + " 극장", AuditoriumID: auditorium, AuditoriumName: auditorium + " 관",
			NotBefore: notBefore, FirstSeen: notBefore.Add(time.Minute), Dates: dates, Showtimes: len(dates),
		}
	}
	// Monday 2026-12-14 13:59:40 KST to 14:00:40 is counted at 14:00:10.
	monday := time.Date(2026, 12, 14, 13, 59, 40, 0, korea)
	history := OpeningHistory{
		TrackingSince:    monday.Add(-time.Hour),
		SurveyTheaterIDs: []string{"b"},
		Openings: []Opening{
			opening("a", "imax", monday, "2026-12-28"),
			opening("b", "1", monday.Add(time.Hour), "2026-12-20"),
			opening("a", "imax", monday.Add(72*time.Hour), "2026-12-31", "2027-01-01"),
			opening("a", "4dx", monday.Add(-24*time.Hour), "2026-12-20"),
		},
	}
	history.Openings[0].Movies = []string{"듄"}
	for index := range 25 {
		history.Openings = append(history.Openings, opening("b", "2", monday.Add(time.Duration(index)*time.Hour), "2026-12-30"))
	}
	journal := &openingJournalFake{loaded: history}
	now := monday
	report := loadedOpenings(t, journal, &now).Report()

	if !report.TrackingSince.Equal(history.TrackingSince) || !slices.Equal(report.SurveyTheaterIDs, []string{"b"}) || len(report.Theaters) != 2 {
		t.Fatalf("report = %+v", report)
	}
	b, a := report.Theaters[0], report.Theaters[1]
	if b.TheaterID != "b" || b.TheaterName != "b 극장" || b.OpeningCount != 26 || b.Auditoriums[0].AuditoriumID != "2" ||
		len(b.Auditoriums[0].Recent) != recentOpeningsShown || !b.Auditoriums[0].Recent[0].FirstSeen.After(b.Auditoriums[0].Recent[1].FirstSeen) {
		t.Fatalf("theater b = %+v", b)
	}
	if a.TheaterID != "a" || a.OpeningCount != 3 || len(a.Auditoriums) != 2 || a.Auditoriums[0].AuditoriumID != "imax" {
		t.Fatalf("theater a = %+v", a)
	}
	imax := a.Auditoriums[0]
	if imax.AuditoriumName != "imax 관" || imax.OpeningCount != 2 || imax.Hours[14] != 2 || imax.Weekdays[1] != 1 || imax.Weekdays[4] != 1 {
		t.Fatalf("imax = %+v", imax)
	}
	if latest := imax.Recent[0]; latest.LeadDays != 14 || latest.Showtimes != 2 || latest.Movies == nil || len(latest.Movies) != 0 {
		t.Fatalf("latest imax opening = %+v", latest)
	}
	if first := imax.Recent[1]; first.LeadDays != 14 || !slices.Equal(first.Movies, []string{"듄"}) {
		t.Fatalf("first imax opening = %+v", first)
	}
	if empty := loadedOpenings(t, &openingJournalFake{}, &now).Report(); empty.Theaters == nil || empty.SurveyTheaterIDs == nil {
		t.Fatalf("empty report = %+v, want empty lists", empty)
	}
	if leadDays(monday, "not a date") != 0 {
		t.Fatal("leadDays() of an unreadable date is not 0")
	}
}

func TestMissedNeedsAReadableDateWhenWeekdaysAreSet(t *testing.T) {
	t.Parallel()
	scan := ScheduleScan{TheaterID: "theater", Weekdays: []int32{1}}
	if scan.missed(scan, "not a date", "") {
		t.Fatal("missed() of an unreadable date is true")
	}
}
