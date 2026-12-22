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
}

// takeSeatPage hands out the kept page for a look: one that already shows the
// day, else the one unused for longest when no more pages may be kept or the
// look cannot wait for a new page to load. Nil asks for a new tab. The caller
// closes the outdated pages it gets back. No page is outdated while a new one
// could end up in CGV's waiting line.
func (host *bookingAutomationHost) takeSeatPage(parent *browserfactory.WarmAutomation, key string, urgent bool, now time.Time) (*keptSeatPage, []*keptSeatPage) {
	busy := host.queryPacer.siteBusy(now)
	host.mu.Lock()
	defer host.mu.Unlock()
	var fresh, outdated []*keptSeatPage
	for _, page := range host.kept {
		if page.parent != parent || !busy && now.Sub(page.openedAt) >= seatPageMaxAge {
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
		if (urgent || len(fresh)+len(host.tabs) >= host.keepLimit) && (chosen < 0 || page.usedAt.Before(fresh[chosen].usedAt)) {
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
// that can still see seats would run out. An urgent look may join once.
func (host *bookingAutomationHost) canLook(showtime *catalogpb.Showtime, urgent bool) bool {
	if host.queryPacer.mayLeaveSeatPage(urgent) {
		return true
	}
	key := cgv.SeatPageKey(showtime)
	host.mu.Lock()
	defer host.mu.Unlock()
	return slices.ContainsFunc(host.kept, func(page *keptSeatPage) bool { return page.key == key })
}

// tabFor returns a tab for the look ctx describes: a kept seat page or a new
// tab. The tab outlives the look when the host keeps it, so ctx closes it only
// until release detaches the two.
func (host *bookingAutomationHost) tabFor(ctx context.Context, parent *browserfactory.WarmAutomation) (tab *cgv.Adapter, release func() bool, err error) {
	look := webui.BookingLookFrom(ctx)
	page, outdated := host.takeSeatPage(parent, cgv.SeatPageKey(look.Showtime), look.Urgent, time.Now())
	closeSeatPages(outdated)
	if page != nil {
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

// looked records how the tab's latest look ended. Only a page that answered is
// worth keeping.
func (automation *bookingTabAutomation) looked(err error) {
	automation.mu.Lock()
	automation.answered = err == nil
	automation.mu.Unlock()
}

// keep takes the tab away from a look that found nothing to hold. It reports
// false when the tab has to be closed instead, because its look was canceled
// or failed. The drawn seat map is compared with the seat data before the page
// is offered again, but not here: that can take seconds, and the next look
// waits for this one to end.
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
	}
	go func() {
		if page.adapter.CheckSeatPage(context.Background()) != nil || !automation.host.keepSeatPage(page) {
			page.adapter.Close()
		}
	}()
	return true
}
