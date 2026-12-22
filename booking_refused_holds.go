package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cineko-org/client/internal/adapters/cgv"
	seatmappb "github.com/cineko-org/contracts/v3/gen/go/cineko/seatmap"
)

// Losing a seat to someone else is ordinary. Many refused holds in a row are
// not: CGV then most likely refuses the account, for example because it reached
// a ticket limit, and more presses would only add to them.
const (
	refusedHoldLimit  = 6
	refusedHoldWindow = 10 * time.Minute
	// refusedHoldsPerShowtime bounds what one showtime adds: looks at it
	// follow each other within seconds, and its trouble may be its own.
	refusedHoldsPerShowtime = 2
)

var errHoldsRefused = errors.New("CGV keeps refusing to hold seats")

// refusedHold is one look whose seats CGV did not hold.
type refusedHold struct {
	at         time.Time
	showtimeID string
	labels     []string
}

// refusedHolds counts the looks that had a hold refused lately without a sign
// that someone else took the seats.
type refusedHolds struct {
	mu   sync.Mutex
	list []refusedHold
}

// add notes one refusal. It returns errHoldsRefused, which stops the claims,
// once there were too many within the window.
func (holds *refusedHolds) add(hold refusedHold, cause error) error {
	answer := refusalAnswer(cause)
	if cgv.NamesTakenSeat(answer) {
		return cause
	}
	holds.mu.Lock()
	defer holds.mu.Unlock()
	holds.list = slices.DeleteFunc(append(holds.list, hold), func(earlier refusedHold) bool {
		return hold.at.Sub(earlier.at) >= refusedHoldWindow
	})
	ofShowtime := func(other refusedHold) bool { return other.showtimeID == hold.showtimeID }
	if earlier := slices.IndexFunc(holds.list, ofShowtime); countHolds(holds.list, ofShowtime) > refusedHoldsPerShowtime {
		holds.list = slices.Delete(holds.list, earlier, earlier+1)
	}
	if len(holds.list) < refusedHoldLimit {
		return cause
	}
	count := len(holds.list)
	holds.list = nil
	// Only CGV's answer is repeated: the full text says that the seats are no
	// longer selectable, which has the worker go on with the next group.
	return fmt.Errorf("%w: %d times within %s, last: %s", errHoldsRefused, count, refusedHoldWindow, answer)
}

func countHolds(list []refusedHold, matches func(refusedHold) bool) int {
	count := 0
	for _, hold := range list {
		if matches(hold) {
			count++
		}
	}
	return count
}

// compare forgets the refusals of a showtime whose seats are gone on its next
// look: someone else got them, and the account is not at fault. Seats that are
// still free were refused for another reason and keep counting.
func (holds *refusedHolds) compare(showtimeID string, observation *seatmappb.LiveSeatObservation) {
	if observation == nil {
		return
	}
	holds.mu.Lock()
	defer holds.mu.Unlock()
	if !slices.ContainsFunc(holds.list, func(hold refusedHold) bool { return hold.showtimeID == showtimeID }) {
		return
	}
	free := freeSeatLabels(observation)
	holds.list = slices.DeleteFunc(holds.list, func(hold refusedHold) bool {
		return hold.showtimeID == showtimeID && slices.ContainsFunc(hold.labels, func(label string) bool { return !free[label] })
	})
}

// clear forgets every refusal: CGV holds seats for the account.
func (holds *refusedHolds) clear() {
	holds.mu.Lock()
	holds.list = nil
	holds.mu.Unlock()
}

func freeSeatLabels(observation *seatmappb.LiveSeatObservation) map[string]bool {
	available := make(map[string]bool)
	for _, seat := range observation.GetAvailability().GetAvailableSeats() {
		available[seat.GetSeatId()] = true
	}
	free := make(map[string]bool, len(available))
	for _, seat := range observation.GetLayout().GetLayout().GetSeats() {
		if available[seat.GetId()] {
			free[seat.GetLabel()] = true
		}
	}
	return free
}

// refusalAnswer returns what CGV answered, without the seats it was asked for.
func refusalAnswer(refusal error) string {
	text := refusal.Error()
	for _, answer := range []error{cgv.ErrSeatHoldRefused, cgv.ErrSeatAlert} {
		if at := strings.Index(text, answer.Error()); at >= 0 {
			return text[at:]
		}
	}
	return text
}
