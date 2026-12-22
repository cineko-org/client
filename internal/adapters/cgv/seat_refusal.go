package cgv

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	seatmappb "github.com/cineko-org/contracts/v3/gen/go/cineko/seatmap"
)

// refusalAlertTimeout is how long CGV's page gets to raise the alert that
// follows a refused hold.
const refusalAlertTimeout = time.Second

// errNotSelectable marks seats CGV did not give, as opposed to a page or a
// login that failed. Other seats can be tried on the same page.
var errNotSelectable = errors.New("no longer selectable")

// ErrSeatAlert reports that CGV raised an alert instead of taking the seats.
var ErrSeatAlert = errors.New("CGV answered")

func seatAlertError(seats, alert string) error {
	return fmt.Errorf("seats %s are %w: %w %q", seats, errNotSelectable, ErrSeatAlert, alert)
}

// NamesLimit reports whether CGV's answer speaks of a limit of the account or
// the order. Other seats would only meet it again.
func NamesLimit(answer string) bool {
	return containsAny(answer, "초과", "제한", "한도", "최대", "매수")
}

func containsAny(text string, words ...string) bool {
	return slices.ContainsFunc(words, func(word string) bool { return strings.Contains(text, word) })
}

// NamesTakenSeat reports whether CGV's answer says that someone else has the
// seat. No such answer was recorded so far, so only wordings that leave no
// doubt are accepted, and none that also speaks of a limit. Everything else
// counts as a refusal of the account.
func NamesTakenSeat(answer string) bool {
	return strings.Contains(answer, "좌석") && !NamesLimit(answer) &&
		containsAny(answer, "이미 선택된", "이미 예매된", "이미 판매된", "이미 선점된", "다른 고객", "다른 사용자", "선점된")
}

// seatRefusal is an errNotSelectable failure together with what the page
// learned from it. The booking worker reads it as application.SeatRefusal.
type seatRefusal struct {
	cause   error
	lost    bool
	fresh   *seatmappb.LiveSeatObservation
	cleared bool
}

func (refusal *seatRefusal) Error() string { return refusal.cause.Error() }

func (refusal *seatRefusal) Unwrap() error { return refusal.cause }

// SeatsLost reports whether CGV refused to hold seats its page had offered,
// typically because someone else was faster. It is false when the page's own
// rules did not let the seats be chosen together, or when an alert about
// something else, such as a ticket limit, came before the hold request.
func (refusal *seatRefusal) SeatsLost() bool { return refusal.lost }

// FreshSeats returns the seats CGV sent after the refusal, or nil when none came.
func (refusal *seatRefusal) FreshSeats() *seatmappb.LiveSeatObservation { return refusal.fresh }

// PageCleared reports whether the page is ready for another look: no alert is
// open and no seat is chosen.
func (refusal *seatRefusal) PageCleared() bool { return refusal.cleared }

// refuseSeats leaves the page ready for other seats and adds what it learned
// to the refusal. CGV's page asks for the seats again when a hold was refused,
// which costs no request of our own. An answer that turns the browser away
// replaces the refusal, because other seats would only meet it again.
func (adapter *Adapter) refuseSeats(ctx context.Context, stage string, cause error) error {
	refusal := &seatRefusal{cause: cause, lost: errors.Is(cause, ErrSeatHoldRefused) || NamesTakenSeat(cause.Error())}
	if refusal.lost && stage != stageSelectSeats {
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
	refusal.cleared = adapter.clearSeatChoice()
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
