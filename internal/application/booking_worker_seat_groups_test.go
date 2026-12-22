package application

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cineko-org/client/internal/domain"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
)

// seatGroupGateway refuses the seat groups named in refused the way the CGV
// adapter reports seats the provider will not give, and records every group
// it was asked for.
type seatGroupGateway struct {
	*workerGateway
	refused   []string
	failure   map[string]error
	afterCall func()
	asked     []string
}

func (gateway *seatGroupGateway) PreparePayment(
	ctx context.Context, showtime *catalogpb.Showtime, seats []string,
) (*clientpb.Reservation, error) {
	group := strings.Join(seats, "+")
	gateway.asked = append(gateway.asked, group)
	if gateway.afterCall != nil {
		defer gateway.afterCall()
	}
	if err := gateway.failure[group]; err != nil {
		return nil, err
	}
	for _, refused := range gateway.refused {
		if refused == group {
			return nil, errors.New("seats " + group + " are no longer selectable: CGV does not offer them")
		}
	}
	return gateway.workerGateway.PreparePayment(ctx, showtime, seats)
}

func rankedSeatGroups(groups ...string) []domain.SeatGroup {
	ranked := make([]domain.SeatGroup, 0, len(groups))
	for _, group := range groups {
		labels := strings.Split(group, "+")
		seats := make([]domain.Seat, 0, len(labels))
		for _, label := range labels {
			seats = append(seats, domain.Seat{Label: label})
		}
		ranked = append(ranked, domain.SeatGroup{Seats: seats})
	}
	return ranked
}

func TestRefusedSeatGroupFallsBackToTheNextRankedGroup(t *testing.T) {
	t.Parallel()
	ranked := rankedSeatGroups("J10+J11", "J12+J13", "K10+K11", "K12+K13", "L10+L11")
	for name, test := range map[string]struct {
		refused []string
		taken   string
		asked   string
	}{
		"best group is free":                {nil, "J10+J11", "J10+J11"},
		"best group is refused":             {[]string{"J10+J11"}, "J12+J13", "J10+J11,J12+J13"},
		"only the fourth group is left":     {[]string{"J10+J11", "J12+J13", "K10+K11"}, "K12+K13", "J10+J11,J12+J13,K10+K11,K12+K13"},
		"the first four groups are refused": {[]string{"J10+J11", "J12+J13", "K10+K11", "K12+K13"}, "", "J10+J11,J12+J13,K10+K11,K12+K13"},
	} {
		t.Run(name, func(t *testing.T) {
			gateway := &seatGroupGateway{workerGateway: &workerGateway{}, refused: test.refused}
			worker := &BookingWorker{booking: gateway}
			draft, err := worker.prepareRankedSeats(t.Context(), nil, ranked)
			if test.taken == "" {
				if !errors.Is(err, ErrSeatUnavailable) || !strings.Contains(err.Error(), "a free group was refused") {
					t.Fatalf("error = %v, want seat unavailable naming the refusal", err)
				}
			} else if err != nil || strings.Join(draft.GetSeatLabels(), "+") != test.taken {
				t.Fatalf("prepared seats = %v, %v; want %s", draft.GetSeatLabels(), err, test.taken)
			}
			if asked := strings.Join(gateway.asked, ","); asked != test.asked {
				t.Fatalf("groups asked for = %s, want %s", asked, test.asked)
			}
		})
	}

	t.Run("every group of a short ranking is refused", func(t *testing.T) {
		gateway := &seatGroupGateway{workerGateway: &workerGateway{}, refused: []string{"J10+J11", "J12+J13"}}
		worker := &BookingWorker{booking: gateway}
		if _, err := worker.prepareRankedSeats(t.Context(), nil, ranked[:2]); !errors.Is(err, ErrSeatUnavailable) {
			t.Fatalf("error = %v, want seat unavailable", err)
		}
	})

	t.Run("any other failure stops the attempt", func(t *testing.T) {
		gateway := &seatGroupGateway{workerGateway: &workerGateway{}, failure: map[string]error{"J10+J11": errInjected}}
		worker := &BookingWorker{booking: gateway}
		if _, err := worker.prepareRankedSeats(t.Context(), nil, ranked); !errors.Is(err, errInjected) || len(gateway.asked) != 1 {
			t.Fatalf("error = %v after %d groups, want the failure after 1", err, len(gateway.asked))
		}
	})

	t.Run("a cancelled run does not try the next group", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		gateway := &seatGroupGateway{workerGateway: &workerGateway{}, refused: []string{"J10+J11"}, afterCall: cancel}
		worker := &BookingWorker{booking: gateway}
		if _, err := worker.prepareRankedSeats(ctx, nil, ranked); !errors.Is(err, context.Canceled) || len(gateway.asked) != 1 {
			t.Fatalf("error = %v after %d groups, want cancellation after 1", err, len(gateway.asked))
		}
	})
}
