package main

import (
	"time"

	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
)

// delistedAfter is how long a showtime has to be missing from the catalog
// before its return counts as an opening. The scan reads every date several
// times a minute, so a scan or two that miss it stay well below.
const delistedAfter = 5 * time.Minute

// showtimeListing says since when the catalog lists a showtime. Inventories
// are counted, not timed: two of them can carry the same time.
type showtimeListing struct {
	// since is the inventory the showtime first appeared in, latest the last
	// one that had it.
	since, latest int
	missingSince  time.Time
}

// trackListings follows which showtimes the catalog lists. A monitor's targets
// would not do: an edited monitor matches other showtimes that were there all
// along. An empty catalog says nothing about any of them.
func (worker *desktopMonitorWorker) trackListings(inventory *localMonitorInventory, now time.Time) {
	worker.inventories++
	if len(inventory.listed)+len(inventory.targets) == 0 {
		return
	}
	for _, showtime := range inventory.listed {
		worker.noteListed(showtime)
	}
	for _, target := range inventory.targets {
		worker.noteListed(target.showtime)
	}
	for id, listing := range worker.listings {
		switch {
		case listing.latest == worker.inventories:
		case listing.missingSince.IsZero():
			listing.missingSince = now
		case now.Sub(listing.missingSince) >= delistedAfter:
			delete(worker.listings, id)
		}
	}
}

func (worker *desktopMonitorWorker) noteListed(showtime *catalogpb.Showtime) {
	listing := worker.listings[showtime.GetId()]
	if listing == nil {
		listing = &showtimeListing{since: worker.inventories}
		worker.listings[showtime.GetId()] = listing
	}
	listing.latest, listing.missingSince = worker.inventories, time.Time{}
}

// openedSinceLastSeen reports whether the target's showtime was listed after
// its monitor was last active. A monitor seen for the first time has no
// openings, only showtimes that were there before it.
func (worker *desktopMonitorWorker) openedSinceLastSeen(target *localMonitorTarget) bool {
	seen, known := worker.monitorSeen[target.monitorID]
	listing := worker.listings[target.showtime.GetId()]
	return known && listing != nil && listing.since > seen
}

// noteMonitorsSeen ends an inventory. A monitor whose preset could not be read
// had no targets to compare, so its openings wait for the next inventory.
func (worker *desktopMonitorWorker) noteMonitorsSeen(inventory *localMonitorInventory) {
	for _, monitorID := range inventory.activeMonitorIDs {
		if !inventory.unresolved[monitorID] {
			worker.monitorSeen[monitorID] = worker.inventories
		}
	}
}

// firstOpening returns the newly opened candidate to look at first, or -1. It
// passes over those that had a look since they opened. When a whole day opens
// at once, the showtime with the most free seats is the likeliest to have the
// party's; the count is zero as long as it is not known.
func (worker *desktopMonitorWorker) firstOpening(candidates []*localMonitorTarget) int {
	chosen := -1
	for index, candidate := range candidates {
		key := localMonitorTargetKey(candidate)
		if candidate.signal != localMonitorSignalNewSchedule || worker.lastAttempt[key].After(worker.newTargets[key]) {
			continue
		}
		if chosen < 0 || moreFreeSeats(candidate, candidates[chosen]) {
			chosen = index
		}
	}
	return chosen
}

func moreFreeSeats(left, right *localMonitorTarget) bool {
	leftSeats, rightSeats := left.showtime.GetAvailableSeats(), right.showtime.GetAvailableSeats()
	if leftSeats != rightSeats {
		return leftSeats > rightSeats
	}
	return localMonitorTargetLess(left, right)
}
