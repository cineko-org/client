package application

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestARestartKeepsDatingShowtimesFromTheLastKeptRead(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	now := start
	journal := &openingJournalFake{}
	openings := loadedOpenings(t, journal, &now)
	scan := ScheduleScan{TheaterID: "theater", TheaterName: "용산", StartedAt: start}
	for step := range 4 {
		now = start.Add(time.Duration(step) * 30 * time.Second)
		observe(t, openings, scan, openingCapture("2026-12-26", now, openingShowtime("a", "1", "imax")))
	}
	// The run stops without a clean shutdown: the baseline kept is the one
	// written a minute in, not the last read at 90 seconds.
	kept := start.Add(time.Minute)
	if got := journal.baseline.SavedAt; !got.Equal(kept) {
		t.Fatalf("baseline saved at %v, want %v", got, kept)
	}

	now = start.Add(3 * time.Minute)
	restarted := journal.restarted()
	openings = loadedOpenings(t, restarted, &now)
	observe(t, openings, scan, openingCapture("2026-12-26", now, openingShowtime("a", "1", "imax"), openingShowtime("b", "1", "imax")))
	want := Opening{
		TheaterID: "theater", TheaterName: "용산", AuditoriumID: "imax", AuditoriumName: "imax 관",
		NotBefore: kept, FirstSeen: now, Dates: []string{"2026-12-26"}, Movies: []string{"영화 1"}, Showtimes: 1,
	}
	if got := restarted.last().Openings; len(got) != 1 || !openingsEqual(got[0], want) {
		t.Fatalf("openings after the restart = %+v, want only b dated from the kept read %+v", got, want)
	}
	if got := restarted.last().TrackingSince; !got.Equal(start) {
		t.Fatalf("tracking since %v, want %v", got, start)
	}
}

func TestACleanRestartDatesShowtimesFromTheLastRead(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	now := start
	journal := &openingJournalFake{}
	openings := loadedOpenings(t, journal, &now)
	scan := ScheduleScan{TheaterID: "theater", StartedAt: start}
	observe(t, openings, scan, openingCapture("2026-12-26", start))
	last := start.Add(30 * time.Second)
	now = last
	observe(t, openings, scan, openingCapture("2026-12-26", last, openingShowtime("a", "1", "imax")))
	if err := openings.SaveBaseline(t.Context()); err != nil {
		t.Fatal(err)
	}
	puts := len(journal.baselinePuts)
	if err := openings.SaveBaseline(t.Context()); err != nil || len(journal.baselinePuts) != puts {
		t.Fatalf("an unchanged baseline was written again: %v", err)
	}

	now = last.Add(40 * time.Second)
	restarted := journal.restarted()
	openings = loadedOpenings(t, restarted, &now)
	observe(t, openings, scan, openingCapture("2026-12-26", now, openingShowtime("a", "1", "imax"), openingShowtime("b", "1", "4dx")))
	got := restarted.last().Openings
	if len(got) != 2 || got[1].AuditoriumID != "4dx" || !got[1].NotBefore.Equal(last) || !got[1].FirstSeen.Equal(now) {
		t.Fatalf("openings = %+v, want b dated from the read before the restart", got)
	}
}

func TestAnOpeningKeptBeforeACrashIsNotCountedAgain(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	now := start
	journal := &openingJournalFake{}
	openings := loadedOpenings(t, journal, &now)
	scan := ScheduleScan{TheaterID: "theater", StartedAt: start}
	observe(t, openings, scan, openingCapture("2026-12-26", start))
	// b opens ten seconds after the baseline was written; the history it
	// goes into is written with a baseline of the same moment.
	now = start.Add(10 * time.Second)
	observe(t, openings, scan, openingCapture("2026-12-26", now, openingShowtime("b", "1", "imax")))
	if got := journal.last().Openings; len(got) != 1 {
		t.Fatalf("openings = %+v", got)
	}

	now = start.Add(time.Minute)
	restarted := journal.restarted()
	openings = loadedOpenings(t, restarted, &now)
	observe(t, openings, scan, openingCapture("2026-12-26", now, openingShowtime("b", "1", "imax")))
	if got := restarted.loaded.Openings; len(restarted.puts) != 0 || len(got) != 1 || got[0].Showtimes != 1 {
		t.Fatalf("history written %d times after the restart over %+v, want b counted once", len(restarted.puts), got)
	}
}

func TestAHistoryIsNotWrittenWithoutItsBaseline(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	now := start
	journal := &openingJournalFake{baselinePutErr: errors.New("disk full")}
	openings := loadedOpenings(t, journal, &now)
	if err := openings.Observe(t.Context(), ScheduleScan{TheaterID: "theater"}, openingCapture("2026-12-26", start)); err == nil {
		t.Fatal("Observe() hid a baseline write failure")
	}
	if err := openings.SetSurveyTheaters(t.Context(), []string{"theater"}); err == nil || openings.SurveyTheaters() != nil {
		t.Fatalf("SetSurveyTheaters() = %v with survey %v, want the baseline failure and no change", err, openings.SurveyTheaters())
	}
	if len(journal.puts) != 0 {
		t.Fatalf("history written %d times without its baseline", len(journal.puts))
	}
}

func TestAShowtimeOpenedDuringALongOutageIsNotCounted(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	now := start
	journal := &openingJournalFake{}
	openings := loadedOpenings(t, journal, &now)
	scan := ScheduleScan{TheaterID: "theater", StartedAt: start}
	observe(t, openings, scan, openingCapture("2026-12-26", start, openingShowtime("a", "1", "imax")))

	now = start.Add(openingPrecision + time.Minute)
	restarted := journal.restarted()
	openings = loadedOpenings(t, restarted, &now)
	observe(t, openings, scan, openingCapture("2026-12-26", now, openingShowtime("a", "1", "imax"), openingShowtime("b", "1", "imax")))
	if got := restarted.last().Openings; len(got) != 0 {
		t.Fatalf("openings = %+v, want none after a long outage", got)
	}
	// The read after the outage is the new baseline.
	next := now.Add(30 * time.Second)
	now = next
	observe(t, openings, scan, openingCapture("2026-12-26", next, openingShowtime("b", "1", "imax"), openingShowtime("c", "1", "imax")))
	if got := restarted.last().Openings; len(got) != 1 || got[0].Showtimes != 1 || !got[0].NotBefore.Equal(start.Add(openingPrecision+time.Minute)) {
		t.Fatalf("openings = %+v, want only c", got)
	}
}

func TestARestartKeepsTheScansThatDateNewDates(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	now := start
	journal := &openingJournalFake{}
	openings := loadedOpenings(t, journal, &now)
	old := ScheduleScan{TheaterID: "theater", MovieNo: "2", StartedAt: start.Add(-openingPrecision - time.Second), Listed: []string{"2026-12-19"}}
	previous := ScheduleScan{TheaterID: "theater", MovieNo: "1", StartedAt: start, Weekdays: []int32{6}, Listed: []string{"2026-12-19"}}
	openings.FinishScan(old)
	openings.FinishScan(previous)
	if err := openings.SaveBaseline(t.Context()); err != nil {
		t.Fatal(err)
	}
	scans := journal.baseline.Scans
	if len(scans) != 1 || scans[0].MovieNo != "1" || !slices.Equal(scans[0].Weekdays, []int32{6}) || !slices.Equal(scans[0].Listed, []string{"2026-12-19"}) {
		t.Fatalf("kept scans = %+v, want only the recent one", scans)
	}

	now = start.Add(time.Minute)
	restarted := journal.restarted()
	openings = loadedOpenings(t, restarted, &now)
	current := ScheduleScan{TheaterID: "theater", MovieNo: "1", StartedAt: now, Weekdays: []int32{6}}
	observe(t, openings, current, openingCapture("2026-12-26", now, openingShowtime("a", "1", "imax")))
	if got := restarted.last().Openings; len(got) != 1 || !got[0].NotBefore.Equal(start) {
		t.Fatalf("openings = %+v, want a dated from the scan before the restart", got)
	}
}

func TestTheBaselineForgetsPastDates(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	now := start
	journal := &openingJournalFake{}
	openings := loadedOpenings(t, journal, &now)
	scan := ScheduleScan{TheaterID: "theater", StartedAt: start}
	observe(t, openings, scan, openingCapture("2026-12-20", start, openingShowtime("a", "1", "imax")))
	observe(t, openings, scan, openingCapture("2026-12-23", start, openingShowtime("b", "1", "imax")))
	if err := openings.SaveBaseline(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := journal.baseline; len(got.Known) != 2 || len(got.Reads) != 2 {
		t.Fatalf("baseline = %+v, want both dates", got)
	}

	// Two days on, a restart drops the 20th from what it loads, and the
	// next baseline written leaves it out.
	now = start.Add(48 * time.Hour)
	restarted := journal.restarted()
	openings = loadedOpenings(t, restarted, &now)
	openings.mu.Lock()
	_, knownA := openings.known["a"]
	_, knownB := openings.known["b"]
	openings.mu.Unlock()
	if knownA || !knownB {
		t.Fatalf("known a = %v, b = %v after loading two days on", knownA, knownB)
	}
	observe(t, openings, scan, openingCapture("2026-12-23", now, openingShowtime("b", "1", "imax")))
	got := restarted.baseline
	if !slices.Equal(got.Known["2026-12-23"], []string{"b"}) || len(got.Known) != 1 ||
		len(got.Reads) != 1 || got.Reads[0].Date != "2026-12-23" || !got.Reads[0].ReadAt.Equal(now) {
		t.Fatalf("baseline = %+v, want only the 23rd", got)
	}
}

func TestAnUnreadableBaselineIsNeverOverwritten(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	journal := &openingJournalFake{baselineLoadErr: errors.New("decode opening-baseline.json: unexpected end of JSON input")}
	openings := NewShowtimeOpenings(journal, func() time.Time { return start })
	if err := openings.Load(t.Context()); err == nil {
		t.Fatal("Load() succeeded with an unreadable baseline")
	}
	observe(t, openings, ScheduleScan{TheaterID: "theater"}, openingCapture("2026-12-26", start, openingShowtime("a", "1", "imax")))
	openings.FinishScan(ScheduleScan{TheaterID: "theater", StartedAt: start})
	if err := openings.SaveBaseline(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(journal.baselinePuts) != 0 || len(journal.puts) != 0 {
		t.Fatalf("wrote %d baselines and %d histories over an unreadable baseline", len(journal.baselinePuts), len(journal.puts))
	}
}

func TestAMissingOrForeignBaselineStartsFresh(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	foreign := OpeningBaseline{
		Version: openingBaselineVersion + 1, Known: map[string][]string{"2026-12-26": {"a"}},
		Reads: []BaselineRead{{TheaterID: "theater", Date: "2026-12-26", ReadAt: start.Add(-time.Minute)}},
	}
	for name, baseline := range map[string]OpeningBaseline{"missing": {}, "another version": foreign} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := start
			journal := &openingJournalFake{baseline: baseline}
			openings := loadedOpenings(t, journal, &now)
			scan := ScheduleScan{TheaterID: "theater", StartedAt: start}
			observe(t, openings, scan, openingCapture("2026-12-26", start, openingShowtime("a", "1", "imax"), openingShowtime("b", "1", "imax")))
			if got := journal.last().Openings; len(got) != 0 {
				t.Fatalf("openings = %+v, want the first read only to learn the schedule", got)
			}
			if got := journal.baseline; got.Version != openingBaselineVersion || !slices.Equal(got.Known["2026-12-26"], []string{"a", "b"}) {
				t.Fatalf("baseline = %+v, want a fresh one", got)
			}
		})
	}
}

func TestBaselineWritesAreBounded(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	now := start
	journal := &openingJournalFake{loaded: OpeningHistory{TrackingSince: start.Add(-time.Hour)}}
	openings := loadedOpenings(t, journal, &now)
	scan := ScheduleScan{TheaterID: "theater", StartedAt: start, Listed: []string{"2026-12-26", "2026-12-27", "2026-12-28", "2026-12-29"}}
	// Ten minutes of reads every five seconds, across four dates.
	const duration = 10 * time.Minute
	for elapsed := time.Duration(0); elapsed < duration; elapsed += 5 * time.Second {
		now = start.Add(elapsed)
		date := []string{"2026-12-26", "2026-12-27", "2026-12-28", "2026-12-29"}[int(elapsed/(5*time.Second))%4]
		observe(t, openings, scan, openingCapture(date, now, openingShowtime("a-"+date, "1", "imax")))
		openings.FinishScan(scan)
	}
	if got, most := len(journal.baselinePuts), int(duration/openingBaselineInterval); got == 0 || got > most {
		t.Fatalf("baseline writes = %d over %v, want 1 to %d", got, duration, most)
	}
	for index := 1; index < len(journal.baselinePuts); index++ {
		if gap := journal.baselinePuts[index].SavedAt.Sub(journal.baselinePuts[index-1].SavedAt); gap < openingBaselineInterval {
			t.Fatalf("baseline writes %v apart", gap)
		}
	}

	// A write that fails is tried again only after the interval.
	journal.baselinePutErr = errors.New("disk full")
	puts := len(journal.baselinePuts)
	now = now.Add(openingBaselineInterval)
	if err := openings.Observe(t.Context(), scan, openingCapture("2026-12-26", now, openingShowtime("a-2026-12-26", "1", "imax"))); err == nil {
		t.Fatal("Observe() hid a baseline write failure")
	}
	now = now.Add(5 * time.Second)
	observe(t, openings, scan, openingCapture("2026-12-27", now, openingShowtime("a-2026-12-27", "1", "imax")))
	if got := len(journal.baselinePuts); got != puts+1 {
		t.Fatalf("baseline writes = %d, want one try in the interval", got-puts)
	}
}

func TestTheBaselineListsScansInOrder(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	journal := &openingJournalFake{}
	openings := loadedOpenings(t, journal, &now)
	for _, scan := range []ScheduleScan{
		{TheaterID: "b", MovieNo: "1", StartedAt: now},
		{TheaterID: "a", MovieNo: "2", StartedAt: now},
		{TheaterID: "a", MovieNo: "1", StartedAt: now},
	} {
		openings.FinishScan(scan)
	}
	if err := openings.SaveBaseline(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(journal.baseline.Scans))
	for _, scan := range journal.baseline.Scans {
		got = append(got, scan.TheaterID+"/"+scan.MovieNo)
	}
	if want := []string{"a/1", "a/2", "b/1"}; !slices.Equal(got, want) {
		t.Fatalf("kept scans = %v, want %v", got, want)
	}
}
