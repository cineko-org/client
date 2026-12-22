package history

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// memory is a database that keeps every batch, and can be away.
type memory struct {
	mu        sync.Mutex
	away      bool
	known     map[string]*followed
	showtimes map[string]Showtime
	totals    []totalRow
	seats     []seatRow
	closed    bool
}

func (store *memory) load(context.Context, time.Time) (map[string]*followed, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.away {
		return nil, errors.New("away")
	}
	if store.known == nil {
		return map[string]*followed{}, nil
	}
	return store.known, nil
}

func (store *memory) write(_ context.Context, pending *batch) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.away {
		return errors.New("away")
	}
	if store.showtimes == nil {
		store.showtimes = map[string]Showtime{}
	}
	for id, showtime := range pending.showtimes {
		store.showtimes[id] = showtime
	}
	store.totals = append(store.totals, pending.totals...)
	store.seats = append(store.seats, pending.seats...)
	return nil
}

func (store *memory) close() {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.closed = true
}

func (store *memory) setAway(away bool) {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.away = away
}

func (store *memory) counts() (totals, seats int) {
	store.mu.Lock()
	defer store.mu.Unlock()
	return len(store.totals), len(store.seats)
}

func imax(start time.Time) Showtime {
	return Showtime{ID: "showtime-1", Theater: "용산아이파크몰", Auditorium: "IMAX관", Movie: "Dune", StartsAt: start, EndsAt: start.Add(3 * time.Hour), Capacity: 624}
}

func TestRecorderStoresOnlyChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &memory{}
		recorder := newRecorder(store)
		first := time.Now()
		showtime := imax(first.Add(48 * time.Hour))
		recorder.Schedule(first, []Total{{Showtime: showtime, Free: 2}, {Free: 9}})
		recorder.Seats(first, Showtime{ID: showtime.ID}, map[string]SeatState{"E10": {"00", true}, "E11": {"01", false}})
		second := first.Add(time.Minute)
		recorder.Schedule(second, []Total{{Showtime: showtime, Free: 2}})
		recorder.Seats(second, Showtime{ID: showtime.ID}, map[string]SeatState{"E10": {"00", true}, "E11": {"01", false}})
		third := second.Add(time.Minute)
		recorder.Schedule(third, []Total{{Showtime: showtime, Free: 1}})
		recorder.Seats(third, Showtime{ID: showtime.ID}, map[string]SeatState{"E10": {"04", false}, "E11": {"01", false}})
		// A look that finished late must not undo a newer one.
		recorder.Seats(second, Showtime{ID: showtime.ID}, map[string]SeatState{"E10": {"00", true}})
		recorder.Close()

		if len(store.showtimes) != 1 || store.showtimes[showtime.ID] != showtime {
			t.Fatalf("showtimes = %+v", store.showtimes)
		}
		if len(store.totals) != 2 || store.totals[0].Free != 2 || !store.totals[0].PreviousRead.IsZero() ||
			store.totals[1] != (totalRow{Showtime: showtime.ID, At: third, PreviousRead: second, Free: 1}) {
			t.Fatalf("totals = %+v", store.totals)
		}
		if len(store.seats) != 3 || store.seats[2] != (seatRow{
			Showtime: showtime.ID, Seat: "E10", At: third, PreviousRead: second, State: SeatState{Status: "04"},
		}) {
			t.Fatalf("seats = %+v", store.seats)
		}
		if !store.closed {
			t.Fatal("the database stayed open")
		}
	})
}

func TestRecorderContinuesFromStoredState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		showtime := imax(now.Add(48 * time.Hour))
		store := &memory{known: map[string]*followed{showtime.ID: {
			startsAt: showtime.StartsAt, free: 2, hasFree: true, seats: map[string]SeatState{"E10": {"00", true}},
		}}}
		recorder := newRecorder(store)
		recorder.Schedule(now, []Total{{Showtime: showtime, Free: 2}})
		recorder.Seats(now, showtime, map[string]SeatState{"E10": {"01", false}})
		recorder.Close()
		if totals, seats := store.counts(); totals != 0 || seats != 1 {
			t.Fatalf("totals %d, seats %d", totals, seats)
		}
		if !store.seats[0].PreviousRead.IsZero() {
			t.Fatalf("a read before the restart is not known, got %v", store.seats[0].PreviousRead)
		}
	})
}

func TestRecorderWaitsForTheDatabase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &memory{away: true}
		recorder := newRecorder(store)
		showtime := imax(time.Now().Add(48 * time.Hour))
		recorder.Schedule(time.Now(), []Total{{Showtime: showtime, Free: 3}})
		time.Sleep(retryInterval / 2)
		store.setAway(false)
		time.Sleep(retryInterval)
		if totals, _ := store.counts(); totals != 1 {
			t.Fatalf("totals after the first connection = %d", totals)
		}
		store.setAway(true)
		recorder.Schedule(time.Now(), []Total{{Showtime: showtime, Free: 2}})
		time.Sleep(flushInterval + time.Second)
		recorder.Schedule(time.Now(), []Total{{Showtime: showtime, Free: 1}})
		store.setAway(false)
		time.Sleep(retryInterval + flushInterval)
		if totals, _ := store.counts(); totals != 3 {
			t.Fatalf("totals after the database came back = %d", totals)
		}
		recorder.Close()
	})
}

func TestRecorderDropsWhatDoesNotFit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &memory{away: true}
		recorder := newRecorder(store)
		synctest.Wait()
		for range queuedObservations + 7 {
			recorder.Schedule(time.Now(), nil)
		}
		if dropped := recorder.takeDropped(); dropped != 7 {
			t.Fatalf("dropped = %d", dropped)
		}
		recorder.Close()
		recorder.Close()
		recorder.Schedule(time.Now(), nil)
	})
}

func TestTrackerForgetsEndedShowtimes(t *testing.T) {
	now := time.Now()
	state := tracker{known: map[string]*followed{}, pending: batch{showtimes: map[string]Showtime{}}}
	ended, coming := imax(now.Add(-showtimeKept-time.Minute)), imax(now)
	coming.ID = "showtime-2"
	state.observe(observation{at: now, totals: []Total{{Showtime: ended}, {Showtime: coming}}})
	state.observe(observation{at: now, showtime: Showtime{ID: "undescribed"}})
	state.forgetEnded(now)
	if len(state.known) != 2 || state.known[ended.ID] != nil {
		t.Fatalf("known = %v", state.known)
	}
	state.forgetEnded(now.Add(showtimeKept + time.Minute))
	if len(state.known) != 0 {
		t.Fatalf("known = %v", state.known)
	}
}

func TestOpenFromEnvironment(t *testing.T) {
	t.Setenv(databaseURLFileEnv, "")
	recorder, err := OpenFromEnvironment()
	if recorder != nil || err != nil {
		t.Fatalf("recorder %v, error %v", recorder, err)
	}
	recorder.Schedule(time.Now(), nil)
	recorder.Seats(time.Now(), Showtime{}, nil)
	recorder.Close()

	path := filepath.Join(t.TempDir(), "url")
	t.Setenv(databaseURLFileEnv, path)
	if _, err := OpenFromEnvironment(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file: %v", err)
	}
	if err := os.WriteFile(path, []byte("postgres://cineko:hidden@host:port/cineko"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFromEnvironment(); err == nil || strings.Contains(err.Error(), "hidden") {
		t.Fatalf("invalid URL: %v", err)
	}
}
