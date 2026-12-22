package main

import (
	"context"
	"slices"
	"time"

	"github.com/cineko-org/client/internal/adapters/browserfactory"
	"github.com/cineko-org/client/internal/adapters/cgv"
	"github.com/cineko-org/client/internal/interfaces/webui"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
)

// A look that finds no seats leaves its tab on the seat page. The host keeps a
// few of those tabs, because a kept page shows another showtime of its day
// after one press and another day after three, where a new tab loads the site.
//
// CINEKO_SEAT_PAGES sets how many tabs one person's browser keeps between
// looks. Each costs the memory of one CGV page.
const (
	keptSeatPagesEnv     = "CINEKO_SEAT_PAGES"
	defaultKeptSeatPages = 3
	// seatPageMaxAge replaces a kept page by a fresh one before the memory it
	// gathers and the age of its session matter.
	seatPageMaxAge = 20 * time.Minute
	// urgentSeatPageWait is how long an urgent look waits for the check of a
	// kept page. A new page takes about four seconds to show its seats.
	urgentSeatPageWait = 3 * time.Second
)

func keptSeatPages() int { return boundedTabSetting(keptSeatPagesEnv, defaultKeptSeatPages) }

// keptSeatPage is an open tab between two looks.
type keptSeatPage struct {
	adapter *cgv.Adapter
	parent  *browserfactory.WarmAutomation
	// key is the auditorium and day the page shows.
	key      string
	openedAt time.Time
	usedAt   time.Time
	// check ends once the drawn seat map was compared with the seat data. Nil
	// means that the page needs no check.
	check *seatPageCheck
}

// seatPageCheck is the comparison that runs after a look gave its page back.
type seatPageCheck struct {
	done chan struct{}
	// err is set before done closes.
	err error
}

// usable waits until the page is checked and reports whether it passed. A
// check that outlasts ctx counts as failed.
func (page *keptSeatPage) usable(ctx context.Context) bool {
	if page.check == nil {
		return true
	}
	select {
	case <-page.check.done:
		return page.check.err == nil
	default:
	}
	select {
	case <-page.check.done:
		return page.check.err == nil
	case <-ctx.Done():
		return false
	}
}

// takeSeatPage hands out the kept page for a look: one that already shows the
// day, else the one unused for longest when no more pages may be kept or the
// look cannot wait for a new page to load. Nil asks for a new tab. The caller
// closes the outdated pages it gets back. No page is outdated, and any will do,
// while no new one may be loaded or could end up in CGV's waiting line.
func (host *bookingAutomationHost) takeSeatPage(parent *browserfactory.WarmAutomation, key string, urgent bool, now time.Time) (*keptSeatPage, []*keptSeatPage) {
	loads := host.loads.allows(urgent, now)
	replace := loads && !host.queryPacer.siteBusy(now)
	host.mu.Lock()
	defer host.mu.Unlock()
	var fresh, outdated []*keptSeatPage
	for _, page := range host.kept {
		if page.parent != parent || replace && now.Sub(page.openedAt) >= seatPageMaxAge {
			outdated = append(outdated, page)
			continue
		}
		fresh = append(fresh, page)
	}
	host.kept = fresh
	chosen := -1
	for index, page := range fresh {
		if key != "" && page.key == key {
			chosen = index
			break
		}
		if (urgent || !loads || len(fresh)+len(host.tabs) >= host.keepLimit) && (chosen < 0 || page.usedAt.Before(fresh[chosen].usedAt)) {
			chosen = index
		}
	}
	if chosen < 0 {
		return nil, outdated
	}
	page := fresh[chosen]
	host.kept = slices.Delete(fresh, chosen, chosen+1)
	return page, outdated
}

// siteQueued returns how many looks wait in CGV's line.
func (host *bookingAutomationHost) siteQueued() int { return host.queryPacer.siteQueued() }

// canLook reports whether a look at the showtime can answer now. While CGV
// keeps a tab of this browser in its waiting line, only a kept seat page of the
// showtime's day can: another tab would stand in the same line, and the tabs
// that can still see seats would run out. An urgent look may join once. When
// the site may not be loaded any kept page can, but not for a look that needs
// CGV's newest dates. A look of the sweep starts only when its turn is near.
func (host *bookingAutomationHost) canLook(showtime *catalogpb.Showtime, urgent, newestDates bool) bool {
	now := time.Now()
	if !urgent && !host.queryPacer.turnSoon(now) {
		return false
	}
	mayLeave := host.queryPacer.mayLeaveSeatPage(urgent)
	if mayLeave && host.loads.allows(urgent, now) {
		return true
	}
	key := cgv.SeatPageKey(showtime)
	host.mu.Lock()
	defer host.mu.Unlock()
	return !newestDates && slices.ContainsFunc(host.kept, func(page *keptSeatPage) bool { return mayLeave || page.key == key })
}

// usableSeatPage takes a kept page that passed its check, or returns nil when
// a new tab is the better way. In CGV's line a new tab takes minutes, so even
// an urgent look then waits for the check.
func (host *bookingAutomationHost) usableSeatPage(ctx context.Context, parent *browserfactory.WarmAutomation, look webui.BookingLook) *keptSeatPage {
	patience := ctx
	if look.Urgent && !host.queryPacer.siteBusy(time.Now()) {
		var cancel context.CancelFunc
		patience, cancel = context.WithTimeout(ctx, urgentSeatPageWait)
		defer cancel()
	}
	for {
		page, outdated := host.takeSeatPage(parent, cgv.SeatPageKey(look.Showtime), look.Urgent, time.Now())
		closeSeatPages(outdated)
		// A canceled look closes the one page it took, not the others.
		if page == nil || page.usable(patience) || ctx.Err() != nil {
			return page
		}
		page.adapter.Close()
	}
}

// tabFor returns a tab for the look ctx describes: a kept seat page or a new
// tab. The tab outlives the look when the host keeps it, so ctx closes it only
// until release detaches the two.
func (host *bookingAutomationHost) tabFor(ctx context.Context, parent *browserfactory.WarmAutomation) (tab *cgv.Adapter, release func() bool, err error) {
	if page := host.usableSeatPage(ctx, parent, webui.BookingLookFrom(ctx)); page != nil {
		return page.adapter, context.AfterFunc(ctx, page.adapter.Close), nil
	}
	tabContext, cancelTab := context.WithCancel(context.WithoutCancel(ctx))
	release = context.AfterFunc(ctx, cancelTab)
	if tab, err = parent.OpenTab(tabContext); err != nil {
		cancelTab()
		return nil, nil, err
	}
	return tab, release, nil
}

// keepSeatPage takes the tab of a finished look back, unless the host moved on
// or keeps enough pages already.
func (host *bookingAutomationHost) keepSeatPage(page *keptSeatPage) bool {
	host.mu.Lock()
	defer host.mu.Unlock()
	if host.closed || host.parent != page.parent || host.winner != nil || len(host.kept) >= host.keepLimit {
		return false
	}
	host.kept = append(host.kept, page)
	return true
}

// forgetSeatPage stops offering a page that failed its check. A look that took
// the page meanwhile learns of it from the check.
func (host *bookingAutomationHost) forgetSeatPage(page *keptSeatPage) {
	host.mu.Lock()
	defer host.mu.Unlock()
	host.kept = slices.DeleteFunc(host.kept, func(kept *keptSeatPage) bool { return kept == page })
}

// dropSeatPages empties the kept pages. The caller holds host.mu and closes
// what it gets back after releasing it.
func (host *bookingAutomationHost) dropSeatPages() []*keptSeatPage {
	dropped := host.kept
	host.kept = nil
	return dropped
}

func closeSeatPages(pages []*keptSeatPage) {
	for _, page := range pages {
		page.adapter.Close()
	}
}

// beginLook starts a look: the tab is in use, and no hold was refused yet.
func (automation *bookingTabAutomation) beginLook() {
	automation.mu.Lock()
	automation.answered, automation.refused = false, false
	automation.mu.Unlock()
}

// firstRefusal reports whether CGV refused no other hold of this look yet. One
// look tries several seat groups, which says no more about the account than one.
func (automation *bookingTabAutomation) firstRefusal() bool {
	automation.mu.Lock()
	defer automation.mu.Unlock()
	first := !automation.refused
	automation.refused = true
	return first
}

// looked records how the tab's latest look ended. Only a page that answered is
// worth keeping.
func (automation *bookingTabAutomation) looked(err error) {
	automation.mu.Lock()
	automation.answered = err == nil
	automation.mu.Unlock()
}

// keep takes the tab away from a look that found nothing to hold. It reports
// false when the tab has to be closed instead, because its look was canceled
// or failed. The page is offered again at once, because the next look follows
// within milliseconds. The drawn seat map is compared with the seat data
// meanwhile, which can take seconds, and whoever takes the page waits for it.
func (automation *bookingTabAutomation) keep() bool {
	automation.mu.Lock()
	answered := automation.answered && !automation.retained
	release := automation.release
	automation.mu.Unlock()
	// release reports false once the look was canceled, and the tab with it.
	if !answered || release == nil || !release() {
		return false
	}
	key, openedAt := automation.SeatPageOpen()
	if key == "" {
		return false
	}
	page := &keptSeatPage{
		adapter: automation.Adapter, parent: automation.parent, key: key, openedAt: openedAt, usedAt: time.Now(),
		check: &seatPageCheck{done: make(chan struct{})},
	}
	if !automation.host.keepSeatPage(page) {
		return false
	}
	go automation.host.checkSeatPage(page, func() error { return page.adapter.CheckSeatPage(context.Background()) })
	return true
}

// checkSeatPage ends the page's check and gives the page up when it failed.
func (host *bookingAutomationHost) checkSeatPage(page *keptSeatPage, compare func() error) {
	page.check.err = compare()
	close(page.check.done)
	if page.check.err != nil {
		host.forgetSeatPage(page)
		page.adapter.Close()
	}
}
