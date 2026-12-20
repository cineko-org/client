package local

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/application"
)

func TestStoreKeepsTheOpeningHistoryAcrossRestart(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	store, err := Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if history, err := store.LoadOpeningHistory(t.Context()); err != nil || history.SurveyTheaterIDs != nil || history.Openings != nil {
		t.Fatalf("history before the first write = %+v, %v", history, err)
	}
	seen := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	written := application.OpeningHistory{
		TrackingSince: seen.Add(-time.Hour), SurveyTheaterIDs: []string{},
		Openings: []application.Opening{{TheaterID: "t", AuditoriumID: "imax", NotBefore: seen.Add(-30 * time.Second), FirstSeen: seen, Dates: []string{"2026-12-26"}, Showtimes: 3}},
	}
	if err := store.PutOpeningHistory(t.Context(), written); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	read, err := reopened.LoadOpeningHistory(t.Context())
	if err != nil || !read.TrackingSince.Equal(written.TrackingSince) || read.SurveyTheaterIDs == nil || len(read.Openings) != 1 ||
		!read.Openings[0].NotBefore.Equal(written.Openings[0].NotBefore) || !slices.Equal(read.Openings[0].Dates, written.Openings[0].Dates) {
		t.Fatalf("history after restart = %+v, %v", read, err)
	}
}

func TestStoreReadsTheFirstOpeningJournal(t *testing.T) {
	t.Parallel()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	legacy := `[{"showtimeId":"a","firstSeen":"2026-12-20T07:48:00+09:00"},{"showtimeId":"b","firstSeen":"2026-12-20T07:47:30+09:00"}]`
	if err := os.WriteFile(filepath.Join(store.root, openingsFile), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	history, err := store.LoadOpeningHistory(t.Context())
	if want := time.Date(2026, 12, 19, 22, 47, 30, 0, time.UTC); err != nil || !history.TrackingSince.Equal(want) || history.SurveyTheaterIDs != nil {
		t.Fatalf("legacy history = %+v, %v", history, err)
	}
}

func TestStoreRefusesAnUnreadableOpeningJournal(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	store, err := Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	path := filepath.Join(store.root, openingsFile)
	for _, contents := range []string{"{", "[{"} {
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := store.LoadOpeningHistory(t.Context()); err == nil {
			t.Fatalf("a truncated journal %q read as empty", contents)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadOpeningHistory(t.Context()); err == nil {
		t.Fatal("a journal that cannot be read counted as empty")
	}
}
