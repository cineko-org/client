package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cineko-org/client/internal/adapters/browserfactory"
	"github.com/cineko-org/client/internal/adapters/cgv"
	"github.com/cineko-org/client/internal/application"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
)

// simulatedAnswer is what a look at one showtime takes and finds.
type simulatedAnswer struct {
	query, claim time.Duration
	loads        bool
	result       error
}

// simulatedCGV runs the looks of one person in virtual time, with the real
// query turns, load budget, and choice of showtimes.
type simulatedCGV struct {
	mu     sync.Mutex
	host   *bookingAutomationHost
	answer func(showtimeID string) simulatedAnswer
	looks  map[string][]time.Time
	loads  int
}

func (*simulatedCGV) CanAcceptExecution() bool                  { return true }
func (*simulatedCGV) RecordLocalSystemEvent(*clientpb.AppEvent) {}
func (simulated *simulatedCGV) ExecuteAvailability(ctx context.Context, monitorID string, showtime *catalogpb.Showtime, _ bool) error {
	return simulated.ExecuteRotation(ctx, monitorID, showtime)
}

func (simulated *simulatedCGV) ExecuteRotation(ctx context.Context, _ string, showtime *catalogpb.Showtime) error {
	id := showtime.GetId()
	var answer simulatedAnswer
	if err := simulated.host.queryPacer.run(ctx, id, sweepQueryInterval, func(context.Context) error {
		simulated.mu.Lock()
		answer = simulated.answer(id)
		simulated.looks[id] = append(simulated.looks[id], time.Now())
		if answer.loads {
			simulated.loads++
			simulated.host.loads.note()
		}
		simulated.mu.Unlock()
		time.Sleep(answer.query)
		return nil
	}); err != nil {
		return err
	}
	time.Sleep(answer.claim)
	return answer.result
}

func (simulated *simulatedCGV) looksAt(prefix string) int {
	simulated.mu.Lock()
	defer simulated.mu.Unlock()
	count := 0
	for id, looks := range simulated.looks {
		if strings.HasPrefix(id, prefix) {
			count += len(looks)
		}
	}
	return count
}

func (simulated *simulatedCGV) looksOf(id string) []time.Time {
	simulated.mu.Lock()
	defer simulated.mu.Unlock()
	return slices.Clone(simulated.looks[id])
}

// simulateOpenings watches 70 showtimes for a minute. Then openings more
// appear, perDate on each date, and length passes, while one of the old
// showtimes frees seats every 30 seconds. slowest is the longest that freed
// seats waited for their look.
func simulateOpenings(ctx context.Context, openings, perDate int32, length time.Duration, answer func(string) simulatedAnswer) (simulated *simulatedCGV, opened time.Time, slowest time.Duration) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	host := newBookingAutomationHost(nil, nil)
	host.loads, host.parent = &siteLoadBudget{}, &browserfactory.WarmAutomation{}
	simulated = &simulatedCGV{host: host, looks: make(map[string][]time.Time), answer: func(id string) simulatedAnswer {
		if strings.HasPrefix(id, "new") {
			return answer(id)
		}
		return simulatedAnswer{query: 500 * time.Millisecond, result: application.ErrSeatUnavailable}
	}}
	worker := &desktopMonitorWorker{server: simulated, canLook: host.canLook}
	runtime := newRotationRuntime(simulated, 2)
	runtime.worker = worker
	var targets []*localMonitorTarget
	add := func(id string, day, seats int32) {
		target := testLocalMonitorTarget(id, time.Now().Add(time.Duration(100+len(targets))*time.Hour))
		target.watchCancellations, target.seatCount = true, 3
		target.showtime.SetIdentity(testSeatPageShowtime(day).GetIdentity())
		target.showtime.SetAvailableSeats(seats)
		targets = append(targets, target)
	}
	for index := range int32(70) {
		add(fmt.Sprintf("old-%02d", index), 1+index/5, 10)
	}
	for day := range int32(3) {
		host.kept = append(host.kept, &keptSeatPage{
			adapter: &cgv.Adapter{}, parent: host.parent, key: cgv.SeatPageKey(testSeatPageShowtime(day + 1)), openedAt: time.Now(),
		})
	}
	ticker := time.NewTicker(localMonitorTick)
	defer ticker.Stop()
	begin, freed := time.Now(), 0
	var waiting *localMonitorTarget
	var waitingSince time.Time
	for time.Since(begin) < length+time.Minute {
		if opened.IsZero() && time.Since(begin) >= time.Minute {
			opened = time.Now()
			for index := range openings {
				add(fmt.Sprintf("new-%02d", index), 20+index/perDate, 600)
			}
		}
		if waiting != nil && slices.ContainsFunc(simulated.looksOf(waiting.showtime.GetId()), func(at time.Time) bool { return !at.Before(waitingSince) }) {
			waiting = nil
		}
		if waiting != nil {
			slowest = max(slowest, time.Since(waitingSince))
		} else if time.Since(begin) >= 2*time.Minute+time.Duration(freed)*30*time.Second {
			waiting, waitingSince = targets[freed*7%70], time.Now()
			waiting.showtime.SetAvailableSeats(waiting.showtime.GetAvailableSeats() + 3)
			freed++
		}
		inventory := &localMonitorInventory{activeMonitorIDs: []string{"monitor-1"}}
		for _, target := range targets {
			current := *target
			current.signal = localMonitorSignalCancellation
			inventory.targets = append(inventory.targets, &current)
		}
		worker.observeInventory(ctx, inventory, time.Now())
		runtime.startExecutions(ctx, inventory.targets)
		select {
		case result := <-runtime.done:
			runtime.handleResult(ctx, result)
		case <-ticker.C:
		}
	}
	cancel()
	time.Sleep(time.Minute)
	synctest.Wait()
	return simulated, opened, slowest
}

func TestEveryContestedOpeningGetsItsFirstLookWithinAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		simulated, opened, _ := simulateOpenings(t.Context(), 12, 4, 2*time.Minute, func(string) simulatedAnswer {
			return simulatedAnswer{query: 4 * time.Second, claim: 4 * time.Second, result: lostRace()}
		})
		var last time.Duration
		for index := range 12 {
			looks := simulated.looksOf(fmt.Sprintf("new-%02d", index))
			if len(looks) == 0 {
				t.Fatalf("opening %d of 12 got no look in two minutes", index)
			}
			last = max(last, looks[0].Sub(opened))
		}
		t.Logf("the last of 12 contested openings got its first look after %s", last)
		if last > time.Minute {
			t.Fatal("the openings wait behind showtimes that lose their seats")
		}
	})
}

func TestAStandingRefusalLeavesTheLooksToOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		simulated, _, slowest := simulateOpenings(t.Context(), 3, 3, 10*time.Minute, func(string) simulatedAnswer {
			return simulatedAnswer{query: 4 * time.Second, claim: 4 * time.Second, result: lostRace()}
		})
		refused, others := simulated.looksAt("new"), simulated.looksAt("old")
		t.Logf("10 minutes with 3 standing refusals: %d looks at them, %d at others, freed seats waited %s at most", refused, others, slowest)
		if refused > 3*(len(lostRaceGaps)+2) || others < 60 || slowest > 10*time.Second {
			t.Fatal("showtimes that refuse every hold take the looks of the others")
		}
	})
}

func TestClosedDatesAreAskedForWithFewLoads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		simulated, _, slowest := simulateOpenings(t.Context(), 6, 2, 10*time.Minute, func(string) simulatedAnswer {
			return simulatedAnswer{query: 7 * time.Second, loads: true, result: application.ErrBookingNotOpen}
		})
		others := simulated.looksAt("old")
		t.Logf("10 minutes with 3 closed dates: %d site loads, %d looks at others, freed seats waited %s at most", simulated.loads, others, slowest)
		if simulated.loads > 40 || simulated.loads < 20 || others < 40 || slowest > 10*time.Second {
			t.Fatal("closed dates cost too many loads or too many looks at others")
		}
	})
}

func TestAllOpeningsOfADateFollowWhenItTakesBookings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		begin := time.Now()
		const openAfter = 4 * time.Minute
		simulated, _, _ := simulateOpenings(t.Context(), 5, 5, 5*time.Minute, func(string) simulatedAnswer {
			if time.Since(begin) < openAfter {
				return simulatedAnswer{query: 7 * time.Second, loads: true, result: application.ErrBookingNotOpen}
			}
			return simulatedAnswer{query: 2 * time.Second, result: application.ErrSeatUnavailable}
		})
		for index := range 5 {
			looks := simulated.looksOf(fmt.Sprintf("new-%02d", index))
			if !slices.ContainsFunc(looks, func(at time.Time) bool {
				return at.Sub(begin) >= openAfter && at.Sub(begin) < openAfter+45*time.Second
			}) {
				t.Fatalf("opening %d was not read within 45 seconds after CGV took bookings: %v", index, looks)
			}
		}
	})
}
