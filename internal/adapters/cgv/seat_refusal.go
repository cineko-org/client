package cgv

import (
	"context"
	"errors"
	"fmt"
	"time"

	seatmappb "github.com/cineko-org/contracts/v3/gen/go/cineko/seatmap"
)

// refusalAlertTimeout is how long CGV's page gets to raise the alert that
// follows a refused hold.
const refusalAlertTimeout = time.Second

// errNotSelectable marks seats CGV did not give, as opposed to a page or a
// login that failed. Other seats can be tried on the same page.
var errNotSelectable = errors.New("no longer selectable")

// seatRefusal is an errNotSelectable failure together with what the page
// learned from it. The booking worker reads it as application.SeatRefusal.
type seatRefusal struct {
	cause error
	lost  bool
	fresh *seatmappb.LiveSeatObservation
}

func (refusal *seatRefusal) Error() string { return refusal.cause.Error() }

func (refusal *seatRefusal) Unwrap() error { return refusal.cause }

// SeatsLost reports whether CGV refused to hold seats its page had offered,
// typically because someone else was faster. It is false when the page's own
// rules did not let the seats be chosen together.
func (refusal *seatRefusal) SeatsLost() bool { return refusal.lost }

// FreshSeats returns the seats CGV sent after the refusal, or nil when none came.
func (refusal *seatRefusal) FreshSeats() *seatmappb.LiveSeatObservation { return refusal.fresh }

// refuseSeats leaves the page ready for other seats and adds what it learned
// to the refusal. CGV's page asks for the seats again when a hold was refused,
// which costs no request of our own. An answer that turns the browser away
// replaces the refusal, because other seats would only meet it again.
func (adapter *Adapter) refuseSeats(ctx context.Context, stage string, cause error) error {
	refusal := &seatRefusal{cause: cause, lost: stage != stageSelectSeats}
	if refusal.lost {
		showtime := adapter.seatPage.showtime
		snapshot, err := adapter.awaitSeatSnapshot(ctx, showtime, firstSeatResponseTimeout)
		switch {
		case err == nil:
			refusal.fresh = liveSeatObservationProto(
				seatSnapshotProto(snapshot, showtime.AuditoriumID), showtime.ID, snapshot.Live)
		case providerRefusal(err) || ctx.Err() != nil:
			return fmt.Errorf("read the seats after a refused hold: %w", err)
		}
	}
	adapter.clearSeatChoice()
	return refusal
}

// closeRefusalAlert closes the alert CGV raises about a refused hold. The page
// clears the chosen seats and the party size and raises the alert in one step,
// a moment after the answer. Going on before that would press seats on a page
// that is about to be cleared. Without a message CGV raises no alert.
func (adapter *Adapter) closeRefusalAlert(response seatHoldResponse) {
	if response.known && response.message == "" {
		return
	}
	deadline := time.Now().Add(refusalAlertTimeout)
	for adapter.seatAlertText() == "" {
		if !time.Now().Before(deadline) || adapter.wait(seatPagePollInterval) != nil {
			return
		}
	}
	adapter.dismissSeatDialog()
}
