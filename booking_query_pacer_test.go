package main

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/adapters/browserfactory"
	"github.com/cineko-org/client/internal/adapters/cgv"
	"github.com/cineko-org/client/internal/application"
	"github.com/cineko-org/client/internal/interfaces/webui"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	commonpb "github.com/cineko-org/contracts/v3/gen/go/cineko/common"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"
)

func (p *bookingQueryPacer) wait(ctx context.Context) error {
	return p.run(ctx, "showtime", refreshQueryInterval, func(context.Context) error { return nil })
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
	for _, cause := range []error{cgv.ErrAuthenticationRequired, cgv.ErrCaptchaRequired, cgv.ErrProviderAccessBlocked} {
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
					err := pacer.run(t.Context(), "showtime", sweepQueryInterval, func(context.Context) error { calls.Add(1); return cause })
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
			if err := pacer.run(t.Context(), "showtime", sweepQueryInterval, func(context.Context) error { calls.Add(1); return cause }); !errors.Is(err, cause) {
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
			if err := pacer.run(t.Context(), "showtime", sweepQueryInterval, func(context.Context) error { return nil }); err != nil {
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

// testSeatPageShowtime is a showtime whose seat page is that of the day.
func testSeatPageShowtime(day int32) *catalogpb.Showtime {
	return catalogpb.Showtime_builder{Identity: catalogpb.ShowtimeIdentity_builder{Cgv: catalogpb.CgvShowtimeIdentity_builder{
		SiteNo: new("0013"), ScreenNo: new("018"), Sequence: new("1"),
		ScheduleDate: commonpb.LocalDate_builder{Year: new(int32(2026)), Month: new(int32(12)), Day: new(day)}.Build(),
	}.Build()}.Build()}.Build()
}

func TestALookInTheWaitingLineLetsOpenSeatPagesGoOn(t *testing.T) {
	host := newBookingAutomationHost(nil, nil)
	pacer := &host.queryPacer
	open, other := testSeatPageShowtime(24), testSeatPageShowtime(25)
	parent := &browserfactory.WarmAutomation{}
	host.kept = []*keptSeatPage{{
		adapter: &cgv.Adapter{}, parent: parent, key: cgv.SeatPageKey(open), openedAt: time.Now().Add(-seatPageMaxAge),
	}}
	if !host.canLook(other, false, false) {
		t.Fatal("without a line every showtime can be looked at")
	}
	err := pacer.run(t.Context(), "showtime", refreshQueryInterval, func(ctx context.Context) error {
		cgv.NoteSiteQueue(ctx)
		cgv.NoteSiteQueue(ctx)
		if host.canLook(open, false, false) {
			t.Error("a look of the sweep takes a tab long before its turn")
		}
		pacer.next = time.Now()
		if !host.canLook(open, false, false) || host.canLook(other, false, false) || !host.canLook(other, true, false) || host.canLook(open, false, true) {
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
	pacer.next = time.Now()
	if !host.canLook(other, false, false) {
		t.Fatal("the line is over, but looks still wait")
	}
	if err := pacer.wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(pacer.ordinary) != 1 {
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
	task := observationpb.SeatAvailabilityTask_builder{Showtime: testSeatPageShowtime(24)}.Build()
	_, err := automation.OpenSeatSelection(t.Context(), task, 3)
	var paused *bookingQueryPausedError
	if !errors.As(err, &paused) || !errors.Is(err, errBehindSiteQueue) || !automation.answered {
		t.Fatalf("error %v, tab kept %t", err, automation.answered)
	}
	if err := host.queryPacer.pauseError(); err != nil {
		t.Fatalf("one look behind the line paused all: %v", err)
	}
}

func TestOneBrokenShowtimeDoesNotPauseTheOthers(t *testing.T) {
	var pacer bookingQueryPacer
	settle := func(showtimeID string, err error) { pacer.settle(t.Context(), showtimeID, time.Now(), err) }
	broken := cgv.ErrUIContractChanged
	for range 3 {
		settle("one", broken)
	}
	settle("two", nil)
	settle("three", broken)
	if err := pacer.pauseError(); err != nil {
		t.Fatalf("a failure of one showtime at a time paused all: %v", err)
	}
	other := []string{"four", "five"}
	for attempt, want := range []time.Duration{30 * time.Second, time.Minute, brokenPagePauseLimit, brokenPagePauseLimit} {
		settle(other[attempt%2], broken)
		if pacer.pauseError() == nil {
			t.Fatal("two showtimes failed in a row without a pause")
		}
		if remaining := time.Until(pacer.paused.after); remaining > want || remaining < want-time.Second {
			t.Fatalf("pause %d lasts %s, want %s", attempt+1, remaining, want)
		}
	}
	time.Sleep(time.Millisecond)
	settle("four", nil)
	if pacer.pauseError() != nil || pacer.failures != 0 || pacer.brokenShowtime != "" {
		t.Fatal("a look that worked did not end the pause")
	}
}

func TestOneUrgentQueryRunsBesideAnOrdinaryOne(t *testing.T) {
	var pacer bookingQueryPacer
	var running, most atomic.Int32
	finish := make(chan struct{})
	started := make(chan string, 4)
	query := func(name string) func(context.Context) error {
		return func(context.Context) error {
			most.Store(max(most.Load(), running.Add(1)))
			started <- name
			<-finish
			running.Add(-1)
			return nil
		}
	}
	var group sync.WaitGroup
	start := func(ctx context.Context, name string) {
		group.Go(func() {
			if err := pacer.run(ctx, name, time.Millisecond, query(name)); err != nil {
				t.Error(err)
			}
		})
	}
	next := func() string {
		select {
		case name := <-started:
			return name
		case <-time.After(time.Second):
			return ""
		}
	}
	start(t.Context(), "ordinary")
	if got := next(); got != "ordinary" {
		t.Fatalf("started %q first", got)
	}
	urgent := webui.WithUrgentLook(t.Context())
	start(urgent, "urgent")
	if got := next(); got != "urgent" {
		t.Fatal("the urgent query waited for the ordinary one")
	}
	start(urgent, "urgent")
	start(t.Context(), "ordinary")
	select {
	case name := <-started:
		t.Fatalf("a third query (%s) runs", name)
	case <-time.After(50 * time.Millisecond):
	}
	close(finish)
	group.Wait()
	if most.Load() != 2 {
		t.Fatalf("%d queries ran at once, want 2", most.Load())
	}
}

func TestBookingAQueryNeverShortensTheInterval(t *testing.T) {
	now := time.Now()
	pacer := bookingQueryPacer{next: now.Add(sweepQueryInterval)}
	if got := pacer.book(true, refreshQueryInterval, now); got > 0 {
		t.Fatalf("the urgent query waits %s", got)
	}
	if got := pacer.book(false, sweepQueryInterval, now); got != sweepQueryInterval {
		t.Fatalf("the ordinary query waits %s, want its full interval", got)
	}
	later := now.Add(sweepQueryInterval)
	if first, second := pacer.book(false, sweepQueryInterval, later), pacer.book(false, sweepQueryInterval, later); first > 0 || second != sweepQueryInterval {
		t.Fatalf("two queries asking together wait %s and %s, want one to go", first, second)
	}
}

func TestTheRefreshOfAClaimTakesNoTurn(t *testing.T) {
	host := newBookingAutomationHost(nil, nil)
	automation := &bookingTabAutomation{Adapter: &cgv.Adapter{}, host: host, answered: true, refused: true}
	var refresher application.LiveSeatSelectionRefresher = automation
	next := time.Now().Add(time.Hour)
	host.queryPacer.next = next
	task := observationpb.SeatAvailabilityTask_builder{Showtime: testSeatPageShowtime(24)}.Build()
	// The incomplete task fails before it reaches a page.
	started := time.Now()
	if _, err := refresher.RefreshSeatSelection(application.WithClaimRefresh(t.Context()), task); err == nil || automation.answered || !automation.refused {
		t.Fatalf("error %v, page kept %t, refusal remembered %t", err, automation.answered, automation.refused)
	}
	if waited := time.Since(started); waited > time.Second || !host.queryPacer.next.Equal(next) {
		t.Fatalf("the refresh waited %s and moved the next look by %s", waited, host.queryPacer.next.Sub(next))
	}
	host.queryPacer.settle(t.Context(), "other", time.Now(), cgv.ErrCaptchaRequired)
	if _, err := refresher.RefreshSeatSelection(application.WithClaimRefresh(t.Context()), task); !errors.Is(err, cgv.ErrCaptchaRequired) {
		t.Fatalf("error during a pause = %v", err)
	}
}

func TestOnlyLoadsOfTheSiteAreLimited(t *testing.T) {
	var unlimited *siteLoadBudget
	unlimited.note()
	now := time.Now()
	budget := &siteLoadBudget{loads: []time.Time{now.Add(-siteLoadWindow)}}
	host := newBookingAutomationHost(nil, nil)
	host.loads, host.parent = budget, &browserfactory.WarmAutomation{}
	today, other := testSeatPageShowtime(24), testSeatPageShowtime(25)
	for range siteLoadLimit {
		if !host.canLook(today, false, true) || !unlimited.allows(false, now) {
			t.Fatal("the limit came too early")
		}
		budget.note()
	}
	if len(budget.loads) != siteLoadLimit {
		t.Fatalf("%d loads are remembered, want those of the window", len(budget.loads))
	}
	if host.canLook(today, false, false) || !host.canLook(today, true, false) {
		t.Fatal("past the limit only an urgent look may load the site")
	}
	// Any open page will do now, however old and whatever day it shows.
	page := &keptSeatPage{adapter: &cgv.Adapter{}, parent: host.parent, key: cgv.SeatPageKey(today), openedAt: now.Add(-2 * seatPageMaxAge)}
	host.kept = []*keptSeatPage{page}
	if !host.canLook(other, false, false) || host.canLook(other, false, true) {
		t.Fatal("an open page answers for every day, but not for CGV's newest dates")
	}
	if got, outdated := host.takeSeatPage(host.parent, cgv.SeatPageKey(other), false, time.Now()); got != page || len(outdated) != 0 {
		t.Fatalf("took %v and gave up %d pages", got, len(outdated))
	}
	for range urgentSiteLoadLimit - siteLoadLimit {
		budget.note()
	}
	if host.canLook(today, true, false) {
		t.Fatal("urgent looks load the site without a limit")
	}
}
