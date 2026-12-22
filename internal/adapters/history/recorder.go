// Package history keeps what CGV showed over time, the free seats of every
// showtime and the state of every seat looked at, for later analysis. It holds
// no accounts, monitors or bookings. Recording never holds up a scan or a look:
// when the database is slow or away, observations wait and then are dropped.
package history

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/cineko-org/client/internal/logging"
)

const (
	// queuedObservations is how many observations wait for the recorder. A scan
	// adds about one a second and the seat pages one every few seconds.
	queuedObservations = 1024
	flushInterval      = 5 * time.Second
	writeTimeout       = 20 * time.Second
	closeTimeout       = 10 * time.Second
	retryInterval      = 30 * time.Second
	// maxPendingRows bounds what waits for a database that is away. A row
	// takes about 150 bytes.
	maxPendingRows = 200_000
	// showtimeKept is how long after its start a showtime is still followed.
	showtimeKept = 6 * time.Hour
)

// Showtime describes one showtime. Fields that are not known stay zero.
type Showtime struct {
	ID           string
	TheaterID    string
	Theater      string
	AuditoriumID string
	Auditorium   string
	MovieID      string
	Movie        string
	StartsAt     time.Time
	EndsAt       time.Time
	Capacity     int
}

// Total is the number of free seats the schedule lists for a showtime.
type Total struct {
	Showtime Showtime
	Free     int
}

// SeatState is CGV's status code of a seat and whether it can be chosen.
type SeatState struct {
	Status    string
	Available bool
}

// observation is one read of CGV: a schedule or the seats of one showtime.
type observation struct {
	at       time.Time
	totals   []Total
	showtime Showtime
	seats    map[string]SeatState
}

// totalRow and seatRow are changes to be stored. PreviousRead is when the
// value was last seen before the change, and zero when that is not known.
type totalRow struct {
	Showtime         string
	At, PreviousRead time.Time
	Free             int
}

type seatRow struct {
	Showtime, Seat   string
	At, PreviousRead time.Time
	State            SeatState
}

type batch struct {
	showtimes map[string]Showtime
	totals    []totalRow
	seats     []seatRow
}

func (pending *batch) rows() int {
	return len(pending.showtimes) + len(pending.totals) + len(pending.seats)
}

// database stores the changes. load returns the last known values of the
// showtimes that start after since.
type database interface {
	load(ctx context.Context, since time.Time) (map[string]*followed, error)
	write(ctx context.Context, pending *batch) error
	close()
}

// followed is the last known state of one showtime.
type followed struct {
	startsAt time.Time
	free     int
	hasFree  bool
	freeRead time.Time
	seats    map[string]SeatState
	seatRead time.Time
	touched  time.Time
}

// Recorder writes observations in the background. A nil Recorder records
// nothing.
type Recorder struct {
	database database
	queue    chan observation
	stop     context.CancelFunc
	closing  chan struct{}
	done     chan struct{}

	mu      sync.Mutex
	closed  bool
	dropped int
}

func newRecorder(store database) *Recorder {
	ctx, stop := context.WithCancel(context.Background())
	recorder := &Recorder{
		database: store, queue: make(chan observation, queuedObservations), stop: stop,
		closing: make(chan struct{}), done: make(chan struct{}),
	}
	go recorder.run(ctx)
	return recorder
}

// Schedule records one complete read of a schedule.
func (recorder *Recorder) Schedule(at time.Time, totals []Total) {
	recorder.add(observation{at: at, totals: totals})
}

// Seats records one look at every seat of a showtime.
func (recorder *Recorder) Seats(at time.Time, showtime Showtime, seats map[string]SeatState) {
	recorder.add(observation{at: at, showtime: showtime, seats: seats})
}

func (recorder *Recorder) add(seen observation) {
	if recorder == nil {
		return
	}
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	if recorder.closed {
		return
	}
	select {
	case recorder.queue <- seen:
	default:
		recorder.dropped++
	}
}

func (recorder *Recorder) takeDropped() int {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	dropped := recorder.dropped
	recorder.dropped = 0
	return dropped
}

// Close writes what is still waiting, within closeTimeout.
func (recorder *Recorder) Close() {
	if recorder == nil {
		return
	}
	recorder.mu.Lock()
	closed := recorder.closed
	recorder.closed = true
	recorder.mu.Unlock()
	if !closed {
		close(recorder.closing)
		close(recorder.queue)
	}
	select {
	case <-recorder.done:
	case <-time.After(closeTimeout):
		recorder.stop()
		<-recorder.done
	}
}

// run follows the observations. Everything it holds belongs to it alone.
func (recorder *Recorder) run(ctx context.Context) {
	defer close(recorder.done)
	defer recorder.database.close()
	known := recorder.awaitState(ctx)
	if known == nil {
		return
	}
	state := tracker{known: known, pending: batch{showtimes: map[string]Showtime{}}}
	var retryAt time.Time
	failing := false
	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()
	flush := func(now time.Time) {
		if dropped := recorder.takeDropped(); dropped > 0 {
			logging.WarnUnexpected(ctx, "history.observations.dropped", "history", "record_history",
				"every observation is recorded", "the recorder fell behind", "observations", dropped)
		}
		if state.pending.rows() == 0 {
			return
		}
		writeContext, cancel := context.WithTimeout(ctx, writeTimeout)
		defer cancel()
		if err := recorder.database.write(writeContext, &state.pending); err != nil {
			retryAt = now.Add(retryInterval)
			if !failing {
				logging.WarnUnexpected(ctx, "history.write.failed", "history", "write_history",
					"changes stored", "the changes wait for the database", "rows", state.pending.rows(), "error", err.Error())
			}
			failing = true
			return
		}
		if failing {
			logging.Info(ctx, "history.write.recovered", "event", "history.write.recovered", "scenario", "history",
				"operation", "write_history", "outcome", "succeeded", "rows", state.pending.rows())
		}
		failing = false
		state.pending = batch{showtimes: map[string]Showtime{}}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case seen, open := <-recorder.queue:
			if !open {
				flush(time.Now())
				return
			}
			if state.pending.rows() < maxPendingRows {
				state.observe(seen)
			}
		case now := <-ticker.C:
			if now.After(retryAt) {
				flush(now)
			}
			state.forgetEnded(now)
		}
	}
}

// awaitState reads the last known values, trying until the database answers.
// It returns nil when the recorder stops first.
func (recorder *Recorder) awaitState(ctx context.Context) map[string]*followed {
	reported := false
	for {
		loadContext, cancel := context.WithTimeout(ctx, writeTimeout)
		known, err := recorder.database.load(loadContext, time.Now().Add(-showtimeKept))
		cancel()
		if err == nil {
			logging.Info(ctx, "history.ready", "event", "history.ready", "scenario", "history",
				"operation", "load_history", "outcome", "succeeded", "showtimes", len(known))
			return known
		}
		if !reported && !errors.Is(err, context.Canceled) {
			reported = true
			logging.WarnUnexpected(ctx, "history.load.failed", "history", "load_history",
				"history database answers", "nothing is recorded until it does", "error", err.Error())
		}
		timer := time.NewTimer(retryInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-recorder.closing:
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

// tracker turns observations into changes.
type tracker struct {
	known   map[string]*followed
	pending batch
}

func (state *tracker) observe(seen observation) {
	for _, total := range seen.totals {
		state.observeTotal(seen.at, total)
	}
	if seen.showtime.ID != "" {
		state.observeSeats(seen)
	}
}

// follow returns the state of a showtime and stores the showtime itself the
// first time this run meets it.
func (state *tracker) follow(showtime Showtime, at time.Time) *followed {
	known := state.known[showtime.ID]
	if known == nil {
		known = &followed{}
		state.known[showtime.ID] = known
	}
	if known.touched.IsZero() || known.startsAt.IsZero() && !showtime.StartsAt.IsZero() {
		state.pending.showtimes[showtime.ID] = showtime
	}
	if !showtime.StartsAt.IsZero() {
		known.startsAt = showtime.StartsAt
	}
	known.touched = at
	return known
}

func (state *tracker) observeTotal(at time.Time, total Total) {
	if total.Showtime.ID == "" {
		return
	}
	known := state.follow(total.Showtime, at)
	if !known.hasFree || known.free != total.Free {
		state.pending.totals = append(state.pending.totals, totalRow{
			Showtime: total.Showtime.ID, At: at, PreviousRead: known.freeRead, Free: total.Free,
		})
	}
	known.free, known.hasFree, known.freeRead = total.Free, true, at
}

func (state *tracker) observeSeats(seen observation) {
	known := state.follow(seen.showtime, seen.at)
	if seen.at.Before(known.seatRead) {
		return
	}
	if known.seats == nil {
		known.seats = make(map[string]SeatState, len(seen.seats))
	}
	for seat, now := range seen.seats {
		if before, listed := known.seats[seat]; listed && before == now {
			continue
		}
		known.seats[seat] = now
		state.pending.seats = append(state.pending.seats, seatRow{
			Showtime: seen.showtime.ID, Seat: seat, At: seen.at, PreviousRead: known.seatRead, State: now,
		})
	}
	known.seatRead = seen.at
}

// forgetEnded drops showtimes that started a while ago, or that nothing has
// described or read for as long.
func (state *tracker) forgetEnded(now time.Time) {
	for id, known := range state.known {
		last := known.startsAt
		if last.IsZero() {
			last = known.touched
		}
		if now.Sub(last) > showtimeKept {
			delete(state.known, id)
		}
	}
}
