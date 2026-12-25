package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cineko-org/client/internal/application"
	"github.com/cineko-org/client/internal/domain"
	"github.com/cineko-org/client/internal/interfaces/webui"
	"github.com/cineko-org/client/internal/logging"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	commonpb "github.com/cineko-org/contracts/v3/gen/go/cineko/common"
)

const localMonitorTick = time.Second

// bookingBrowserGrace is how long the booking browser may take to become
// ready before waiting for it is reported as a fault.
const bookingBrowserGrace = time.Minute

// Every watched showtime holds one browser tab with a full CGV seat page, so
// a monitor that matches a hundred showtimes cannot have a tab for each. Up
// to the limit each showtime keeps its own tab until it starts; beyond it the
// tabs take turns, one short round per showtime.
//
// CINEKO_BOOKING_TABS bounds the tabs of everyone together and
// CINEKO_BOOKING_TABS_PER_USER the tabs of one person, so that one person's
// monitors cannot take every tab.
const (
	bookingTabLimitEnv        = "CINEKO_BOOKING_TABS"
	bookingTabsPerUserEnv     = "CINEKO_BOOKING_TABS_PER_USER"
	defaultBookingTabLimit    = 8
	defaultBookingTabsPerUser = 2
	maximumBookingTabLimit    = 32
	bookingHoldTabsOfOthers   = "tabs_in_use_by_others"
)

func bookingTabLimit() int {
	return boundedTabSetting(bookingTabLimitEnv, defaultBookingTabLimit)
}

// bookingTabsPerUser is the most tabs one person's monitors hold at once,
// never more than the tabs of everyone together.
func bookingTabsPerUser() int {
	return min(boundedTabSetting(bookingTabsPerUserEnv, defaultBookingTabsPerUser), bookingTabLimit())
}

func boundedTabSetting(name string, fallback int) int {
	value, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name)))
	if err != nil || value < 1 {
		return fallback
	}
	return min(value, maximumBookingTabLimit)
}

// bookingTabBudget counts the showtime tabs open across everyone's
// monitors. A nil budget has no limit.
type bookingTabBudget struct {
	mu    sync.Mutex
	limit int
	used  int
}

func newBookingTabBudget(limit int) *bookingTabBudget {
	return &bookingTabBudget{limit: limit}
}

// tryAcquire takes one tab when one is free.
func (budget *bookingTabBudget) tryAcquire() bool {
	if budget == nil {
		return true
	}
	budget.mu.Lock()
	defer budget.mu.Unlock()
	if budget.limit > 0 && budget.used >= budget.limit {
		return false
	}
	budget.used++
	return true
}

func (budget *bookingTabBudget) release() {
	if budget == nil {
		return
	}
	budget.mu.Lock()
	if budget.used > 0 {
		budget.used--
	}
	budget.mu.Unlock()
}

const (
	localMonitorSignalCancellation = "cancellation_round"
	localMonitorSignalNewSchedule  = "new_schedule"
)

type localMonitorStore interface {
	UserID() string
	GetCatalog(context.Context) (*catalogpb.CatalogIndex, error)
	ListMonitorsByUser(context.Context, string) ([]*clientpb.Resource, error)
	GetMonitor(context.Context, string) (*clientpb.Resource, error)
	GetPreset(context.Context, string) (*clientpb.Resource, error)
}

type localExecutionServer interface {
	CanAcceptExecution() bool
	ExecuteAvailability(context.Context, string, *catalogpb.Showtime, bool) error
	RecordLocalSystemEvent(*clientpb.AppEvent)
}

// rotatingExecutionServer can look at a showtime once without refreshing it.
type rotatingExecutionServer interface {
	ExecuteRotation(context.Context, string, *catalogpb.Showtime) error
}

// desktopMonitorWorker prioritizes newly opened schedules and rotates short
// cancellation-seat rounds across the existing matching showtimes.
type desktopMonitorWorker struct {
	summary         *monitoringSummary
	store           localMonitorStore
	server          localExecutionServer
	scheduleChanged <-chan struct{}
	// hold names why the booking browser cannot take a showtime; nil when
	// the caller cannot tell.
	hold func() string
	// canLook reports whether a look at the showtime can answer now, where
	// newestDates asks for one that an open page cannot answer. siteQueued
	// counts the looks that wait in CGV's line. Nil means no limit and no line.
	canLook    func(showtime *catalogpb.Showtime, urgent, newestDates bool) bool
	siteQueued func() int
	// tabs is shared by everyone's workers; nil means no shared limit.
	tabs *bookingTabBudget
	// tabLimit bounds this worker's own tabs; zero means bookingTabLimit.
	tabLimit int

	// inventories counts the inventories so far, listings the showtimes they
	// had, and monitorSeen the last one each monitor was active in.
	inventories int
	listings    map[string]*showtimeListing
	monitorSeen map[string]int
	// newTargets holds the newly opened showtimes whose seats nobody has read
	// yet, with the time of their discovery.
	newTargets  map[string]time.Time
	lastAttempt map[string]time.Time
	// lastTurn is when each showtime last had its turn in the sweep. Urgent
	// looks leave it alone: they would pull showtimes out of their day's
	// group, and every change of day costs ten times the requests.
	lastTurn  map[string]time.Time
	freeSeats map[string]*freeSeatTrend
}

type localMonitorTarget struct {
	monitorID          string
	showtime           *catalogpb.Showtime
	signal             string
	watchCancellations bool
	// seatCount is the party size the monitor books.
	seatCount int
}

type localMonitorResult struct {
	monitorID  string
	showtimeID string
	signal     string
	err        error
	execution  *localMonitorExecution
}

type localMonitorExecution struct {
	target *localMonitorTarget
	cancel context.CancelFunc
	// rotating marks one short round that hands its tab to the next target.
	rotating bool
	// urgent marks a showtime that just opened or freed seats.
	urgent bool
	// freed and grewAt say what made the showtime urgent.
	freed  int
	grewAt time.Time
	// missed is the trend's own.
	missed missedGrowth
	// openedAt is when a new schedule was discovered.
	openedAt  time.Time
	startedAt time.Time
}

// holdsTab reports whether the execution keeps its tab until the showtime.
func (execution *localMonitorExecution) holdsTab() bool {
	return execution.target.watchCancellations && !execution.rotating
}

type localMonitorInventory struct {
	activeMonitorIDs []string
	// unresolved names the active monitors whose preset could not be read.
	unresolved map[string]bool
	targets    []*localMonitorTarget
	// listed holds every showtime of the catalog, whether a monitor matches
	// it or not.
	listed []*catalogpb.Showtime
}

func (worker *desktopMonitorWorker) Run(ctx context.Context) error {
	if worker == nil || worker.store == nil || worker.server == nil {
		return errors.New("local monitor dependencies are incomplete")
	}
	ticker := time.NewTicker(localMonitorTick)
	defer ticker.Stop()
	var executionChanged <-chan struct{}
	if notifier, ok := worker.server.(interface{ ExecutionAvailable() <-chan struct{} }); ok {
		executionChanged = notifier.ExecutionAvailable()
	}
	runtime := &localMonitorRuntime{
		worker:   worker,
		active:   make(map[string]*localMonitorExecution),
		done:     make(chan localMonitorResult, 256),
		capacity: worker.ownTabLimit(),
	}
	for {
		select {
		case <-ctx.Done():
			runtime.cancelAll()
			return nil
		case result := <-runtime.done:
			// The next showtime follows at once: a look on an open page
			// is shorter than the tick.
			runtime.handleResult(ctx, result)
		case <-ticker.C:
		case <-worker.scheduleChanged:
		case <-executionChanged:
		}
		runtime.refresh(ctx)
	}
}

func (worker *desktopMonitorWorker) ownTabLimit() int {
	if worker.tabLimit > 0 {
		return worker.tabLimit
	}
	return bookingTabLimit()
}

type localMonitorRuntime struct {
	worker *desktopMonitorWorker
	active map[string]*localMonitorExecution
	done   chan localMonitorResult
	// waitReason is why showtimes are waiting for a tab, "" when none is.
	waitReason   string
	waitSince    time.Time
	waitReported bool
	retries      map[string]localMonitorRetry
	// closedDateAsked is when a closed date was last asked for.
	closedDateAsked time.Time
	// capacity is the most tabs open at once; zero means no limit.
	capacity int
}

func (runtime *localMonitorRuntime) cancelAll() {
	for key, execution := range runtime.active {
		runtime.cancelExecution(key, execution, "monitor_stopped_or_other_tab_won")
	}
}

func (runtime *localMonitorRuntime) handleResult(ctx context.Context, result localMonitorResult) {
	key := result.monitorID + "\x00" + result.showtimeID
	if runtime.active[key] != result.execution {
		return
	}
	result.execution.cancel()
	delete(runtime.active, key)
	if result.signal == localMonitorSignalNewSchedule && seatsAnswered(result.err) {
		// The date takes bookings, so its other openings wait no longer.
		runtime.datesOpened(result.execution.target)
	}
	if result.err == nil {
		delete(runtime.retries, key)
		logging.Info(ctx, "monitor.execution.completed",
			"event", "monitor.execution.completed", "scenario", "booking_monitoring",
			"operation", "watch_showtime_tab", "outcome", "succeeded",
			"monitor_id", result.monitorID, "showtime_id", result.showtimeID, "signal_kind", result.signal)
		runtime.cancelAll()
		return
	}
	switch {
	case errors.Is(result.err, context.Canceled):
		logMonitorCancellation(result.execution.target, "execution_context_canceled")
		runtime.worker.restoreSignals(result.execution)
		retry := runtime.retries[key]
		retry.after, retry.since = time.Now().Add(canceledLookRetry), result.execution.startedAt
		runtime.setRetry(key, retry)
	case runtime.recordSharedQueryPause(key, result):
	case errors.Is(result.err, application.ErrSeatsContested):
		logLocalMonitorFailure(ctx, result)
		runtime.lookAgain(ctx, key, result)
	default:
		logLocalMonitorFailure(ctx, result)
		if roundEndedWithoutRetry(result) {
			delete(runtime.retries, key)
			return
		}
		runtime.backOff(ctx, key, result)
	}
}

// seatsAnswered reports whether a look came as far as the seats.
func seatsAnswered(err error) bool {
	return err == nil || errors.Is(err, application.ErrSeatUnavailable) && !errors.Is(err, application.ErrBookingNotOpen)
}

// roundEndedWithoutRetry reports whether a round that found no seats is
// simply over. A rotating round goes back in line and is opened again when its
// turn comes, except for a closed showtime, which keeps its backoff so it does
// not cost a tab every turn. Without cancellation watching a round is one-shot
// once CGV takes bookings for the showtime.
func roundEndedWithoutRetry(result localMonitorResult) bool {
	return seatsAnswered(result.err) && (result.execution.rotating || !result.execution.target.watchCancellations)
}

func (runtime *localMonitorRuntime) recordSharedQueryPause(key string, result localMonitorResult) bool {
	var paused *bookingQueryPausedError
	if !errors.As(result.err, &paused) {
		return false
	}
	retry := runtime.retries[key]
	retry.after, retry.since = paused.after, result.execution.startedAt
	runtime.setRetry(key, retry)
	runtime.worker.restoreSignals(result.execution)
	return true // The shared failure is already logged once by the query gate.
}

func logLocalMonitorFailure(ctx context.Context, result localMonitorResult) {
	if errors.Is(result.err, application.ErrSeatUnavailable) || errors.Is(result.err, application.ErrBookingNotOpen) ||
		errors.Is(result.err, application.ErrSeatsContested) {
		logging.Info(ctx, "monitor.execution.completed",
			"event", "monitor.execution.completed", "scenario", "booking_monitoring",
			"operation", "watch_showtime_tab", "outcome", "unavailable",
			"monitor_id", result.monitorID, "showtime_id", result.showtimeID,
			"signal_kind", result.signal, "error", fmt.Sprintf("%+v", result.err))
		return
	}
	logging.ErrorUnexpected(ctx, "monitor.execution.failed", "booking_monitoring", "watch_showtime_tab",
		"seat selection reaches payment or reports an unavailable round", "execution failed unexpectedly", result.err,
		"monitor_id", result.monitorID, "showtime_id", result.showtimeID, "signal_kind", result.signal)
}

func (runtime *localMonitorRuntime) refresh(ctx context.Context) {
	inventory, err := runtime.worker.inventory(ctx)
	if err != nil {
		logging.ErrorUnexpected(ctx, "monitor.target.failed", "booking_monitoring", "select_monitor_target",
			"active monitors resolve against the local catalog", "target selection failed", err)
		return
	}
	now := time.Now()
	runtime.worker.observeInventory(ctx, inventory, now)
	runtime.worker.keepFreedSeats(now)
	runtime.removeStaleExecutions(inventory.targets)
	runtime.startExecutions(ctx, inventory.targets)
}

func (runtime *localMonitorRuntime) removeStaleExecutions(targets []*localMonitorTarget) {
	desired := make(map[string]*localMonitorTarget, len(targets))
	for _, target := range targets {
		if key := localMonitorTargetKey(target); key != "" {
			desired[key] = target
		}
	}
	for key, execution := range runtime.active {
		target, keep := desired[key]
		if keep && (target.watchCancellations || !execution.target.watchCancellations) {
			continue
		}
		runtime.cancelExecution(key, execution, "target_removed")
	}
}

func (runtime *localMonitorRuntime) startExecutions(ctx context.Context, targets []*localMonitorTarget) {
	candidates := runtime.startable(targets)
	rotating := runtime.capacity > 0 && len(runtime.active)+len(candidates) > runtime.capacity
	if rotating {
		// Tabs opened to stay would take the queries of all others.
		for runtime.releaseHeldTab() {
			continue
		}
	}
	candidates = runtime.lookable(candidates)
	capacity := runtime.openTabs()
	waiting, reason := false, ""
	for len(candidates) > 0 {
		if !runtime.worker.server.CanAcceptExecution() {
			waiting = true
			break
		}
		index, urgent := runtime.nextCandidate(candidates, rotating)
		if index < 0 || capacity > 0 && len(runtime.active) >= capacity || rotating && !urgent && runtime.sweepFull(capacity) {
			break
		}
		if !runtime.worker.tabs.tryAcquire() {
			// Other people's monitors hold every tab. Theirs end by
			// themselves, and so does this wait.
			waiting, reason = true, bookingHoldTabsOfOthers
			break
		}
		target := candidates[index]
		candidates = append(candidates[:index], candidates[index+1:]...)
		runtime.startExecution(ctx, localMonitorTargetKey(target), target, rotating, urgent)
	}
	runtime.noteWait(ctx, waiting, len(targets), reason)
}

// noteWait records why showtimes are waiting for a tab. The browser warming
// up, an open payment window and a query pause are ordinary holds and are
// logged as such; a browser that is still not ready after bookingBrowserGrace
// is reported once as a fault.
func (runtime *localMonitorRuntime) noteWait(ctx context.Context, waiting bool, targetCount int, named ...string) {
	now := time.Now()
	if !waiting {
		if runtime.waitReason != "" {
			logging.Info(ctx, "monitor.execution.waiting.ended", "event", "monitor.execution.waiting.ended",
				"scenario", "booking_monitoring", "operation", "wait_for_booking_browser", "outcome", "no_waiting_targets",
				"reason", runtime.waitReason, "waited_ms", now.Sub(runtime.waitSince).Milliseconds())
		}
		runtime.waitReason, runtime.waitReported = "", false
		return
	}
	reason := bookingHoldBrowser
	if len(named) > 0 && named[0] != "" {
		reason = named[0]
	} else if runtime.worker.hold != nil {
		if named := runtime.worker.hold(); named != "" {
			reason = named
		}
	}
	if reason != runtime.waitReason {
		runtime.waitReason, runtime.waitSince, runtime.waitReported = reason, now, false
		logging.Info(ctx, "monitor.execution.waiting.started", "event", "monitor.execution.waiting.started",
			"scenario", "booking_monitoring", "operation", "wait_for_booking_browser", "outcome", "waiting",
			"reason", reason, "target_count", targetCount)
	}
	if reason == bookingHoldBrowser && !runtime.waitReported && now.Sub(runtime.waitSince) >= bookingBrowserGrace {
		runtime.waitReported = true
		logging.WarnUnexpected(ctx, "monitor.execution.waiting", "booking_monitoring", "wait_for_booking_browser",
			"booking browser ready within one minute", "booking browser is still not ready; seat selection has not started",
			"target_count", targetCount, "waited_ms", now.Sub(runtime.waitSince).Milliseconds())
	}
}

// execute runs one execution. A cancellation watch that is taking turns looks
// once; one that has its own tab stays on it until the showtime.
func (runtime *localMonitorRuntime) execute(ctx context.Context, execution *localMonitorExecution) error {
	target := execution.target
	if execution.urgent {
		ctx = webui.WithUrgentLook(ctx)
	}
	if rotation, ok := runtime.worker.server.(rotatingExecutionServer); ok && execution.rotating && target.watchCancellations {
		return rotation.ExecuteRotation(ctx, target.monitorID, target.showtime)
	}
	return runtime.worker.server.ExecuteAvailability(ctx, target.monitorID, target.showtime, execution.holdsTab())
}

// startable lists the targets that could be opened now.
func (runtime *localMonitorRuntime) startable(targets []*localMonitorTarget) []*localMonitorTarget {
	candidates := make([]*localMonitorTarget, 0, len(targets))
	now := time.Now()
	for _, target := range targets {
		key := localMonitorTargetKey(target)
		if key == "" || runtime.active[key] != nil || !localMonitorTargetRunnable(target) {
			continue
		}
		if runtime.waits(target, now) {
			continue
		}
		candidates = append(candidates, target)
	}
	return candidates
}

// lookable leaves out the showtimes that would only wait for their turn, stand
// in CGV's line behind another look, or load the site too often. They stay
// candidates for the next time.
func (runtime *localMonitorRuntime) lookable(candidates []*localMonitorTarget) []*localMonitorTarget {
	worker := runtime.worker
	if worker.canLook == nil {
		return candidates
	}
	now := time.Now()
	return slices.DeleteFunc(candidates, func(target *localMonitorTarget) bool {
		reason := runtime.reason(target, now)
		return !worker.canLook(target.showtime, reason.urgent(), reason == lookClosedDate)
	})
}

// openTabs returns how many tabs may be open. A tab in CGV's line asks for
// nothing, so the seat pages that still answer get one in its place.
func (runtime *localMonitorRuntime) openTabs() int {
	if runtime.capacity > 0 && runtime.worker.siteQueued != nil && runtime.worker.siteQueued() > 0 {
		return runtime.capacity + 1
	}
	return runtime.capacity
}

// releaseHeldTab ends the longest-running tab that was opened to stay on one
// showtime, so that waiting targets get a turn once there are more targets
// than tabs. Rounds that are already rotating end on their own.
func (runtime *localMonitorRuntime) releaseHeldTab() bool {
	var oldestKey string
	for key, execution := range runtime.active {
		if !execution.holdsTab() {
			continue
		}
		if oldestKey == "" || execution.startedAt.Before(runtime.active[oldestKey].startedAt) {
			oldestKey = key
		}
	}
	if oldestKey == "" {
		return false
	}
	execution := runtime.active[oldestKey]
	runtime.worker.markAttempt(execution.target, time.Now())
	runtime.worker.lastTurn[oldestKey] = time.Now()
	runtime.cancelExecution(oldestKey, execution, "tab_released_for_rotation")
	return true
}

// sweepFull reports whether the showtimes that merely take their turn use all
// the tabs they may. One tab stays free of them, so that a showtime that just
// freed seats is opened at once instead of after the looks already under way.
func (runtime *localMonitorRuntime) sweepFull(capacity int) bool {
	if capacity <= 1 {
		return false
	}
	sweeping := 0
	for _, execution := range runtime.active {
		if !execution.urgent {
			sweeping++
		}
	}
	return sweeping >= capacity-1
}

// nextCandidate picks the target to open next and reports whether it is
// urgent, in the order of lookReason. The sweep follows the last turns, which
// keeps the showtimes of one day together: they share a seat page, and
// changing the day costs a longer way. It returns -1 when none is due.
func (runtime *localMonitorRuntime) nextCandidate(candidates []*localMonitorTarget, rotating bool) (index int, urgent bool) {
	worker := runtime.worker
	worker.ensureTargetState()
	now := time.Now()
	for reason := lookOpening; reason <= lookSweep; reason++ {
		include := func(target *localMonitorTarget) bool { return runtime.reason(target, now) == reason }
		index := -1
		switch reason {
		case lookOpening:
			index = mostFreeSeats(candidates, include)
		case lookFreed:
			index = worker.mostFreedSeats(candidates, now, include)
		case lookLostRace:
			index = leastRecent(candidates, worker.lastAttempt, include)
		case lookClosedDate:
			index = leastRecent(candidates, worker.lastAttempt, func(target *localMonitorTarget) bool {
				return include(target) && runtime.closedDateDue(target, now)
			})
		case lookMissed:
			index = leastRecent(candidates, worker.lastTurn, include)
		case lookSweep:
			index = leastRecent(candidates, worker.lastTurn, func(target *localMonitorTarget) bool {
				return include(target) && (!rotating || worker.sweepDue(target, now))
			})
		}
		if index >= 0 {
			return index, reason.urgent()
		}
	}
	return -1, false
}

// leastRecent returns the included candidate that seen names the longest ago,
// or -1 when none is included.
func leastRecent(candidates []*localMonitorTarget, seen map[string]time.Time, include func(*localMonitorTarget) bool) int {
	chosen := -1
	for index, candidate := range candidates {
		if !include(candidate) {
			continue
		}
		if chosen < 0 || seenBefore(seen, candidate, candidates[chosen]) {
			chosen = index
		}
	}
	return chosen
}

func seenBefore(seen map[string]time.Time, left, right *localMonitorTarget) bool {
	leftAt, rightAt := seen[localMonitorTargetKey(left)], seen[localMonitorTargetKey(right)]
	if !leftAt.Equal(rightAt) {
		return leftAt.Before(rightAt)
	}
	return localMonitorTargetLess(left, right)
}

func logMonitorCancellation(target *localMonitorTarget, reason string) {
	logging.Info(context.Background(), "monitor.execution.completed", "event", "monitor.execution.completed",
		"scenario", "booking_monitoring", "operation", "watch_showtime_tab", "outcome", "canceled",
		"monitor_id", target.monitorID, "showtime_id", target.showtime.GetId(), "signal_kind", target.signal, "reason", reason)
}

func localMonitorTargetRunnable(target *localMonitorTarget) bool {
	return target.watchCancellations || target.signal == localMonitorSignalNewSchedule
}

func (runtime *localMonitorRuntime) startExecution(
	ctx context.Context,
	key string,
	target *localMonitorTarget,
	rotating, urgent bool,
) {
	started := time.Now()
	executionContext, cancel := context.WithCancel(ctx)
	execution := &localMonitorExecution{target: target, cancel: cancel, rotating: rotating, urgent: urgent, startedAt: started}
	execution.openedAt = started
	if openedAt, opened := runtime.worker.newTargets[key]; opened {
		execution.openedAt = openedAt
		if openedAt.After(runtime.retries[key].since) {
			delete(runtime.retries, key) // from before CGV listed it again
		}
	}
	if runtime.reason(target, started) == lookClosedDate {
		runtime.closedDateAsked = started
	}
	fields := []any{}
	if freed := runtime.worker.freedSeats(target); freed > 0 {
		trend := runtime.worker.freeSeats[key]
		execution.freed, execution.grewAt, execution.missed = freed, trend.grewAt, trend.missed
		fields = append(fields, "freed_ms_ago", started.Sub(trend.grewAt).Milliseconds())
	}
	runtime.worker.markAttempt(target, started)
	if !urgent {
		runtime.worker.lastTurn[key] = started
	}
	runtime.active[key] = execution
	logging.Info(ctx, "monitor.execution.started",
		append([]any{"event", "monitor.execution.started", "scenario", "booking_monitoring",
			"operation", "watch_showtime_tab", "outcome", "started",
			"monitor_id", target.monitorID, "showtime_id", target.showtime.GetId(), "signal_kind", target.signal,
			"active_executions", len(runtime.active), "rotating", rotating, "urgent", urgent, "freed_seats", execution.freed}, fields...)...)
	go func() {
		err := runtime.execute(executionContext, execution)
		runtime.worker.tabs.release()
		result := localMonitorResult{
			monitorID: target.monitorID, showtimeID: target.showtime.GetId(), signal: target.signal,
			err: err, execution: execution,
		}
		select {
		case runtime.done <- result:
		case <-ctx.Done():
		}
	}()
}

func (worker *desktopMonitorWorker) inventory(ctx context.Context) (*localMonitorInventory, error) {
	catalog, err := worker.store.GetCatalog(ctx)
	if err != nil {
		return nil, err
	}
	monitors, err := worker.store.ListMonitorsByUser(ctx, worker.store.UserID())
	if err != nil {
		return nil, err
	}
	now := time.Now()
	location, locationErr := time.LoadLocation("Asia/Seoul")
	if locationErr == nil {
		now = now.In(location)
	}
	inventory := &localMonitorInventory{
		unresolved: make(map[string]bool), targets: make([]*localMonitorTarget, 0), listed: catalog.GetShowtimes(),
	}
	for _, resource := range monitors {
		monitor := resource.GetMonitor()
		if !localMonitorActive(monitor) {
			continue
		}
		inventory.activeMonitorIDs = append(inventory.activeMonitorIDs, monitor.GetId())
		presetResource, err := worker.store.GetPreset(ctx, monitor.GetPresetId())
		inventory.unresolved[monitor.GetId()] = err != nil || presetResource.GetPreset() == nil
		if err != nil {
			logging.ErrorUnexpected(ctx, "monitor.preset.read.failed", "booking_monitoring", "resolve_monitor_preset",
				"active monitor references an existing preset", "preset read failed", err,
				"monitor_id", monitor.GetId(), "preset_id", monitor.GetPresetId())
			continue
		}
		if presetResource.GetPreset() == nil {
			logging.WarnUnexpected(ctx, "monitor.preset.missing", "booking_monitoring", "resolve_monitor_preset",
				"active monitor resource contains a preset", "preset message is absent",
				"monitor_id", monitor.GetId(), "preset_id", monitor.GetPresetId())
			continue
		}
		preset := presetResource.GetPreset()
		for _, showtime := range catalog.GetShowtimes() {
			if localShowtimeMatches(monitor, preset, showtime, now) {
				inventory.targets = append(inventory.targets, &localMonitorTarget{
					monitorID: monitor.GetId(), showtime: showtime, signal: localMonitorSignalCancellation,
					watchCancellations: monitor.GetWatchCancellationSeats(),
					seatCount:          int(monitor.GetSeatCount()),
				})
			}
		}
	}
	sort.Strings(inventory.activeMonitorIDs)
	sort.Slice(inventory.targets, func(i, j int) bool {
		return localMonitorTargetLess(inventory.targets[i], inventory.targets[j])
	})
	return inventory, nil
}

func (worker *desktopMonitorWorker) observeInventory(
	ctx context.Context,
	inventory *localMonitorInventory,
	discoveredAt time.Time,
) []*localMonitorTarget {
	worker.ensureTargetState()
	if inventory == nil {
		return nil
	}
	owner := ""
	if worker.store != nil {
		owner = worker.store.UserID()
	}
	worker.summary.inventoryFor(owner, inventory.activeMonitorIDs, discoveredAt)
	worker.trackFreeSeats(inventory.targets, discoveredAt)
	worker.trackListings(inventory, discoveredAt)
	newTargets := make([]*localMonitorTarget, 0)
	for _, target := range inventory.targets {
		key := localMonitorTargetKey(target)
		if key == "" {
			continue
		}
		if !worker.openedSinceLastSeen(target) {
			if _, newlyOpened := worker.newTargets[key]; newlyOpened {
				target.signal = localMonitorSignalNewSchedule
				newTargets = append(newTargets, target)
			}
			continue
		}
		worker.newTargets[key] = discoveredAt
		worker.summary.discovery(target.monitorID)
		target.signal = localMonitorSignalNewSchedule
		newTargets = append(newTargets, target)
		logging.Info(ctx, "monitor.schedule.discovered",
			"event", "monitor.schedule.discovered", "scenario", "booking_monitoring",
			"operation", "detect_new_schedule", "outcome", "discovered",
			"monitor_id", target.monitorID, "showtime_id", target.showtime.GetId(),
			"starts_at", target.showtime.GetStartsAt().AsTime(), "discovered_at", discoveredAt)
	}
	worker.noteMonitorsSeen(inventory)
	return newTargets
}

func (worker *desktopMonitorWorker) selectTarget(targets []*localMonitorTarget) *localMonitorTarget {
	worker.ensureTargetState()
	candidates := make([]*localMonitorTarget, 0, len(targets))
	for _, target := range targets {
		key := localMonitorTargetKey(target)
		if key == "" {
			continue
		}
		_, newlyOpened := worker.newTargets[key]
		copyTarget := *target
		if newlyOpened {
			copyTarget.signal = localMonitorSignalNewSchedule
		} else {
			copyTarget.signal = localMonitorSignalCancellation
		}
		candidates = append(candidates, &copyTarget)
	}
	if len(candidates) == 0 {
		return nil
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		leftKey, rightKey := localMonitorTargetKey(candidates[i]), localMonitorTargetKey(candidates[j])
		leftNewAt, leftNew := worker.newTargets[leftKey]
		rightNewAt, rightNew := worker.newTargets[rightKey]
		if leftNew != rightNew {
			return leftNew
		}
		if leftNew && !leftNewAt.Equal(rightNewAt) {
			return leftNewAt.Before(rightNewAt)
		}
		leftAttempt, rightAttempt := worker.lastAttempt[leftKey], worker.lastAttempt[rightKey]
		if !leftAttempt.Equal(rightAttempt) {
			if leftAttempt.IsZero() != rightAttempt.IsZero() {
				return leftAttempt.IsZero()
			}
			return leftAttempt.Before(rightAttempt)
		}
		return localMonitorTargetLess(candidates[i], candidates[j])
	})
	return candidates[0]
}

func (worker *desktopMonitorWorker) markAttempt(target *localMonitorTarget, attemptedAt time.Time) {
	worker.ensureTargetState()
	key := localMonitorTargetKey(target)
	if key == "" {
		return
	}
	worker.lastAttempt[key] = attemptedAt
	delete(worker.freeSeats, key)
	delete(worker.newTargets, key)
}

func (worker *desktopMonitorWorker) ensureTargetState() {
	if worker.listings == nil {
		worker.listings = make(map[string]*showtimeListing)
	}
	if worker.monitorSeen == nil {
		worker.monitorSeen = make(map[string]int)
	}
	if worker.newTargets == nil {
		worker.newTargets = make(map[string]time.Time)
	}
	if worker.lastAttempt == nil {
		worker.lastAttempt = make(map[string]time.Time)
	}
	if worker.lastTurn == nil {
		worker.lastTurn = make(map[string]time.Time)
	}
}

func localMonitorTargetKey(target *localMonitorTarget) string {
	if target == nil || target.showtime == nil || target.monitorID == "" || target.showtime.GetId() == "" {
		return ""
	}
	return target.monitorID + "\x00" + target.showtime.GetId()
}

func localMonitorTargetLess(left, right *localMonitorTarget) bool {
	leftTime, rightTime := left.showtime.GetStartsAt().AsTime(), right.showtime.GetStartsAt().AsTime()
	if !leftTime.Equal(rightTime) {
		return leftTime.Before(rightTime)
	}
	return localMonitorTargetKey(left) < localMonitorTargetKey(right)
}

func localMonitorActive(monitor *clientpb.Monitor) bool {
	if monitor == nil || monitor.GetState() == nil {
		return false
	}
	return monitor.GetState().GetPending() != nil || monitor.GetState().GetRunning() != nil
}

func localShowtimeMatches(
	monitor *clientpb.Monitor,
	preset *clientpb.Preset,
	showtime *catalogpb.Showtime,
	now time.Time,
) bool {
	if !localShowtimeIdentityMatches(monitor, preset, showtime) || !showtime.GetStartsAt().AsTime().After(now) {
		return false
	}
	return localMonitorTimeMatches(monitor, showtime.GetStartsAt().AsTime()) &&
		application.ShowtimeFarEnoughAhead(monitor, showtime, now)
}

func localShowtimeIdentityMatches(monitor *clientpb.Monitor, preset *clientpb.Preset, showtime *catalogpb.Showtime) bool {
	if monitor == nil || preset == nil || showtime == nil || showtime.GetMovie() == nil ||
		showtime.GetAuditorium() == nil || showtime.GetStartsAt() == nil {
		return false
	}
	return monitor.GetMovieId() == showtime.GetMovie().GetId() &&
		preset.GetTheaterId() == showtime.GetTheaterId() &&
		preset.GetAuditoriumId() == showtime.GetAuditorium().GetId()
}

// localMonitorTimeMatches applies the monitor's weekdays and hours the way the
// claim checks them again: the end is exclusive, and hours that cross midnight
// belong to the weekday the showtime starts on.
func localMonitorTimeMatches(monitor *clientpb.Monitor, startsAt time.Time) bool {
	weekdays := make([]int, 0, len(monitor.GetTargetWeekdays()))
	for _, weekday := range monitor.GetTargetWeekdays() {
		weekdays = append(weekdays, int(weekday))
	}
	startsAt = startsAt.In(domain.KoreaLocation)
	return domain.ScheduleWindow{
		Weekdays: weekdays, Earliest: localTimeClock(monitor.GetEarliestTime()), Latest: localTimeClock(monitor.GetLatestTime()),
	}.Matches(startsAt.Format(time.DateOnly), startsAt.Format("15:04"))
}

func localTimeClock(value *commonpb.LocalTime) string {
	if value == nil {
		return ""
	}
	return fmt.Sprintf("%02d:%02d", value.GetHour(), value.GetMinute())
}
