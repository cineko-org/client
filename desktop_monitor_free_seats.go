package main

import "time"

// freeSeatTrend follows the free seats the schedule scan reports for one
// showtime between two looks at its seat page. The scan covers every date
// about twice a minute, while a turn of the rotation takes minutes, so growth
// here is the earliest sign of a cancellation.
type freeSeatTrend struct {
	// lowest is the fewest free seats reported since the last look, so seats
	// that were taken and then given back still count as freed.
	lowest int
	latest int
	// grewAt is when latest last went up.
	grewAt time.Time
}

func (trend *freeSeatTrend) freed() int { return trend.latest - trend.lowest }

// trackFreeSeats records the free seats of the current targets and forgets
// showtimes that are no longer targets. A look clears its showtime, and the
// next inventory starts it again from the count known then.
func (worker *desktopMonitorWorker) trackFreeSeats(targets []*localMonitorTarget, now time.Time) {
	previous := worker.freeSeats
	worker.freeSeats = make(map[string]*freeSeatTrend, len(targets))
	for _, target := range targets {
		key := localMonitorTargetKey(target)
		if key == "" {
			continue
		}
		seats := int(target.showtime.GetAvailableSeats())
		trend := previous[key]
		if trend == nil {
			trend = &freeSeatTrend{lowest: seats, latest: seats}
		}
		if seats > trend.latest {
			trend.grewAt = now
		}
		trend.latest, trend.lowest = seats, min(trend.lowest, seats)
		worker.freeSeats[key] = trend
	}
}

func (worker *desktopMonitorWorker) freedSeats(target *localMonitorTarget) int {
	if trend := worker.freeSeats[localMonitorTargetKey(target)]; trend != nil {
		return trend.freed()
	}
	return 0
}

// restoreFreedSeats gives a showtime its freed seats back after a look that
// broke before it read them, so that it keeps its place in front.
func (worker *desktopMonitorWorker) restoreFreedSeats(target *localMonitorTarget, freed int, grewAt time.Time) {
	key := localMonitorTargetKey(target)
	if freed <= 0 || key == "" {
		return
	}
	if worker.freeSeats == nil {
		worker.freeSeats = make(map[string]*freeSeatTrend)
	}
	trend := worker.freeSeats[key]
	if trend == nil {
		seats := int(target.showtime.GetAvailableSeats())
		trend = &freeSeatTrend{lowest: seats, latest: seats}
		worker.freeSeats[key] = trend
	}
	trend.lowest = max(min(trend.lowest, trend.latest-freed), 0)
	if trend.grewAt.IsZero() {
		trend.grewAt = grewAt
	}
}

// mostFreedSeats returns the candidate to open for its freed seats, or -1
// when none has any. A showtime that freed enough seats for the whole party
// goes first, and among equals the latest one, because freed seats are taken
// again quickly. Fewer freed seats still count: they can complete a group with
// seats that were already free.
func (worker *desktopMonitorWorker) mostFreedSeats(candidates []*localMonitorTarget) int {
	chosen, chosenFreed := -1, 0
	var chosenAt time.Time
	for index, candidate := range candidates {
		freed := min(worker.freedSeats(candidate), max(candidate.seatCount, 1))
		if freed <= 0 {
			continue
		}
		grewAt := worker.freeSeats[localMonitorTargetKey(candidate)].grewAt
		if freed > chosenFreed || freed == chosenFreed && grewAt.After(chosenAt) {
			chosen, chosenFreed, chosenAt = index, freed, grewAt
		}
	}
	return chosen
}
