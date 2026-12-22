package application

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"
	seatmappb "github.com/cineko-org/contracts/v3/gen/go/cineko/seatmap"
)

type seatRefusalFake struct {
	lost  bool
	fresh *seatmappb.LiveSeatObservation
}

func (*seatRefusalFake) Error() string                                      { return "CGV refused" }
func (refusal *seatRefusalFake) SeatsLost() bool                            { return refusal.lost }
func (refusal *seatRefusalFake) FreshSeats() *seatmappb.LiveSeatObservation { return refusal.fresh }

// seatGroupGateway answers the tries in order with answers and accepts every
// try after them. It records each group it was asked for.
type seatGroupGateway struct {
	*workerGateway
	answers   []error
	afterCall func()
	asked     []string
}

func (gateway *seatGroupGateway) PreparePayment(
	ctx context.Context, showtime *catalogpb.Showtime, seats []string,
) (*clientpb.Reservation, error) {
	gateway.asked = append(gateway.asked, strings.Join(seats, "+"))
	if gateway.afterCall != nil {
		defer gateway.afterCall()
	}
	if try := len(gateway.asked); try <= len(gateway.answers) {
		return nil, gateway.answers[try-1]
	}
	return gateway.workerGateway.PreparePayment(ctx, showtime, seats)
}

type refreshingSeatGroupGateway struct {
	*seatGroupGateway
	fresh     *seatmappb.LiveSeatObservation
	err       error
	refreshes int
	paced     bool
}

func (gateway *refreshingSeatGroupGateway) RefreshSeatSelection(
	ctx context.Context, _ *observationpb.SeatAvailabilityTask,
) (*seatmappb.LiveSeatObservation, error) {
	gateway.refreshes++
	gateway.paced = !ClaimRefresh(ctx)
	return gateway.fresh, gateway.err
}

// seatGroupHall is a hall with the rows J and K of eight seats each, of which
// those in free, such as "J1 J2", are for sale.
func seatGroupHall(free string) *seatmappb.LiveSeatObservation {
	auditoriumID, snapshotID, layoutHash, showtimeID := "auditorium-1", "snapshot", testLayoutHashForApplication, "showtime"
	seats := make([]*seatmappb.Seat, 0, 16)
	var available []*seatmappb.AvailableSeat
	for _, row := range []string{"J", "K"} {
		for number := int32(1); number <= 8; number++ {
			label := fmt.Sprintf("%s%d", row, number)
			id := "seat-" + label
			seats = append(seats, seatmappb.Seat_builder{
				Id: &id, AuditoriumId: &auditoriumID, Label: &label, Row: &row, Number: &number, Type: stringPointerForTest("standard"),
			}.Build())
			if strings.Contains(free+" ", label+" ") {
				available = append(available, seatmappb.AvailableSeat_builder{SeatId: &id}.Build())
			}
		}
	}
	capacity := int32(16)
	observedAt := gatewaySeatSnapshot().GetObservedAt()
	return seatmappb.LiveSeatObservation_builder{
		Layout: seatmappb.Snapshot_builder{
			Id: &snapshotID, AuditoriumId: &auditoriumID, LayoutHash: &layoutHash, Capacity: &capacity,
			Layout: seatmappb.Layout_builder{Seats: seats}.Build(), ObservedAt: observedAt,
		}.Build(),
		Availability: seatmappb.AvailabilitySnapshot_builder{
			ShowtimeId: &showtimeID, AuditoriumId: &auditoriumID, LayoutHash: &layoutHash,
			AvailableSeats: available, ObservedAt: observedAt,
		}.Build(),
	}.Build()
}

func claimPairs(ctx context.Context, gateway BookingGateway, free string, chosen ...string) (*clientpb.Reservation, *seatmappb.LiveSeatObservation, error) {
	job := monitorFixtureForTest("영화", []string{"2026-08-20"})
	job.SetSeatCount(2)
	preset := presetFixtureForTest("preset", "user", "theater", "auditorium", chosen)
	worker := &BookingWorker{booking: gateway}
	return worker.claimSeats(ctx, job, preset, &observationpb.SeatAvailabilityTask{}, seatGroupHall(free))
}

const (
	rowJ = "J1 J2 J3 J4 J5 J6 J7 J8"
	rowK = "K1 K2 K3 K4 K5 K6 K7 K8"
)

func TestClaimTriesOtherSeatsAfterARefusal(t *testing.T) {
	t.Parallel()
	lost := func(free string) error { return &seatRefusalFake{lost: true, fresh: seatGroupHall(free)} }
	unread, forbidden := error(&seatRefusalFake{lost: true}), error(&seatRefusalFake{})
	chosen := strings.Fields(rowJ + " " + rowK)
	for name, test := range map[string]struct {
		free      string
		chosen    []string
		answers   []error
		asked     string
		contested bool
		refused   bool
	}{
		"the best group is held": {free: rowJ, chosen: chosen, asked: "J1+J2"},
		"the group beside the lost one comes later": {
			free: rowJ, chosen: chosen, answers: []error{lost("J3 J4 J5 J6 J7 J8")}, asked: "J1+J2 J5+J6",
		},
		"every refusal is answered with newer seats": {
			free: rowJ + " " + rowK, chosen: chosen, asked: "J1+J2 J5+J6 K1+K2",
			answers: []error{lost("J3 J4 J5 J6 J7 J8 " + rowK), lost("J3 J4 J7 J8 " + rowK)},
		},
		"the only group left beside the lost one is taken": {
			free: "J1 J2 J3 J4", chosen: chosen, answers: []error{lost("J3 J4")}, asked: "J1+J2 J3+J4",
		},
		"lost seats are tried again once newer data shows them free": {
			free: "J1 J2", chosen: chosen, answers: []error{lost("J1 J2")}, asked: "J1+J2 J1+J2",
		},
		"without newer data the lost seats are left out": {
			free: "J1 J2 J3", chosen: chosen, answers: []error{unread}, asked: "J1+J2", contested: true, refused: true,
		},
		"without newer data the other seats are still tried": {
			free: "J1 J2 J3 J4 J5", chosen: chosen, answers: []error{unread}, asked: "J1+J2 J4+J5",
		},
		// K2+K3 splits CGV's pairs, so it is a poor way out of the crowd at J.
		"a group CGV likely refuses comes after one beside the lost group": {
			free: "J1 J2 J3 J4 K1 K2 K3 K4", chosen: []string{"J1", "J2", "J3", "J4", "K2", "K3"},
			answers: []error{unread, forbidden}, asked: "J1+J2 J3+J4 K2+K3",
		},
		"four tries are the limit": {
			free: rowJ, chosen: chosen, answers: []error{lost(rowJ), lost(rowJ), lost(rowJ), lost(rowJ)},
			asked: "J1+J2 J5+J6 J3+J4 J7+J8", contested: true, refused: true,
		},
		"nobody else was faster when only the rules refuse": {
			free: "J1 J2", chosen: chosen, answers: []error{forbidden}, asked: "J1+J2", refused: true,
		},
		"a combination the rules refuse leaves its seats to others": {
			free: "J1 J2 J3", chosen: chosen, answers: []error{forbidden}, asked: "J1+J2 J2+J3",
		},
		"every seat was taken meanwhile": {
			free: rowJ, chosen: chosen, answers: []error{lost("")}, asked: "J1+J2", contested: true, refused: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gateway := &seatGroupGateway{workerGateway: &workerGateway{}, answers: test.answers}
			draft, _, err := claimPairs(t.Context(), gateway, test.free, test.chosen...)
			if asked := strings.Join(gateway.asked, " "); asked != test.asked {
				t.Errorf("groups asked for = %s, want %s", asked, test.asked)
			}
			if test.refused != errors.Is(err, ErrSeatUnavailable) || test.contested != errors.Is(err, ErrSeatsContested) {
				t.Errorf("error = %v, want unavailable %t and contested %t", err, test.refused, test.contested)
			}
			if !test.refused && (err != nil || !strings.HasSuffix(test.asked, strings.Join(draft.GetSeatLabels(), "+"))) {
				t.Errorf("held %v, %v; want the last group asked for", draft.GetSeatLabels(), err)
			}
		})
	}
}

func TestClaimRefreshesOnceWhenThePageReadNoNewerSeats(t *testing.T) {
	t.Parallel()
	unread := error(&seatRefusalFake{lost: true})
	chosen := strings.Fields(rowJ)
	t.Run("the refreshed seats decide", func(t *testing.T) {
		gateway := &refreshingSeatGroupGateway{
			seatGroupGateway: &seatGroupGateway{workerGateway: &workerGateway{}, answers: []error{unread}},
			fresh:            seatGroupHall("J7 J8"),
		}
		draft, newest, err := claimPairs(t.Context(), gateway, rowJ, chosen...)
		if err != nil || strings.Join(draft.GetSeatLabels(), "+") != "J7+J8" || gateway.refreshes != 1 || gateway.paced {
			t.Fatalf("held %v, %v after %d refreshes; want J7+J8 after 1 of the claim itself", draft.GetSeatLabels(), err, gateway.refreshes)
		}
		if len(newest.GetAvailability().GetAvailableSeats()) != 2 {
			t.Fatal("the reported seats are not the refreshed ones")
		}
	})
	t.Run("one refresh per claim and none after a rule", func(t *testing.T) {
		gateway := &refreshingSeatGroupGateway{
			seatGroupGateway: &seatGroupGateway{workerGateway: &workerGateway{}, answers: []error{&seatRefusalFake{}, unread, unread, unread}},
			fresh:            seatGroupHall(rowJ),
		}
		if _, _, err := claimPairs(t.Context(), gateway, rowJ, chosen...); !errors.Is(err, ErrSeatsContested) || gateway.refreshes != 1 {
			t.Fatalf("error = %v after %d refreshes, want contested seats after 1", err, gateway.refreshes)
		}
	})
	t.Run("a failed refresh leaves the seats known before", func(t *testing.T) {
		gateway := &refreshingSeatGroupGateway{
			seatGroupGateway: &seatGroupGateway{workerGateway: &workerGateway{}, answers: []error{unread}}, err: errInjected,
		}
		draft, _, err := claimPairs(t.Context(), gateway, rowJ, chosen...)
		if err != nil || strings.Join(draft.GetSeatLabels(), "+") != "J5+J6" || gateway.refreshes != 1 {
			t.Fatalf("held %v, %v after %d refreshes; want J5+J6 after 1", draft.GetSeatLabels(), err, gateway.refreshes)
		}
	})
}

func TestClaimStopsOnAnythingButARefusal(t *testing.T) {
	t.Parallel()
	chosen := strings.Fields(rowJ)
	t.Run("another failure", func(t *testing.T) {
		gateway := &seatGroupGateway{workerGateway: &workerGateway{}, answers: []error{errInjected}}
		if _, _, err := claimPairs(t.Context(), gateway, rowJ, chosen...); !errors.Is(err, errInjected) || len(gateway.asked) != 1 {
			t.Fatalf("error = %v after %d groups, want the failure after 1", err, len(gateway.asked))
		}
	})
	t.Run("a cancelled run", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		gateway := &seatGroupGateway{workerGateway: &workerGateway{}, answers: []error{&seatRefusalFake{lost: true}}, afterCall: cancel}
		if _, _, err := claimPairs(ctx, gateway, rowJ, chosen...); !errors.Is(err, context.Canceled) || len(gateway.asked) != 1 {
			t.Fatalf("error = %v after %d groups, want cancellation after 1", err, len(gateway.asked))
		}
	})
	t.Run("newer seats that cannot be read", func(t *testing.T) {
		gateway := &seatGroupGateway{workerGateway: &workerGateway{}, answers: []error{
			&seatRefusalFake{lost: true, fresh: &seatmappb.LiveSeatObservation{}},
		}}
		_, _, err := claimPairs(t.Context(), gateway, rowJ, chosen...)
		if err == nil || !strings.Contains(err.Error(), "validate live seat observation") {
			t.Fatalf("error = %v, want the invalid seats reported", err)
		}
	})
}
