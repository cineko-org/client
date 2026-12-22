package history

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// databaseURLFileEnv names the file that holds the PostgreSQL URL. Its role
// needs a schema of its own as the first entry of its search path.
const databaseURLFileEnv = "CINEKO_HISTORY_DATABASE_URL_FILE"

//go:embed schema.sql
var schemaSQL string

// OpenFromEnvironment starts recording into the database named by
// CINEKO_HISTORY_DATABASE_URL_FILE. Without it nothing is recorded, and the
// Recorder is nil.
func OpenFromEnvironment() (*Recorder, error) {
	path := strings.TrimSpace(os.Getenv(databaseURLFileEnv))
	if path == "" {
		return nil, nil
	}
	contents, err := os.ReadFile(filepath.Clean(path)) // #nosec G304 G703 -- the operator names this file.
	if err != nil {
		return nil, fmt.Errorf("read the history database URL: %w", err)
	}
	store, err := newPostgres(strings.TrimSpace(string(contents)))
	if err != nil {
		return nil, err
	}
	return newRecorder(store), nil
}

type postgres struct {
	pool     *pgxpool.Pool
	prepared bool
}

func newPostgres(databaseURL string) (*postgres, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		// The parser's error can quote the URL with its password.
		return nil, errors.New("the history database URL is not valid")
	}
	config.MaxConns = 2
	config.ConnConfig.ConnectTimeout = 10 * time.Second
	config.ConnConfig.RuntimeParams["application_name"] = "cineko"
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("prepare the history database: %w", err)
	}
	return &postgres{pool: pool}, nil
}

func (store *postgres) close() { store.pool.Close() }

func (store *postgres) prepare(ctx context.Context) error {
	if store.prepared {
		return nil
	}
	if _, err := store.pool.Exec(ctx, schemaSQL); err != nil {
		return fmt.Errorf("create the history tables: %w", err)
	}
	store.prepared = true
	return nil
}

func (store *postgres) load(ctx context.Context, since time.Time) (map[string]*followed, error) {
	if err := store.prepare(ctx); err != nil {
		return nil, err
	}
	known := make(map[string]*followed)
	rows, err := store.pool.Query(ctx, `
		select s.showtime_id, s.starts_at, t.free
		from showtimes s
		left join lateral (select free from free_seat_totals where showtime = s.id order by at desc limit 1) t on true
		where s.starts_at > $1`, since)
	if err != nil {
		return nil, fmt.Errorf("read the followed showtimes: %w", err)
	}
	var (
		id       string
		startsAt time.Time
		free     *int
	)
	if _, err := pgx.ForEachRow(rows, []any{&id, &startsAt, &free}, func() error {
		last := &followed{startsAt: startsAt}
		if free != nil {
			last.free, last.hasFree = *free, true
		}
		known[id] = last
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the followed showtimes: %w", err)
	}
	return known, store.loadSeats(ctx, since, known)
}

func (store *postgres) loadSeats(ctx context.Context, since time.Time, known map[string]*followed) error {
	rows, err := store.pool.Query(ctx, `
		select distinct on (c.showtime, c.seat) s.showtime_id, c.seat, c.status, c.available
		from showtimes s join seat_changes c on c.showtime = s.id
		where s.starts_at > $1
		order by c.showtime, c.seat, c.at desc`, since)
	if err != nil {
		return fmt.Errorf("read the last seat states: %w", err)
	}
	var (
		id, seat string
		state    SeatState
	)
	if _, err := pgx.ForEachRow(rows, []any{&id, &seat, &state.Status, &state.Available}, func() error {
		last := known[id]
		if last == nil {
			return nil
		}
		if last.seats == nil {
			last.seats = make(map[string]SeatState)
		}
		last.seats[seat] = state
		return nil
	}); err != nil {
		return fmt.Errorf("read the last seat states: %w", err)
	}
	return nil
}

// write stores the batch in one transaction. Repeating a batch whose outcome
// was lost adds nothing twice.
func (store *postgres) write(ctx context.Context, pending *batch) error {
	transaction, err := store.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("start storing history: %w", err)
	}
	defer func() { _ = transaction.Rollback(context.WithoutCancel(ctx)) }()
	for _, write := range []func(context.Context, pgx.Tx, *batch) error{writeShowtimes, writeTotals, writeSeats} {
		if err := write(ctx, transaction, pending); err != nil {
			return err
		}
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("finish storing history: %w", err)
	}
	return nil
}

func writeShowtimes(ctx context.Context, transaction pgx.Tx, pending *batch) error {
	queries := &pgx.Batch{}
	for _, value := range pending.showtimes {
		queries.Queue(`
			insert into showtimes (showtime_id, theater_id, theater, auditorium_id, auditorium, movie_id, movie, starts_at, ends_at, capacity)
			values ($1, nullif($2, ''), nullif($3, ''), nullif($4, ''), nullif($5, ''), nullif($6, ''), nullif($7, ''), $8, $9, nullif($10, 0))
			on conflict (showtime_id) do update set
				theater_id = coalesce(excluded.theater_id, showtimes.theater_id), theater = coalesce(excluded.theater, showtimes.theater),
				auditorium_id = coalesce(excluded.auditorium_id, showtimes.auditorium_id), auditorium = coalesce(excluded.auditorium, showtimes.auditorium),
				movie_id = coalesce(excluded.movie_id, showtimes.movie_id), movie = coalesce(excluded.movie, showtimes.movie),
				starts_at = coalesce(excluded.starts_at, showtimes.starts_at), ends_at = coalesce(excluded.ends_at, showtimes.ends_at),
				capacity = coalesce(excluded.capacity, showtimes.capacity)`,
			value.ID, value.TheaterID, value.Theater, value.AuditoriumID, value.Auditorium, value.MovieID, value.Movie,
			nullTime(value.StartsAt), nullTime(value.EndsAt), value.Capacity)
	}
	if queries.Len() == 0 {
		return nil
	}
	if err := transaction.SendBatch(ctx, queries).Close(); err != nil {
		return fmt.Errorf("store showtimes: %w", err)
	}
	return nil
}

func writeTotals(ctx context.Context, transaction pgx.Tx, pending *batch) error {
	if len(pending.totals) == 0 {
		return nil
	}
	count := len(pending.totals)
	showtimes, at := make([]string, count), make([]time.Time, count)
	previous, free := make([]*time.Time, count), make([]int32, count)
	for index, row := range pending.totals {
		showtimes[index], at[index], previous[index] = row.Showtime, row.At, nullTime(row.PreviousRead)
		free[index] = int32(min(max(row.Free, 0), 1<<20)) // #nosec G115 -- bounded above.
	}
	if _, err := transaction.Exec(ctx, `
		insert into free_seat_totals (showtime, at, previous_read, free)
		select s.id, r.at, r.previous_read, r.free
		from unnest($1::text[], $2::timestamptz[], $3::timestamptz[], $4::int[]) as r(showtime_id, at, previous_read, free)
		join showtimes s using (showtime_id)
		on conflict do nothing`, showtimes, at, previous, free); err != nil {
		return fmt.Errorf("store free seat totals: %w", err)
	}
	return nil
}

func writeSeats(ctx context.Context, transaction pgx.Tx, pending *batch) error {
	if len(pending.seats) == 0 {
		return nil
	}
	count := len(pending.seats)
	showtimes, at := make([]string, count), make([]time.Time, count)
	previous, seats := make([]*time.Time, count), make([]string, count)
	status, available := make([]string, count), make([]bool, count)
	for index, row := range pending.seats {
		showtimes[index], at[index], previous[index] = row.Showtime, row.At, nullTime(row.PreviousRead)
		seats[index], status[index], available[index] = row.Seat, row.State.Status, row.State.Available
	}
	if _, err := transaction.Exec(ctx, `
		insert into seat_changes (showtime, at, previous_read, seat, status, available)
		select s.id, r.at, r.previous_read, r.seat, r.status, r.available
		from unnest($1::text[], $2::timestamptz[], $3::timestamptz[], $4::text[], $5::text[], $6::bool[])
			as r(showtime_id, at, previous_read, seat, status, available)
		join showtimes s using (showtime_id)
		on conflict do nothing`, showtimes, at, previous, seats, status, available); err != nil {
		return fmt.Errorf("store seat changes: %w", err)
	}
	return nil
}

func nullTime(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}
	return &value
}
