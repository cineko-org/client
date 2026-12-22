package application

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cineko-org/client/internal/domain"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"
	seatmappb "github.com/cineko-org/contracts/v3/gen/go/cineko/seatmap"
)

// maxSeatGroupAttempts bounds how many seat groups one look tries. The
// provider can refuse a group that looked free, either because someone else
// took a seat or because its own rules forbid that combination, while another
// group is still there to take.
const maxSeatGroupAttempts = 4

// SeatRefusal is how a BookingGateway reports seats the provider did not give
// while its seat page still works. Any other PreparePayment failure ends the
// look.
type SeatRefusal interface {
	error
	// SeatsLost reports whether the hold itself was refused, so that the seats
	// have to be taken for sold. Otherwise the provider only does not give the
	// account this combination of seats that are still free.
	SeatsLost() bool
	// FreshSeats returns the seats the page read after the refusal, or nil.
	FreshSeats() *seatmappb.LiveSeatObservation
}

// claimSeats has the best free group held. After a refusal it ranks the newest
// seats again and tries another group, up to maxSeatGroupAttempts. It returns
// the newest seats it saw.
func (worker *BookingWorker) claimSeats(
	ctx context.Context,
	job *clientpb.Monitor,
	preset *clientpb.Preset,
	task *observationpb.SeatAvailabilityTask,
	observation *seatmappb.LiveSeatObservation,
) (*clientpb.Reservation, *seatmappb.LiveSeatObservation, error) {
	ranked, err := worker.rankSeatGroups(job, preset, observation)
	if err != nil {
		return nil, observation, err
	}
	var refused refusedSeats
	for {
		group, found := refused.next(ranked)
		if !found {
			return nil, observation, refused.failure()
		}
		draft, err := worker.booking.PreparePayment(ctx, task.GetShowtime(), seatLabels(group.Seats))
		if err == nil {
			return draft, observation, nil
		}
		var refusal SeatRefusal
		if !errors.As(err, &refusal) {
			return nil, observation, err
		}
		refused.add(group, refusal, err)
		fresh := worker.seatsAfterRefusal(ctx, task, refusal, &refused)
		if err := ctx.Err(); err != nil {
			return nil, observation, err
		}
		if fresh == nil {
			continue
		}
		observation = fresh
		refused.forgetLost()
		// No free group is an ordinary outcome here, reported as the refusal.
		if ranked, err = worker.rankSeatGroups(job, preset, fresh); err != nil && !errors.Is(err, ErrSeatUnavailable) {
			return nil, observation, err
		}
	}
}

type claimRefreshKey struct{}

// WithClaimRefresh marks the refresh of a claim.
func WithClaimRefresh(ctx context.Context) context.Context {
	return context.WithValue(ctx, claimRefreshKey{}, true)
}

// ClaimRefresh reports whether a refresh belongs to a claim under way. There is
// at most one per claim, and it must not wait for the turn of a look: the seats
// it is for are taken within seconds.
func ClaimRefresh(ctx context.Context) bool {
	claim, _ := ctx.Value(claimRefreshKey{}).(bool)
	return claim
}

// seatsAfterRefusal returns the seats as they are after a lost hold: those the
// page read by itself, else those of the claim's one refresh. It returns nil
// when the claim goes on with the seats known before: they still hold, the
// refresh failed or is used up, or no other try follows.
func (worker *BookingWorker) seatsAfterRefusal(
	ctx context.Context,
	task *observationpb.SeatAvailabilityTask,
	refusal SeatRefusal,
	refused *refusedSeats,
) *seatmappb.LiveSeatObservation {
	if fresh := refusal.FreshSeats(); fresh != nil {
		return fresh
	}
	refresher, supported := worker.booking.(LiveSeatSelectionRefresher)
	if refused.refreshed || refused.exhausted() || !refusal.SeatsLost() || !supported {
		return nil
	}
	refused.refreshed = true
	fresh, err := refresher.RefreshSeatSelection(WithClaimRefresh(ctx), task)
	if err != nil {
		return nil
	}
	return fresh
}

// refusedSeats is what one look learned from the groups it was refused.
type refusedSeats struct {
	groups []domain.SeatGroup
	// lost holds the seats of refused holds until newer data tells whether
	// they are free, and forbidden the combinations the provider's rules
	// refused although their seats are free.
	lost      map[string]bool
	forbidden map[string]bool
	contested bool
	// refreshed is set once the claim used its refresh.
	refreshed bool
	cause     error
}

func (refused *refusedSeats) add(group domain.SeatGroup, refusal SeatRefusal, cause error) {
	refused.groups = append(refused.groups, group)
	refused.cause = cause
	if !refusal.SeatsLost() {
		if refused.forbidden == nil {
			refused.forbidden = make(map[string]bool)
		}
		refused.forbidden[groupKey(group)] = true
		return
	}
	refused.contested = true
	if refused.lost == nil {
		refused.lost = make(map[string]bool)
	}
	for _, seat := range group.Seats {
		refused.lost[seat.Label] = true
	}
}

func (refused *refusedSeats) forgetLost() { clear(refused.lost) }

func (refused *refusedSeats) exhausted() bool { return len(refused.groups) >= maxSeatGroupAttempts }

// next picks the group to try now. The first is the best ranked one. Whoever
// took a refused group most likely goes on beside it, so later tries prefer a
// group away from it, but not one the provider is expected to refuse.
func (refused *refusedSeats) next(ranked []domain.SeatGroup) (domain.SeatGroup, bool) {
	var best domain.SeatGroup
	if refused.exhausted() {
		return best, false
	}
	found, bestTier := false, 0
	for _, group := range ranked {
		if refused.rulesOut(group) {
			continue
		}
		if tier := refused.tier(group); !found || tier < bestTier {
			best, bestTier, found = group, tier, true
		}
	}
	return best, found
}

// tier is lower for a group more worth trying after the refusals so far.
func (refused *refusedSeats) tier(group domain.SeatGroup) int {
	tier := 0
	switch {
	case slices.ContainsFunc(refused.groups, group.Overlaps):
		tier = 2
	case slices.ContainsFunc(refused.groups, group.Touches):
		tier = 1
	}
	if group.LikelyRefused() {
		tier += 3
	}
	return tier
}

func (refused *refusedSeats) rulesOut(group domain.SeatGroup) bool {
	return refused.forbidden[groupKey(group)] ||
		slices.ContainsFunc(group.Seats, func(seat domain.Seat) bool { return refused.lost[seat.Label] })
}

func (refused *refusedSeats) failure() error {
	if refused.contested {
		return fmt.Errorf("%w: %w: %w", ErrSeatUnavailable, ErrSeatsContested, refused.cause)
	}
	return fmt.Errorf("%w: a free group was refused: %w", ErrSeatUnavailable, refused.cause)
}

func groupKey(group domain.SeatGroup) string { return strings.Join(seatLabels(group.Seats), ",") }
