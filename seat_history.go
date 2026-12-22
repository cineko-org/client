package main

import (
	"context"
	"time"

	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/cineko-org/client/internal/adapters/history"
	"github.com/cineko-org/client/internal/domain"
	"github.com/cineko-org/client/internal/logging"
)

// openSeatHistory opens the history. Watching and booking go on without it, so
// a history that cannot be opened is only reported.
func openSeatHistory(ctx context.Context) *history.Recorder {
	recorder, err := history.OpenFromEnvironment()
	if err != nil {
		logging.WarnUnexpected(ctx, "history.open.failed", "history", "open_history",
			"the configured history opens", "nothing is recorded", "error", err.Error())
		return nil
	}
	return recorder
}

// recordSchedule passes the showtimes of a complete schedule read on to the
// history.
func recordSchedule(recorder *history.Recorder, theater *catalogpb.Theater, captures []*observationpb.Capture) {
	if recorder == nil {
		return
	}
	for _, capture := range captures {
		if !capture.GetComplete() || len(capture.GetShowtimes()) == 0 {
			continue
		}
		at := time.Now()
		if observed := capture.GetObservedAt(); observed != nil {
			at = observed.AsTime()
		}
		totals := make([]history.Total, 0, len(capture.GetShowtimes()))
		for _, showtime := range capture.GetShowtimes() {
			totals = append(totals, history.Total{Free: int(showtime.GetAvailableSeats()), Showtime: history.Showtime{
				ID: showtime.GetId(), TheaterID: showtime.GetTheaterId(), Theater: theater.GetName(),
				AuditoriumID: showtime.GetAuditorium().GetId(), Auditorium: showtime.GetAuditorium().GetName(),
				MovieID: showtime.GetMovie().GetId(), Movie: showtime.GetMovie().GetTitle(),
				StartsAt: clockTime(showtime.GetStartsAt()), EndsAt: clockTime(showtime.GetEndsAt()),
				Capacity: int(showtime.GetCapacity()),
			}})
		}
		recorder.Schedule(at, totals)
	}
}

// clockTime is zero for a clock that is not set.
func clockTime(value *timestamppb.Timestamp) time.Time {
	if value == nil {
		return time.Time{}
	}
	return value.AsTime()
}

// seatRecorder passes the seat maps the booking browsers receive on to the
// history. The showtime's clocks come from the schedule.
func seatRecorder(recorder *history.Recorder) func(domain.Showtime, []domain.LiveSeat, time.Time) {
	if recorder == nil {
		return nil
	}
	return func(showtime domain.Showtime, live []domain.LiveSeat, at time.Time) {
		seats := make(map[string]history.SeatState, len(live))
		for _, seat := range live {
			seats[seat.Label] = history.SeatState{Status: seat.StatusCode, Available: seat.Available}
		}
		recorder.Seats(at, history.Showtime{
			ID: showtime.ID, TheaterID: showtime.TheaterID, Theater: showtime.TheaterName,
			AuditoriumID: showtime.AuditoriumID, Auditorium: showtime.AuditoriumName,
			MovieID: showtime.MovieID, Movie: showtime.Movie,
		}, seats)
	}
}
