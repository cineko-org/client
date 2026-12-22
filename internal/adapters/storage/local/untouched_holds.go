package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"
)

// untouchedHoldsDirectory holds one note per monitor whose seats are held
// and whose payment window nobody has used yet. A missing note proves
// nothing, so losing one only means that a person has to confirm the outcome.
const untouchedHoldsDirectory = "untouched-holds"

type untouchedHold struct {
	ReservationID string    `json:"reservationId"`
	HeldAt        time.Time `json:"heldAt"`
}

func (view *UserStore) untouchedHoldPath(monitorID string) string {
	return recordPath(view.store.root, untouchedHoldsDirectory, view.ownerOrNone()+"\x00"+monitorID)
}

// PutUntouchedHold notes that nobody has used the payment window of the seats
// held at heldAt.
func (view *UserStore) PutUntouchedHold(_ context.Context, monitorID, reservationID string, heldAt time.Time) error {
	contents, err := json.Marshal(untouchedHold{ReservationID: reservationID, HeldAt: heldAt})
	if err != nil {
		return err
	}
	return writeFileAtomic(view.untouchedHoldPath(monitorID), contents)
}

// UntouchedHoldSince returns when the seats of reservationID were held, or the
// zero time when there is no note about that reservation.
func (view *UserStore) UntouchedHoldSince(_ context.Context, monitorID, reservationID string) (time.Time, error) {
	contents, err := os.ReadFile(view.untouchedHoldPath(monitorID))
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	var hold untouchedHold
	if err := json.Unmarshal(contents, &hold); err != nil {
		return time.Time{}, fmt.Errorf("decode the note about held seats: %w", err)
	}
	if reservationID == "" || hold.ReservationID != reservationID {
		return time.Time{}, nil
	}
	return hold.HeldAt, nil
}

// DeleteUntouchedHold removes the note about monitorID's seats, if any.
func (view *UserStore) DeleteUntouchedHold(_ context.Context, monitorID string) error {
	err := os.Remove(view.untouchedHoldPath(monitorID))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
