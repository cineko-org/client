package main

import (
	"slices"
	"sync"
	"time"
)

// Everyone's browsers leave through one address, and CGV has refused it after
// hours at about 700 loads of its site an hour. Looks on open seat pages load
// nothing, so only full loads count: past siteLoadLimit within siteLoadWindow
// the sweep and the questions about closed dates stay on open pages, and
// urgent looks go on up to urgentSiteLoadLimit.
const (
	siteLoadWindow      = 5 * time.Minute
	siteLoadLimit       = 20
	urgentSiteLoadLimit = 40
)

// siteLoadBudget counts the loads of CGV's site by everyone's booking
// browsers. A nil budget has no limit.
type siteLoadBudget struct {
	mu    sync.Mutex
	loads []time.Time
}

func (budget *siteLoadBudget) note() {
	if budget == nil {
		return
	}
	budget.mu.Lock()
	defer budget.mu.Unlock()
	now := time.Now()
	budget.loads = append(slices.DeleteFunc(budget.loads, func(at time.Time) bool {
		return now.Sub(at) >= siteLoadWindow
	}), now)
}

// allows reports whether a look may load the site now.
func (budget *siteLoadBudget) allows(urgent bool, now time.Time) bool {
	if budget == nil {
		return true
	}
	limit := siteLoadLimit
	if urgent {
		limit = urgentSiteLoadLimit
	}
	budget.mu.Lock()
	defer budget.mu.Unlock()
	recent := 0
	for _, at := range budget.loads {
		if now.Sub(at) < siteLoadWindow {
			recent++
		}
	}
	return recent < limit
}
