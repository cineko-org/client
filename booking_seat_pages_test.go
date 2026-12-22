package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/adapters/browserfactory"
	"github.com/cineko-org/client/internal/adapters/cgv"
	"github.com/cineko-org/client/internal/interfaces/webui"
)

func TestKeptSeatPageIsChosenByDayThenByAge(t *testing.T) {
	now := time.Now()
	parent := &browserfactory.WarmAutomation{}
	page := func(key string, idle, age time.Duration) *keptSeatPage {
		return &keptSeatPage{adapter: &cgv.Adapter{}, parent: parent, key: key, openedAt: now.Add(-age), usedAt: now.Add(-idle)}
	}
	for name, test := range map[string]struct {
		kept     []*keptSeatPage
		key      string
		urgent   bool
		want     string
		outdated int
	}{
		"the same day wins over the longest idle": {
			[]*keptSeatPage{page("21", time.Minute, time.Minute), page("22", time.Second, time.Minute)}, "22", false, "22", 0},
		"room for another page asks for a new tab": {
			[]*keptSeatPage{page("21", time.Minute, time.Minute)}, "22", false, "", 0},
		"an urgent look does not wait for a load": {
			[]*keptSeatPage{page("21", time.Second, time.Minute), page("23", time.Minute, time.Minute)}, "22", true, "23", 0},
		"a full host reuses the longest idle": {
			[]*keptSeatPage{page("21", time.Second, time.Minute), page("23", time.Minute, time.Minute), page("24", 0, time.Minute)}, "22", false, "23", 0},
		"an old page is replaced even for its day": {
			[]*keptSeatPage{page("22", time.Second, seatPageMaxAge)}, "22", true, "", 1},
		"a showtime without identity matches none": {
			[]*keptSeatPage{page("", time.Second, time.Minute)}, "", false, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			host := newBookingAutomationHost(nil, nil)
			host.parent, host.kept = parent, test.kept
			before := len(test.kept)
			got, outdated := host.takeSeatPage(parent, test.key, test.urgent, now)
			taken := 0
			if got != nil {
				taken = 1
			}
			if (got == nil) != (test.want == "") || got != nil && got.key != test.want || len(outdated) != test.outdated {
				t.Fatalf("took %+v with %d outdated, want %q with %d", got, len(outdated), test.want, test.outdated)
			}
			if len(host.kept) != before-taken-test.outdated {
				t.Fatalf("%d pages stay kept of %d", len(host.kept), before)
			}
			for _, page := range host.kept {
				if page == got {
					t.Fatal("a page in use is still offered to other looks")
				}
			}
		})
	}
	host := newBookingAutomationHost(nil, nil)
	host.kept = []*keptSeatPage{page("22", 0, 0)}
	if got, outdated := host.takeSeatPage(&browserfactory.WarmAutomation{}, "22", true, now); got != nil || len(outdated) != 1 {
		t.Fatal("a page of a replaced browser was reused")
	}
}

func TestHostKeepsOnlyAsManyPagesAsItMay(t *testing.T) {
	t.Setenv(keptSeatPagesEnv, "2")
	host := newBookingAutomationHost(nil, nil)
	host.parent = &browserfactory.WarmAutomation{}
	page := &keptSeatPage{parent: host.parent}
	for index, want := range []bool{true, true, false} {
		if got := host.keepSeatPage(page); got != want {
			t.Fatalf("page %d kept = %t, want %t", index+1, got, want)
		}
	}
	host.kept = nil
	host.winner = &bookingTabAutomation{}
	if host.keepSeatPage(page) {
		t.Fatal("a page was kept beside a payment")
	}
	host.winner, host.closed = nil, true
	if host.keepSeatPage(page) {
		t.Fatal("a closed host kept a page")
	}
}

func TestOnlyAPageThatAnsweredIsKept(t *testing.T) {
	released := 0
	release := func() bool { released++; return false }
	for name, tab := range map[string]*bookingTabAutomation{
		"failed":   {answered: false, release: release},
		"payment":  {answered: true, retained: true, release: release},
		"detached": {answered: true},
	} {
		if tab.keep() || released != 0 {
			t.Fatalf("a %s tab was kept", name)
		}
	}
	if (&bookingTabAutomation{answered: true, release: release}).keep() || released != 1 {
		t.Fatal("the tab of a canceled look was kept")
	}
}

func TestUrgentQueryDoesNotWaitForTheInterval(t *testing.T) {
	var pacer bookingQueryPacer
	if err := pacer.wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	ordinary := make(chan time.Time, 1)
	go func() {
		if err := pacer.wait(t.Context()); err != nil {
			t.Error(err)
		}
		ordinary <- time.Now()
	}()
	time.Sleep(20 * time.Millisecond) // the ordinary query is waiting its turn
	started := time.Now()
	if err := pacer.wait(webui.WithUrgentLook(t.Context())); err != nil {
		t.Fatal(err)
	}
	urgent := time.Now()
	if waited := urgent.Sub(started); waited > refreshQueryInterval/4 {
		t.Fatalf("the urgent query waited %s", waited)
	}
	if later := (<-ordinary).Sub(urgent); later < refreshQueryInterval-50*time.Millisecond {
		t.Fatalf("the ordinary query followed after %s, want a full interval", later)
	}
}

func TestRefusedClaimPausesEveryQuery(t *testing.T) {
	var pacer bookingQueryPacer
	pacer.settle(t.Context(), "showtime", time.Now(), cgv.ErrCaptchaRequired)
	// A query that was already on its way answers after the refusal.
	pacer.settle(t.Context(), "showtime", time.Now().Add(-time.Second), nil)
	if err := pacer.wait(webui.WithUrgentLook(t.Context())); err == nil {
		t.Fatal("an urgent look went out while CGV refuses the browser")
	}
}

func checkedPageHost(t *testing.T, key string) (*bookingAutomationHost, *keptSeatPage) {
	t.Helper()
	host := newBookingAutomationHost(nil, nil)
	host.parent = &browserfactory.WarmAutomation{}
	page := &keptSeatPage{
		adapter: &cgv.Adapter{}, parent: host.parent, key: key, openedAt: time.Now(), usedAt: time.Now(),
		check: &seatPageCheck{done: make(chan struct{})},
	}
	if !host.keepSeatPage(page) {
		t.Fatal("the page was not kept")
	}
	return host, page
}

func TestAPageUnderCheckIsOfferedAndWaitedFor(t *testing.T) {
	key := cgv.SeatPageKey(testSeatPageShowtime(24))
	look := webui.BookingLook{Showtime: testSeatPageShowtime(24)}
	host, page := checkedPageHost(t, key)
	if !host.canLook(look.Showtime, false, false) {
		t.Fatal("the page is not offered while it is checked")
	}
	compare := make(chan error)
	go host.checkSeatPage(page, func() error { return <-compare })
	taken := make(chan *keptSeatPage, 1)
	go func() { taken <- host.usableSeatPage(t.Context(), host.parent, look) }()
	select {
	case <-taken:
		t.Fatal("the look did not wait for the check")
	case <-time.After(20 * time.Millisecond):
	}
	compare <- nil
	if got := <-taken; got != page {
		t.Fatalf("took %v, want the checked page", got)
	}
	if !page.usable(t.Context()) || !(&keptSeatPage{}).usable(t.Context()) {
		t.Fatal("a checked page is not usable")
	}
}

func TestAPageThatFailsItsCheckIsGivenUp(t *testing.T) {
	look := webui.BookingLook{Showtime: testSeatPageShowtime(24)}
	failure := errors.New("the seat map changed")
	host, page := checkedPageHost(t, cgv.SeatPageKey(look.Showtime))
	host.checkSeatPage(page, func() error { return failure })
	if len(host.kept) != 0 || page.usable(t.Context()) {
		t.Fatal("a page that failed its check is still offered")
	}
	// The look took the page before the check failed.
	host, page = checkedPageHost(t, cgv.SeatPageKey(look.Showtime))
	page.check.err = failure
	close(page.check.done)
	if got := host.usableSeatPage(t.Context(), host.parent, look); got != nil || len(host.kept) != 0 {
		t.Fatalf("the look got %v although the page failed its check", got)
	}
}

func TestAnUrgentLookDoesNotWaitLongForACheck(t *testing.T) {
	look := webui.BookingLook{Showtime: testSeatPageShowtime(24), Urgent: true}
	host, page := checkedPageHost(t, cgv.SeatPageKey(look.Showtime))
	started := time.Now()
	if got := host.usableSeatPage(t.Context(), host.parent, look); got != nil {
		t.Fatal("the urgent look got a page that was never checked")
	}
	if waited := time.Since(started); waited < urgentSeatPageWait || waited > urgentSeatPageWait+time.Second {
		t.Fatalf("the urgent look waited %s, want %s", waited, urgentSeatPageWait)
	}
	// A canceled look takes no other page down with its own.
	host.kept = []*keptSeatPage{page, {adapter: page.adapter, parent: host.parent, key: "other", openedAt: time.Now(), check: page.check}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := host.usableSeatPage(ctx, host.parent, look); got != page || len(host.kept) != 1 {
		t.Fatalf("a canceled look took %v and left %d pages", got, len(host.kept))
	}
}
