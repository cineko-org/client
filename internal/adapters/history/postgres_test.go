package history

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestPostgresKeepsHistory needs an empty PostgreSQL database, named by
// CINEKO_TEST_HISTORY_DATABASE_URL.
func TestPostgresKeepsHistory(t *testing.T) {
	databaseURL := os.Getenv("CINEKO_TEST_HISTORY_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("CINEKO_TEST_HISTORY_DATABASE_URL is not set")
	}
	open := func() *postgres {
		store, err := newPostgres(databaseURL)
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	ctx := context.Background()
	now := time.Now().Truncate(time.Microsecond)
	showtime := imax(now.Add(48 * time.Hour))
	recorder := newRecorder(open())
	recorder.Schedule(now, []Total{{Showtime: showtime, Free: 2}})
	recorder.Seats(now, Showtime{ID: "seats-only"}, map[string]SeatState{"A1": {"00", true}})
	recorder.Seats(now, showtime, map[string]SeatState{"E10": {"00", true}, "E11": {"01", false}})
	recorder.Schedule(now.Add(time.Minute), []Total{{Showtime: showtime, Free: 1}})
	recorder.Seats(now.Add(time.Minute), showtime, map[string]SeatState{"E10": {"04", false}, "E11": {"01", false}})
	recorder.Close()

	store := open()
	defer store.close()
	known, err := store.load(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	last := known[showtime.ID]
	if len(known) != 1 || last == nil || last.free != 1 || !last.hasFree || !last.startsAt.Equal(showtime.StartsAt) ||
		len(last.seats) != 2 || last.seats["E10"] != (SeatState{Status: "04"}) {
		t.Fatalf("known = %+v", last)
	}

	// A batch whose outcome was lost is written again, and a showtime that is
	// known only by its seats keeps what the schedule said.
	again := &batch{
		showtimes: map[string]Showtime{showtime.ID: {ID: showtime.ID}},
		totals:    []totalRow{{Showtime: showtime.ID, At: now, Free: 2}},
		seats:     []seatRow{{Showtime: showtime.ID, Seat: "E10", At: now, State: SeatState{"00", true}}},
	}
	if err := store.write(ctx, again); err != nil {
		t.Fatal(err)
	}
	var (
		movie                     string
		capacity                  int
		totals, seats, unexpected int
		previous                  time.Time
	)
	if err := store.pool.QueryRow(ctx, `
		select movie, capacity, (select count(*) from free_seat_totals), (select count(*) from seat_changes),
			(select count(*) from showtimes where showtime_id = 'seats-only' and starts_at is not null),
			(select previous_read from seat_changes where status = '04')
		from showtimes where showtime_id = $1`, showtime.ID).Scan(&movie, &capacity, &totals, &seats, &unexpected, &previous); err != nil {
		t.Fatal(err)
	}
	if movie != showtime.Movie || capacity != showtime.Capacity || totals != 2 || seats != 4 || unexpected != 0 || !previous.Equal(now) {
		t.Fatalf("movie %q capacity %d totals %d seats %d unexpected %d previous %v", movie, capacity, totals, seats, unexpected, previous)
	}
}
