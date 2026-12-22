package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/adapters/browserfactory"
	"github.com/cineko-org/client/internal/adapters/cgv"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	commonpb "github.com/cineko-org/contracts/v3/gen/go/cineko/common"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"
)

func (p *bookingQueryPacer) wait(ctx context.Context) error {
	return p.run(ctx, refreshQueryInterval, func(context.Context) error { return nil })
}

func TestConcurrentSeatQueriesShareOneBudget(t *testing.T) {
	var pacer bookingQueryPacer
	measure := func(wait func(context.Context) error) []time.Time {
		starts := make(chan time.Time, 4)
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if err := wait(t.Context()); err != nil {
					t.Error(err)
					return
				}
				starts <- time.Now()
			})
		}
		wg.Wait()
		close(starts)
		var result []time.Time
		for started := range starts {
			result = append(result, started)
		}
		slices.SortFunc(result, func(a, b time.Time) int { return a.Compare(b) })
		if len(result) != 4 {
			t.Fatalf("started %d/4 queries", len(result))
		}
		return result
	}
	// The previous boundary called the adapter directly, with no shared wait.
	before := measure(func(context.Context) error { return nil })
	after := measure(pacer.wait)
	var first, previous time.Time
	for _, started := range after {
		if first.IsZero() {
			first = started
		}
		if !previous.IsZero() && started.Sub(previous) < refreshQueryInterval-20*time.Millisecond {
			t.Fatalf("query starts only %s apart", started.Sub(previous))
		}
		previous = started
	}
	t.Logf("4 simultaneous query starts, same no-network workload: previous span=%s, paced span=%s, minimum spacing=%s", before[3].Sub(before[0]), previous.Sub(first), refreshQueryInterval)
}

func TestCanceledQueryDoesNotConsumeFutureSlot(t *testing.T) {
	var pacer bookingQueryPacer
	if err := pacer.wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	deadline := pacer.next
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := pacer.wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if !pacer.next.Equal(deadline) {
		t.Fatal("canceled query delayed the next tab")
	}
}

func TestSharedCinemaFailureStopsOtherShowtimeQueries(t *testing.T) {
	for _, cause := range []error{cgv.ErrUIContractChanged, cgv.ErrAuthenticationRequired, cgv.ErrCaptchaRequired, cgv.ErrProviderAccessBlocked} {
		t.Run(cause.Error(), func(t *testing.T) {
			// Compare query invocations only: the previous gate paced starts
			// but did not share failures between different showtime tabs.
			beforeCalls := 0
			previousQuery := func() error { beforeCalls++; return cause }
			for range 21 {
				_ = previousQuery()
			}
			var pacer bookingQueryPacer
			var calls atomic.Int32
			var group sync.WaitGroup
			for range 21 {
				group.Go(func() {
					err := pacer.run(t.Context(), sweepQueryInterval, func(context.Context) error { calls.Add(1); return cause })
					if !errors.Is(err, cause) {
						t.Errorf("query error = %v", err)
					}
				})
			}
			group.Wait()
			t.Logf("21 showtimes, same failing query: independent failure handling=%d calls, shared gate=%d calls (query-count comparison, not a timing benchmark)", beforeCalls, calls.Load())
			if calls.Load() != 1 {
				t.Fatalf("broken cinema flow repeated %d times", calls.Load())
			}
			if pacer.pauseError() == nil {
				t.Fatal("browser capacity should be paused")
			}
			pacer.mu.Lock()
			pacer.paused.after = time.Now().Add(-time.Second)
			pacer.mu.Unlock()
			pacer.next = time.Now().Add(-time.Second)
			if err := pacer.run(t.Context(), sweepQueryInterval, func(context.Context) error { calls.Add(1); return cause }); !errors.Is(err, cause) {
				t.Fatal(err)
			}
			want := time.Minute
			if providerRefused(cause) {
				want = 2 * bookingRefusedPause
			}
			if remaining := time.Until(pacer.paused.after); calls.Load() != 2 || remaining < want-time.Second || remaining > want {
				t.Fatalf("shared retry waits %s after the second failure, want %s", remaining, want)
			}
			pacer.paused.after = time.Now().Add(-time.Second)
			pacer.next = time.Now().Add(-time.Second)
			if err := pacer.run(t.Context(), sweepQueryInterval, func(context.Context) error { return nil }); err != nil {
				t.Fatal(err)
			}
			if pacer.pauseError() != nil || pacer.failures != 0 {
				t.Fatal("successful recovery did not clear the shared failure")
			}
		})
	}
}

func TestUrgentLooksSkipTheIntervalButHaveALimit(t *testing.T) {
	now := time.Now()
	pacer := bookingQueryPacer{next: now.Add(time.Minute)}
	if got := pacer.delay(false, now); got != time.Minute {
		t.Fatalf("a look of the sweep waits %s, want its interval", got)
	}
	for look := range urgentQueryBurst {
		if got := pacer.delay(true, now); got > 0 {
			t.Fatalf("urgent look %d waits %s", look+1, got)
		}
	}
	if got := pacer.delay(true, now); got != urgentQueryInterval {
		t.Fatalf("the look after the burst waits %s, want %s", got, urgentQueryInterval)
	}
	later := now.Add(urgentQueryInterval)
	if first, second := pacer.delay(true, later), pacer.delay(true, later); first > 0 || second != urgentQueryInterval {
		t.Fatalf("one interval later the looks wait %s and %s, want one to go", first, second)
	}
	pacer.next = later.Add(time.Second)
	if got := pacer.delay(true, later); got != time.Second {
		t.Fatalf("an urgent look waits %s although an ordinary one could go after a second", got)
	}
}

func TestRepeatedlyRefusedHoldsStopTheClaims(t *testing.T) {
	var holds refusedHolds
	now, cause := time.Now(), errors.New("seats are no longer selectable")
	for range refusedHoldLimit - 1 {
		if err := holds.add(now, cause); !errors.Is(err, cause) || providerRefused(err) {
			t.Fatalf("a lost seat = %v, want only the loss", err)
		}
	}
	// The window has passed for the first ones.
	now = now.Add(refusedHoldWindow)
	if err := holds.add(now, cause); providerRefused(err) {
		t.Fatalf("old refusals still count: %v", err)
	}
	var err error
	for range refusedHoldLimit - 1 {
		err = holds.add(now, cause)
	}
	if !providerRefused(err) || strings.Contains(err.Error(), "seats are no longer selectable") != true {
		t.Fatalf("%d refused holds = %v, want the claims stopped with the last cause", refusedHoldLimit, err)
	}
}

func TestALookInTheWaitingLineLetsOpenSeatPagesGoOn(t *testing.T) {
	host := newBookingAutomationHost(nil, nil)
	pacer := &host.queryPacer
	showtime := func(day int32) *catalogpb.Showtime {
		return catalogpb.Showtime_builder{Identity: catalogpb.ShowtimeIdentity_builder{Cgv: catalogpb.CgvShowtimeIdentity_builder{
			SiteNo: new("0013"), ScreenNo: new("018"), Sequence: new("1"),
			ScheduleDate: commonpb.LocalDate_builder{Year: new(int32(2026)), Month: new(int32(12)), Day: new(day)}.Build(),
		}.Build()}.Build()}.Build()
	}
	open, other := showtime(24), showtime(25)
	parent := &browserfactory.WarmAutomation{}
	host.kept = []*keptSeatPage{{
		adapter: &cgv.Adapter{}, parent: parent, key: cgv.SeatPageKey(open), openedAt: time.Now().Add(-seatPageMaxAge),
	}}
	if !host.canLook(other, false) {
		t.Fatal("without a line every showtime can be looked at")
	}
	err := pacer.run(t.Context(), refreshQueryInterval, func(ctx context.Context) error {
		cgv.NoteSiteQueue(ctx)
		cgv.NoteSiteQueue(ctx)
		if !host.canLook(open, false) || host.canLook(other, false) || !host.canLook(other, true) {
			t.Error("in the line only the open seat page's day and one urgent showtime can be looked at")
		}
		// Blocks forever when the waiting look kept the turn.
		if err := pacer.wait(t.Context()); err != nil {
			t.Error(err)
		}
		if page, outdated := host.takeSeatPage(parent, cgv.SeatPageKey(open), false, time.Now()); page == nil || len(outdated) != 0 {
			t.Error("the open seat page was given up for its age")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !host.canLook(other, false) {
		t.Fatal("the line is over, but looks still wait")
	}
	if err := pacer.wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(pacer.token) != 1 {
		t.Fatal("the turn was given back twice or not at all")
	}
}

func TestOneUrgentLookMayJoinTheWaitingLine(t *testing.T) {
	var pacer bookingQueryPacer
	for queued, want := range []struct{ ordinary, urgent bool }{{true, true}, {false, true}, {false, false}} {
		pacer.inSiteQueue = queued
		if pacer.mayLeaveSeatPage(false) != want.ordinary || pacer.mayLeaveSeatPage(true) != want.urgent {
			t.Fatalf("with %d in line: ordinary %t, urgent %t", queued, pacer.mayLeaveSeatPage(false), pacer.mayLeaveSeatPage(true))
		}
	}
	pacer.addSiteQueue(-2)
	if now := time.Now(); !pacer.siteBusy(now) || pacer.siteBusy(now.Add(siteBusyAfterQueue+time.Second)) {
		t.Fatal("a line is expected again only for a while after the last one")
	}
}

func TestALookBehindTheLineKeepsItsTab(t *testing.T) {
	host := newBookingAutomationHost(nil, nil)
	host.queryPacer.inSiteQueue = 1
	automation := &bookingTabAutomation{Adapter: &cgv.Adapter{}, host: host}
	task := observationpb.SeatAvailabilityTask_builder{Showtime: catalogpb.Showtime_builder{
		Identity: catalogpb.ShowtimeIdentity_builder{Cgv: catalogpb.CgvShowtimeIdentity_builder{
			SiteNo: new("0013"), ScreenNo: new("018"), Sequence: new("1"),
			ScheduleDate: commonpb.LocalDate_builder{Year: new(int32(2026)), Month: new(int32(12)), Day: new(int32(24))}.Build(),
		}.Build()}.Build(),
	}.Build()}.Build()
	_, err := automation.OpenSeatSelection(t.Context(), task, 3)
	var paused *bookingQueryPausedError
	if !errors.As(err, &paused) || !errors.Is(err, errBehindSiteQueue) || !automation.answered {
		t.Fatalf("error %v, tab kept %t", err, automation.answered)
	}
	if err := host.queryPacer.pauseError(); err != nil {
		t.Fatalf("one look behind the line paused all: %v", err)
	}
}
