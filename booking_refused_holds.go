package main

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// Losing a seat to someone else is ordinary. Many refused holds in a row are
// not: CGV then most likely refuses the account, for example because it reached
// a ticket limit, and more presses would only add to them.
const (
	refusedHoldLimit  = 6
	refusedHoldWindow = 10 * time.Minute
)

var errHoldsRefused = errors.New("CGV keeps refusing to hold seats")

// refusedHolds counts the holds CGV refused lately. The host's attemptMu
// guards it.
type refusedHolds struct{ at []time.Time }

// add notes one refusal. It returns errHoldsRefused, which stops the claims,
// once there were too many within the window.
func (holds *refusedHolds) add(now time.Time, cause error) error {
	holds.at = slices.DeleteFunc(append(holds.at, now), func(at time.Time) bool {
		return now.Sub(at) >= refusedHoldWindow
	})
	if len(holds.at) < refusedHoldLimit {
		return cause
	}
	count := len(holds.at)
	holds.at = nil
	return fmt.Errorf("%w: %d times within %s, last: %s", errHoldsRefused, count, refusedHoldWindow, cause.Error())
}
