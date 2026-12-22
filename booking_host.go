package main

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/cineko-org/client/internal/adapters/browserfactory"
	"github.com/cineko-org/client/internal/adapters/cgv"
	"github.com/cineko-org/client/internal/application"
	"github.com/cineko-org/client/internal/booking"
	"github.com/cineko-org/client/internal/interfaces/webui"
	"github.com/cineko-org/client/internal/logging"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
)

// bookingAutomationHost owns one authenticated headed Chrome process. Each
// exact showtime gets a page-local Adapter, so watcher tabs share login state
// without sharing seat-response queues or selection mutexes.
type bookingAutomationHost struct {
	pool  *booking.Pool
	probe *embeddedProbe

	mu      sync.Mutex
	opening chan struct{}
	parent  *browserfactory.WarmAutomation
	tabs    map[*bookingTabAutomation]struct{}
	winner  *bookingTabAutomation
	closed  bool
	// kept holds the seat pages that wait for their next look, at most
	// keepLimit of them.
	kept      []*keptSeatPage
	keepLimit int
	// loads is shared by everyone's hosts; nil means no limit.
	loads *siteLoadBudget

	attemptMu    sync.Mutex
	refusedHolds refusedHolds
	// loggedOutLooks counts the looks in a row that met a browser without a
	// login.
	loggedOutLooks int
	queryPacer     bookingQueryPacer
}

type bookingTabAutomation struct {
	*cgv.Adapter
	host   *bookingAutomationHost
	parent *browserfactory.WarmAutomation

	mu       sync.Mutex
	retained bool
	closed   bool
	// answered is set while the latest look on the tab read its seats.
	answered bool
	// refused is set once the latest look had a hold refused.
	refused bool
	// release detaches the tab from its look. It reports false when the look
	// was canceled first.
	release func() bool
}

func newBookingAutomationHost(pool *booking.Pool, probe *embeddedProbe) *bookingAutomationHost {
	return &bookingAutomationHost{
		pool: pool, probe: probe, tabs: make(map[*bookingTabAutomation]struct{}),
		keepLimit: keptSeatPages(),
	}
}

func (host *bookingAutomationHost) Open(ctx context.Context) (webui.Automation, error) {
	if host == nil || host.pool == nil || host.probe == nil || ctx == nil {
		return nil, errors.New("booking browser host dependencies are incomplete")
	}
	return host.probe.OpenBooking(func() (webui.Automation, error) {
		if err := host.queryPacer.pauseError(); err != nil {
			return nil, err
		}
		parent, err := host.acquireParent(ctx)
		if err != nil {
			return nil, err
		}
		tab, release, err := host.tabFor(ctx, parent)
		if err != nil {
			// Canceling one queued tab must not recycle the shared browser and
			// interrupt other watchers (or a tab being handed off for payment).
			if ctx.Err() == nil {
				host.invalidate(parent)
			}
			return nil, err
		}
		automation := &bookingTabAutomation{Adapter: tab, host: host, parent: parent, release: release}
		host.mu.Lock()
		if host.closed || host.parent != parent || host.winner != nil {
			host.mu.Unlock()
			tab.Close()
			return nil, booking.ErrProcessInvalid
		}
		host.tabs[automation] = struct{}{}
		host.mu.Unlock()
		return automation, nil
	})
}

func (host *bookingAutomationHost) acquireParent(ctx context.Context) (*browserfactory.WarmAutomation, error) {
	for {
		host.mu.Lock()
		if host.closed {
			host.mu.Unlock()
			return nil, booking.ErrPoolClosed
		}
		if host.winner != nil {
			host.mu.Unlock()
			return nil, application.ErrSeatUnavailable
		}
		if host.parent != nil {
			parent := host.parent
			host.mu.Unlock()
			return parent, nil
		}
		if host.opening != nil {
			opening := host.opening
			host.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-opening:
			}
			continue
		}
		opening := make(chan struct{})
		host.opening = opening
		host.mu.Unlock()

		lease, err := host.pool.Acquire(ctx)
		var parent *browserfactory.WarmAutomation
		if err == nil {
			parent, err = browserfactory.WarmAutomationFromLease(lease)
			if err != nil {
				lease.Release()
			}
		}
		host.mu.Lock()
		if err == nil && !host.closed && host.parent == nil {
			host.parent = parent
		}
		host.opening = nil
		close(opening)
		closed := host.closed
		host.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if closed {
			parent.Close()
			return nil, booking.ErrPoolClosed
		}
		go host.watchParent(parent)
		return parent, nil
	}
}

func (host *bookingAutomationHost) watchParent(parent *browserfactory.WarmAutomation) {
	failure := parent.PaymentFailure()
	if failure == nil {
		return
	}
	<-failure
	host.invalidate(parent)
}

// Reasons no showtime tab can be opened right now. A closed host, an open
// payment window and a query pause end by themselves or are reported where
// they start; only a browser that stays unready is a fault of its own.
const (
	bookingHoldClosed  = "host_closed"
	bookingHoldPayment = "payment_open"
	bookingHoldQueries = "queries_paused"
	// bookingHoldRefused is a query pause because CGV turned the browser away.
	bookingHoldRefused = "browser_refused"
	bookingHoldBrowser = "browser_not_ready"
)

// Hold names why no showtime tab can be opened now, or "" when one can.
func (host *bookingAutomationHost) Hold() string {
	if host == nil {
		return bookingHoldClosed
	}
	host.mu.Lock()
	closed, paying := host.closed, host.winner != nil
	available := host.parent != nil || host.opening != nil
	host.mu.Unlock()
	paused := host.queryPacer.pauseError()
	switch {
	case closed:
		return bookingHoldClosed
	case paying:
		return bookingHoldPayment
	case providerRefused(paused):
		return bookingHoldRefused
	case paused != nil:
		return bookingHoldQueries
	case available || host.pool != nil && host.pool.Stats().Ready > 0:
		return ""
	default:
		return bookingHoldBrowser
	}
}

func (host *bookingAutomationHost) CanAccept() bool {
	return host.Hold() == ""
}

func (host *bookingAutomationHost) SetDemand(active bool) {
	if host == nil || host.pool == nil {
		return
	}
	if active {
		host.pool.SetDesired(booking.DefaultWarmBrowserCapacity)
		return
	}
	host.Reset()
	host.pool.SetDesired(0)
}

func (host *bookingAutomationHost) PreparePayment(
	automation *bookingTabAutomation,
	ctx context.Context,
	showtime *catalogpb.Showtime,
	labels []string,
) (*clientpb.Reservation, error) {
	host.attemptMu.Lock()
	defer host.attemptMu.Unlock()
	host.mu.Lock()
	if host.closed || host.parent != automation.parent || host.winner != nil && host.winner != automation {
		host.mu.Unlock()
		return nil, application.ErrSeatUnavailable
	}
	host.mu.Unlock()
	if err := host.queryPacer.pauseError(); providerRefused(err) {
		return nil, err
	}
	// A page seats were pressed on is not used for another look, unless the
	// refusal left it clean.
	automation.looked(errTabBusy)
	started := time.Now()
	reservation, err := automation.Adapter.PreparePayment(ctx, showtime, labels)
	if err != nil {
		err = automation.claimFailed(refusedHold{at: time.Now(), showtimeID: showtime.GetId(), labels: labels}, err)
		if providerRefused(err) {
			host.queryPacer.settle(ctx, showtime.GetId(), started, err)
		}
		return nil, err
	}
	host.refusedHolds.clear()
	host.mu.Lock()
	if !host.closed && host.parent == automation.parent {
		host.winner = automation
	}
	host.mu.Unlock()
	return reservation, nil
}

// claimFailed notes what a failed claim says about its page and the account.
func (automation *bookingTabAutomation) claimFailed(hold refusedHold, err error) error {
	var refusal interface{ PageCleared() bool }
	if errors.As(err, &refusal) && refusal.PageCleared() {
		automation.looked(nil)
	}
	// An alert about the seats themselves, such as a place for wheelchairs,
	// says nothing about the account. Only a limit does.
	ofAccount := errors.Is(err, cgv.ErrSeatHoldRefused) || errors.Is(err, cgv.ErrSeatAlert) && cgv.NamesLimit(err.Error())
	if ofAccount && !someoneGotSeats(err, hold.labels) && automation.firstRefusal() {
		return automation.host.refusedHolds.add(hold, err)
	}
	return err
}

// someoneGotSeats reports whether the seats CGV sent after a refusal show that
// one of the refused ones is gone, so that the race was lost and the account is
// not at fault. An answer that names a limit is about the account all the same.
func someoneGotSeats(err error, labels []string) bool {
	var refusal application.SeatRefusal
	if !errors.As(err, &refusal) || refusal.FreshSeats() == nil || cgv.NamesLimit(err.Error()) {
		return false
	}
	free := freeSeatLabels(refusal.FreshSeats())
	return slices.ContainsFunc(labels, func(label string) bool { return !free[label] })
}

func (automation *bookingTabAutomation) PreparePayment(
	ctx context.Context,
	showtime *catalogpb.Showtime,
	labels []string,
) (*clientpb.Reservation, error) {
	reservation, err := automation.host.PreparePayment(automation, ctx, showtime, labels)
	if errors.Is(err, cgv.ErrAuthenticationRequired) {
		// Its looks may go on well while CGV holds no seats for it.
		automation.host.Reset()
	}
	return reservation, err
}

func (automation *bookingTabAutomation) RetainPayment() error {
	automation.mu.Lock()
	defer automation.mu.Unlock()
	if automation.closed {
		return booking.ErrProcessInvalid
	}
	automation.host.mu.Lock()
	winner := automation.host.winner == automation && automation.host.parent == automation.parent
	automation.host.mu.Unlock()
	if !winner {
		return booking.ErrProcessInvalid
	}
	if err := automation.parent.RetainPayment(); err != nil {
		return err
	}
	automation.retained = true
	automation.host.closeLosers(automation)
	return nil
}

func (automation *bookingTabAutomation) PaymentFailure() <-chan struct{} {
	if automation == nil || automation.parent == nil {
		return nil
	}
	return automation.parent.PaymentFailure()
}

func (automation *bookingTabAutomation) Close() {
	if automation == nil {
		return
	}
	automation.mu.Lock()
	if automation.closed {
		automation.mu.Unlock()
		return
	}
	automation.closed = true
	retained := automation.retained
	automation.mu.Unlock()
	automation.host.removeTab(automation)
	if retained {
		// The whole browser goes, which the pool enforces. The tab alone may
		// not close while a payment pop-up asks something.
		automation.host.releasePayment(automation.parent)
		return
	}
	if !automation.keep() {
		automation.Adapter.Close()
	}
}

// discard closes the tab for good, whatever its latest look found.
func (automation *bookingTabAutomation) discard() {
	automation.looked(errTabDiscarded)
	automation.Close()
}

// Reasons a tab is not kept although its latest look answered.
var (
	errTabDiscarded = errors.New("booking tab discarded")
	errTabBusy      = errors.New("booking tab is in use")
)

func (host *bookingAutomationHost) closeLosers(winner *bookingTabAutomation) {
	host.mu.Lock()
	losers := make([]*bookingTabAutomation, 0, len(host.tabs))
	for tab := range host.tabs {
		if tab != winner {
			losers = append(losers, tab)
		}
	}
	dropped := host.dropSeatPages()
	host.mu.Unlock()
	closeSeatPages(dropped)
	for _, tab := range losers {
		tab.discard()
	}
}

func (host *bookingAutomationHost) removeTab(tab *bookingTabAutomation) {
	host.mu.Lock()
	delete(host.tabs, tab)
	if host.winner == tab && !tab.retained {
		host.winner = nil
	}
	host.mu.Unlock()
}

func (host *bookingAutomationHost) releasePayment(parent *browserfactory.WarmAutomation) {
	host.mu.Lock()
	if host.parent != parent {
		host.mu.Unlock()
		return
	}
	host.parent = nil
	host.winner = nil
	dropped := host.dropSeatPages()
	host.mu.Unlock()
	parent.Close()
	closeSeatPages(dropped)
	logging.Info(context.Background(), "cgv.booking.host.released",
		"event", "cgv.booking.host.released", "scenario", "booking_monitoring",
		"operation", "release_payment_browser", "outcome", "completed")
}

func (host *bookingAutomationHost) invalidate(parent *browserfactory.WarmAutomation) {
	host.mu.Lock()
	if host.parent != parent {
		host.mu.Unlock()
		return
	}
	host.parent = nil
	host.winner = nil
	tabs := make([]*bookingTabAutomation, 0, len(host.tabs))
	for tab := range host.tabs {
		tabs = append(tabs, tab)
	}
	dropped := host.dropSeatPages()
	host.mu.Unlock()
	// The browser goes first, so that no tab of a hung one is waited for.
	parent.Close()
	closeSeatPages(dropped)
	for _, tab := range tabs {
		tab.discard()
	}
}

// loggedOutLookLimit is how many looks in a row may find the browser without
// its login before a fresh browser, which checks the login first, replaces it.
const loggedOutLookLimit = 2

// noteLogin replaces the browser once looks keep finding it logged out. The
// account check may see a valid login all the while, so nothing else would.
func (host *bookingAutomationHost) noteLogin(err error) {
	if paused := (*bookingQueryPausedError)(nil); errors.As(err, &paused) {
		return // The look did not happen.
	}
	host.mu.Lock()
	switch {
	case err == nil:
		host.loggedOutLooks = 0
	case errors.Is(err, cgv.ErrAuthenticationRequired):
		host.loggedOutLooks++
	}
	replace := host.loggedOutLooks >= loggedOutLookLimit
	if replace {
		host.loggedOutLooks = 0
	}
	host.mu.Unlock()
	if replace {
		host.Reset() // Leaves a browser with an open payment alone.
	}
}

func (host *bookingAutomationHost) Reset() {
	if host == nil {
		return
	}
	// Monitoring demand is not payment ownership. Wait until a seat attempt
	// has either failed or installed its winner before retiring the host.
	host.attemptMu.Lock()
	defer host.attemptMu.Unlock()
	host.mu.Lock()
	if host.winner != nil && !host.closed {
		host.mu.Unlock()
		return
	}
	parent := host.parent
	host.parent = nil
	host.winner = nil
	tabs := make([]*bookingTabAutomation, 0, len(host.tabs))
	for tab := range host.tabs {
		tabs = append(tabs, tab)
	}
	dropped := host.dropSeatPages()
	host.mu.Unlock()
	parent.Close()
	closeSeatPages(dropped)
	for _, tab := range tabs {
		tab.discard()
	}
}

func (host *bookingAutomationHost) Close() {
	if host == nil {
		return
	}
	host.mu.Lock()
	host.closed = true
	host.mu.Unlock()
	host.Reset()
}
