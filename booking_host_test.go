package main

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/adapters/browserfactory"
	"github.com/cineko-org/client/internal/adapters/cgv"
	seatmappb "github.com/cineko-org/contracts/v3/gen/go/cineko/seatmap"
)

func TestABrowserThatKeepsBeingLoggedOutIsReplaced(t *testing.T) {
	loggedOut := fmt.Errorf("open: %w", cgv.ErrAuthenticationRequired)
	parent := &browserfactory.WarmAutomation{}
	host := newBookingAutomationHost(nil, nil)
	host.parent = parent
	paused := &bookingQueryPausedError{cause: loggedOut}
	for _, look := range []error{loggedOut, cgv.ErrUIContractChanged, nil, loggedOut, paused} {
		host.noteLogin(look)
	}
	if host.parent != parent {
		t.Fatal("one look without a login replaced the browser")
	}
	winner := &bookingTabAutomation{host: host, parent: parent, retained: true}
	host.winner = winner
	host.noteLogin(loggedOut)
	if host.parent != parent {
		t.Fatal("the browser of an open payment was replaced")
	}
	host.winner = nil
	host.noteLogin(loggedOut)
	host.noteLogin(loggedOut)
	if host.parent != nil {
		t.Fatal("a browser without a login was kept")
	}
}

func TestBookingHostResetPreservesPaymentWinner(t *testing.T) {
	// No browser is opened: this tests host ownership independently of CGV.
	parent := &browserfactory.WarmAutomation{}
	host := newBookingAutomationHost(nil, nil)
	winner := &bookingTabAutomation{host: host, parent: parent, retained: true}
	host.parent, host.winner = parent, winner
	host.tabs[winner] = struct{}{}
	host.Reset()
	if host.parent != parent || host.winner != winner || winner.closed {
		t.Fatal("monitoring reset destroyed the payment owner")
	}
	if host.CanAccept() {
		t.Fatal("a payment winner must block new booking attempts")
	}
	host.Close()
	if !winner.closed || host.parent != nil || host.winner != nil {
		t.Fatal("explicit app shutdown did not release the payment owner")
	}
}

func TestBookingHostResetWaitsForSeatAttemptBeforeDecidingOwnership(t *testing.T) {
	host := newBookingAutomationHost(nil, nil)
	parent := &browserfactory.WarmAutomation{}
	host.parent = parent
	host.attemptMu.Lock()
	finished := make(chan struct{})
	go func() { host.Reset(); close(finished) }()
	select {
	case <-finished:
		host.attemptMu.Unlock()
		t.Fatal("reset ran while seat selection still owned the host")
	case <-time.After(20 * time.Millisecond):
	}
	winner := &bookingTabAutomation{host: host, parent: parent}
	host.mu.Lock()
	host.winner = winner
	host.tabs[winner] = struct{}{}
	host.mu.Unlock()
	host.attemptMu.Unlock()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("reset did not finish after seat attempt")
	}
	if host.winner != winner || winner.closed {
		t.Fatal("reset discarded the successful seat attempt before payment retention")
	}
	host.Close()
}

type clearedRefusal struct {
	error
	cleared bool
}

func (refusal clearedRefusal) PageCleared() bool { return refusal.cleared }

// freshRefusal is a refused hold of J17 and J18 after which CGV sent the seats.
type freshRefusal struct {
	error
	fresh *seatmappb.LiveSeatObservation
}

func (refusal freshRefusal) SeatsLost() bool                            { return true }
func (refusal freshRefusal) FreshSeats() *seatmappb.LiveSeatObservation { return refusal.fresh }
func (refusal freshRefusal) Unwrap() error                              { return refusal.error }

func TestARaceTheFreshSeatsShowAsLostIsNotHeldAgainstTheAccount(t *testing.T) {
	for name, test := range map[string]struct {
		err    error
		counts int
	}{
		"a seat is gone":        {freshRefusal{refusal("잠시 후 다시"), observationWithFree("J17")}, 0},
		"both seats still free": {freshRefusal{refusal("잠시 후 다시"), observationWithFree("J17", "J18")}, 1},
		"a limit":               {freshRefusal{refusal("최대 예매 매수를 초과"), observationWithFree()}, 1},
		"no seats came":         {freshRefusal{refusal("잠시 후 다시"), nil}, 1},
	} {
		automation := &bookingTabAutomation{host: newBookingAutomationHost(nil, nil)}
		automation.beginLook()
		_ = automation.claimFailed(refusedHold{at: time.Now(), labels: []string{"J17", "J18"}}, test.err)
		if got := len(automation.host.refusedHolds.list); got != test.counts {
			t.Errorf("%s: %d refusals of the account, want %d", name, got, test.counts)
		}
	}
}
func (refusal clearedRefusal) Unwrap() error { return refusal.error }

func TestACleanlyRefusedClaimKeepsItsPage(t *testing.T) {
	alert := fmt.Errorf("no longer selectable: %w %q", cgv.ErrSeatAlert, "1인 최대 8매까지 예매할 수 있습니다.")
	for name, test := range map[string]struct {
		err    error
		kept   bool
		counts int
	}{
		"cleared page":     {clearedRefusal{alert, true}, true, 1},
		"page still dirty": {clearedRefusal{alert, false}, false, 1},
		"wheelchair place": {clearedRefusal{fmt.Errorf("%w %q", cgv.ErrSeatAlert, "해당 좌석은 휠체어 전용 좌석으로 일반 고객은 이용하실 수 없습니다."), true}, true, 0},
		"seats not on it":  {clearedRefusal{errors.New("CGV does not offer J17"), true}, true, 0},
		"taken seat":       {clearedRefusal{refusal("이미 선택된 좌석입니다."), true}, true, 0},
		"broken page":      {cgv.ErrUIContractChanged, false, 0},
	} {
		automation := &bookingTabAutomation{host: newBookingAutomationHost(nil, nil)}
		automation.beginLook()
		if err := automation.claimFailed(refusedHold{at: time.Now()}, test.err); !errors.Is(err, test.err) {
			t.Errorf("%s: error = %v", name, err)
		}
		if automation.answered != test.kept || len(automation.host.refusedHolds.list) != test.counts {
			t.Errorf("%s: page kept %t with %d refusals of the account, want %t with %d",
				name, automation.answered, len(automation.host.refusedHolds.list), test.kept, test.counts)
		}
	}
}

func TestNoClaimGoesOnAfterCGVRefusedTheBrowser(t *testing.T) {
	host := newBookingAutomationHost(nil, nil)
	automation := &bookingTabAutomation{host: host, answered: true}
	host.queryPacer.settle(t.Context(), "other", time.Now(), cgv.ErrProviderAccessBlocked)
	if _, err := automation.PreparePayment(t.Context(), testSeatPageShowtime(24), []string{"J17"}); !errors.Is(err, cgv.ErrProviderAccessBlocked) || !automation.answered {
		t.Fatalf("PreparePayment() = %v, page kept %t", err, automation.answered)
	}
	if host.Hold() != bookingHoldRefused {
		t.Fatalf("hold = %q", host.Hold())
	}
}

// Closing the tab can wait for a question in a payment pop-up. The browser of
// a payment is released as a whole, within the limits of the pool.
func TestAPaymentTabIsClosedWithItsBrowserOnly(t *testing.T) {
	for _, retained := range []bool{true, false} {
		host := newBookingAutomationHost(nil, nil)
		parent := &browserfactory.WarmAutomation{}
		tabClosed := false
		adapter := &cgv.Adapter{}
		adapter.AddCloseHook(func() { tabClosed = true })
		tab := &bookingTabAutomation{Adapter: adapter, host: host, parent: parent, retained: retained}
		host.parent, host.winner = parent, tab
		host.tabs[tab] = struct{}{}
		tab.Close()
		if tabClosed == retained || host.winner != nil || (host.parent == nil) != retained {
			t.Errorf("retained %t: tab closed = %t, winner = %v, browser released = %t", retained, tabClosed, host.winner, host.parent == nil)
		}
	}
}
