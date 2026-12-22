package main

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/application"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
)

// roundServer records each opened showtime and ends the round the way the
// test asks: at once with a result, or only when the tab is taken away.
type roundServer struct {
	mu      sync.Mutex
	opened  []string
	held    []bool
	result  error
	holding bool
}

func (*roundServer) CanAcceptExecution() bool                  { return true }
func (*roundServer) RecordLocalSystemEvent(*clientpb.AppEvent) {}
func (server *roundServer) ExecuteAvailability(
	ctx context.Context, _ string, showtime *catalogpb.Showtime, untilShowtime bool,
) error {
	server.mu.Lock()
	server.opened = append(server.opened, showtime.GetId())
	server.held = append(server.held, untilShowtime)
	server.mu.Unlock()
	if server.holding {
		<-ctx.Done()
		return ctx.Err()
	}
	return server.result
}

// singleLookServer also offers the single look a rotating round asks for.
type singleLookServer struct {
	roundServer
	looks []string
}

func (server *singleLookServer) ExecuteRotation(_ context.Context, _ string, showtime *catalogpb.Showtime) error {
	server.mu.Lock()
	server.looks = append(server.looks, showtime.GetId())
	server.mu.Unlock()
	return server.result
}

func TestRotatingCancellationWatchLooksOnceInsteadOfRefreshing(t *testing.T) {
	server := &singleLookServer{roundServer: roundServer{result: application.ErrSeatUnavailable}}
	runtime := newRotationRuntime(server, 1)
	targets := rotationTargets(3)
	targets[2].watchCancellations = false
	targets[2].signal = localMonitorSignalNewSchedule
	for range 3 {
		runtime.startExecutions(t.Context(), targets)
		runtime.handleResult(t.Context(), <-runtime.done)
		// The next inventory no longer reports an attempted schedule as new.
		targets[2].signal = localMonitorSignalCancellation
	}
	server.mu.Lock()
	defer server.mu.Unlock()
	if len(server.looks) != 2 {
		t.Fatalf("single looks = %v, want the two cancellation watches", server.looks)
	}
	// A newly opened schedule that is not a cancellation watch keeps its
	// short burst of refreshes.
	if len(server.opened) != 1 || server.opened[0] != targets[2].showtime.GetId() || server.held[0] {
		t.Fatalf("opened with refresh = %v held=%v, want only the new schedule and not held", server.opened, server.held)
	}
}

func (server *roundServer) openedShowtimes() []string {
	server.mu.Lock()
	defer server.mu.Unlock()
	return append([]string(nil), server.opened...)
}

func rotationTargets(count int) []*localMonitorTarget {
	targets := make([]*localMonitorTarget, 0, count)
	for index := range count {
		target := testLocalMonitorTarget(fmt.Sprintf("show-%02d", index), time.Now().Add(time.Duration(index+1)*time.Hour))
		target.watchCancellations = true
		target.seatCount = 3
		target.showtime.SetAvailableSeats(40)
		targets = append(targets, target)
	}
	return targets
}

func newRotationRuntime(server localExecutionServer, capacity int) *localMonitorRuntime {
	return &localMonitorRuntime{
		worker: &desktopMonitorWorker{server: server}, capacity: capacity,
		active: map[string]*localMonitorExecution{}, done: make(chan localMonitorResult, 64),
	}
}

func TestMonitorKeepsOneTabPerShowtimeWithinTheTabLimit(t *testing.T) {
	server := &roundServer{holding: true}
	runtime := newRotationRuntime(server, 4)
	targets := rotationTargets(3)
	runtime.startExecutions(t.Context(), targets)
	defer runtime.cancelAll()
	if len(runtime.active) != 3 {
		t.Fatalf("active tabs = %d, want one per showtime", len(runtime.active))
	}
	for _, execution := range runtime.active {
		if execution.rotating {
			t.Fatal("a showtime within the limit was given a short round instead of its own tab")
		}
	}
}

func TestMonitorKeepsOneTabFreeForFreedSeats(t *testing.T) {
	server := &roundServer{holding: true}
	runtime := newRotationRuntime(server, 4)
	targets := rotationTargets(30)
	runtime.worker.trackFreeSeats(targets, time.Now())
	for range 5 {
		runtime.startExecutions(t.Context(), targets)
	}
	defer runtime.cancelAll()
	if len(runtime.active) != 3 {
		t.Fatalf("active tabs = %d, want 3 of the 4 taking turns", len(runtime.active))
	}
	for _, execution := range runtime.active {
		if !execution.rotating || execution.urgent {
			t.Fatalf("rotating = %t, urgent = %t, want a short round in turn", execution.rotating, execution.urgent)
		}
	}
	for _, target := range targets[20:22] {
		target.showtime.SetAvailableSeats(43)
	}
	runtime.worker.trackFreeSeats(targets, time.Now())
	for range 5 {
		runtime.startExecutions(t.Context(), targets)
	}
	if len(runtime.active) != 4 {
		t.Fatalf("active tabs = %d, want the limit of 4", len(runtime.active))
	}
	urgent := 0
	for _, execution := range runtime.active {
		if execution.urgent {
			urgent++
			if execution.freed != 3 {
				t.Fatalf("freed = %d, want 3", execution.freed)
			}
		}
	}
	if urgent != 1 {
		t.Fatalf("urgent tabs = %d, want the reserved one", urgent)
	}
}

func TestMonitorRotatesEveryShowtimeThroughTheTabs(t *testing.T) {
	server := &roundServer{result: application.ErrSeatUnavailable}
	runtime := newRotationRuntime(server, 2)
	targets := rotationTargets(7)
	for range 28 {
		runtime.startExecutions(t.Context(), targets)
		for len(runtime.active) > 0 {
			runtime.handleResult(t.Context(), <-runtime.done)
		}
	}
	rounds := make(map[string]int)
	for _, showtime := range server.openedShowtimes() {
		rounds[showtime]++
	}
	if len(rounds) != len(targets) {
		t.Fatalf("showtimes opened = %d of %d: %v", len(rounds), len(targets), rounds)
	}
	for showtime, count := range rounds {
		if count < 3 || count > 5 {
			t.Fatalf("%s was opened %d times in 28 rounds over 7 showtimes; want an even share: %v", showtime, count, rounds)
		}
	}
	for _, held := range server.held {
		if held {
			t.Fatal("a rotating round asked to stay until the showtime")
		}
	}
	if len(runtime.retries) != 0 {
		t.Fatalf("rounds without seats were given a failure backoff: %v", runtime.retries)
	}
}

func TestMonitorOpensANewScheduleBeforeTheRotation(t *testing.T) {
	server := &roundServer{result: application.ErrSeatUnavailable}
	runtime := newRotationRuntime(server, 1)
	targets := rotationTargets(5)
	targets[3].signal = localMonitorSignalNewSchedule
	runtime.startExecutions(t.Context(), targets)
	runtime.handleResult(t.Context(), <-runtime.done)
	if opened := server.openedShowtimes(); len(opened) != 1 || opened[0] != targets[3].showtime.GetId() {
		t.Fatalf("first opened = %v, want the newly opened schedule %s", opened, targets[3].showtime.GetId())
	}
}

func TestMonitorFreesEveryHeldTabWhenMoreShowtimesAppear(t *testing.T) {
	server := &roundServer{holding: true}
	runtime := newRotationRuntime(server, 3)
	targets := rotationTargets(5)
	runtime.startExecutions(t.Context(), targets[:3])
	if len(runtime.active) != 3 {
		t.Fatalf("active tabs = %d, want 3", len(runtime.active))
	}
	runtime.startExecutions(t.Context(), targets)
	defer runtime.cancelAll()
	if len(runtime.active) != 2 {
		t.Fatalf("active tabs = %d, want 2 of the 3 taking turns", len(runtime.active))
	}
	for _, target := range targets[3:] {
		if execution := runtime.active[localMonitorTargetKey(target)]; execution == nil || !execution.rotating {
			t.Fatalf("%s is still waiting behind tabs that were opened to stay", target.showtime.GetId())
		}
	}
}

func TestClosedShowtimeKeepsItsBackoffDuringRotation(t *testing.T) {
	target := rotationTargets(1)[0]
	execution := &localMonitorExecution{target: target, cancel: func() {}, rotating: true}
	key := localMonitorTargetKey(target)
	runtime := &localMonitorRuntime{
		worker: &desktopMonitorWorker{}, active: map[string]*localMonitorExecution{key: execution},
	}
	runtime.handleResult(t.Context(), localMonitorResult{
		monitorID: target.monitorID, showtimeID: target.showtime.GetId(), execution: execution,
		err: application.ErrBookingNotOpen,
	})
	if remaining := time.Until(runtime.retries[key].after); remaining < 29*time.Second {
		t.Fatalf("closed showtime returns to the rotation after %s; want a backoff", remaining)
	}
}

func TestBookingTabLimitReadsTheEnvironment(t *testing.T) {
	for _, test := range []struct {
		value string
		want  int
	}{
		{"", defaultBookingTabLimit}, {"4", 4}, {" 12 ", 12}, {"0", defaultBookingTabLimit},
		{"-3", defaultBookingTabLimit}, {"many", defaultBookingTabLimit}, {"500", maximumBookingTabLimit},
	} {
		t.Setenv(bookingTabLimitEnv, test.value)
		if got := bookingTabLimit(); got != test.want {
			t.Fatalf("%s=%q gives %d, want %d", bookingTabLimitEnv, test.value, got, test.want)
		}
	}
}

func TestOpenSeatPagesAreSweptWhileATabWaitsInLine(t *testing.T) {
	server := &roundServer{holding: true}
	runtime := newRotationRuntime(server, 2)
	defer runtime.cancelAll()
	targets := rotationTargets(30)
	queued := 0
	runtime.worker.siteQueued = func() int { return queued }
	// Only the last two showtimes are on an open seat page.
	runtime.worker.canLook = func(showtime *catalogpb.Showtime, urgent, _ bool) bool {
		return queued == 0 || urgent && queued == 1 || showtime.GetId() >= "show-28"
	}
	runtime.startExecutions(t.Context(), targets)
	queued = 1 // The look just started ended up in the line.
	runtime.startExecutions(t.Context(), targets)
	runtime.startExecutions(t.Context(), targets)
	if len(runtime.active) != 2 {
		t.Fatalf("active looks = %d, want the queued one and one on an open seat page", len(runtime.active))
	}
	for key, execution := range runtime.active {
		if !execution.rotating {
			t.Fatalf("%s holds its tab, which would close the seat page when the line ends", key)
		}
	}
	// A new schedule may join the line beside the first look.
	targets[10].signal = localMonitorSignalNewSchedule
	runtime.startExecutions(t.Context(), targets)
	if execution := runtime.active[localMonitorTargetKey(targets[10])]; len(runtime.active) != 3 || execution == nil || !execution.urgent {
		t.Fatalf("active looks = %d, the new schedule has to wait", len(runtime.active))
	}
}
