package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"sync"
	"time"

	"github.com/cineko-org/client/internal/adapters/browserfactory"
	"github.com/cineko-org/client/internal/adapters/cgv"
	"github.com/cineko-org/client/internal/adapters/display"
	"github.com/cineko-org/client/internal/adapters/eventhook"
	localstore "github.com/cineko-org/client/internal/adapters/storage/local"
	"github.com/cineko-org/client/internal/application"
	"github.com/cineko-org/client/internal/booking"
	"github.com/cineko-org/client/internal/interfaces/localserver"
	"github.com/cineko-org/client/internal/interfaces/webui"
	"github.com/cineko-org/client/internal/logging"
	"github.com/cineko-org/client/internal/platform"
	"github.com/cineko-org/probe/v2/networkcapture"
)

const (
	// userRuntimeIdle is how long a person's runtime outlives their last
	// request once nothing else needs it.
	userRuntimeIdle = 10 * time.Minute
	// userRuntimeReap is how often idle runtimes are looked for.
	userRuntimeReap = time.Minute
	// dataChangedEvent tells a person's pages to read their state again.
	dataChangedEvent = "data:changed"
	// catalogChangedEvent tells every page that the shared catalog changed.
	// The scanner changes it every few seconds, so pages read it at their
	// own pace instead of on each change.
	catalogChangedEvent = "catalog:changed"
)

// sharedRuntime is what every person's runtime uses alike: the one store,
// browser factory, and scanner, the global limits, and the shared reports.
type sharedRuntime struct {
	store    *localstore.Store
	browsers *browserfactory.Factory
	probe    *embeddedProbe
	summary  *monitoringSummary
	changes  *localserver.Changes
	// displays runs each person's virtual display; nil when booking
	// browsers open on the screen of the process.
	displays *display.Supervisor
	// tabs bounds everyone's showtime tabs together.
	tabs        *bookingTabBudget
	tabsPerUser int
	// loads counts everyone's loads of CGV's site together.
	loads   *siteLoadBudget
	config  localserver.Config
	dataDir string

	networkCapture *networkcapture.Store
	logJournal     interface{ Clear() error }
	openings       *application.ShowtimeOpenings
}

// userRuntimes holds the runtime of every person who uses Cineko now. A
// runtime starts on a person's first request, or at startup for a person
// with an active monitor, and ends when it has been idle for a while.
type userRuntimes struct {
	shared sharedRuntime
	ctx    context.Context
	now    func() time.Time

	mu       sync.Mutex
	closed   bool
	runtimes map[string]*userRuntime

	changedMu      sync.Mutex
	changedOwners  map[string]struct{}
	changedSignal  chan struct{}
	scheduleSignal chan struct{}
}

// userRuntime is everything personal of one signed-in person: their view of
// the store, their notification targets, their CGV account check, booking
// browser, seat holds, monitors, and remote view.
type userRuntime struct {
	userID string
	ctx    context.Context
	cancel context.CancelFunc
	ready  chan struct{}
	err    error

	store    *localstore.UserStore
	server   *webui.Server
	handler  http.Handler
	app      *DesktopApp
	hooks    *eventhook.Dispatcher
	warmPool *booking.Pool
	host     *bookingAutomationHost
	display  *display.Display
	viewers  *localserver.Viewers
	// scheduleChanged wakes this person's monitor worker when the scanner
	// saw new schedules.
	scheduleChanged chan struct{}

	usedMu   sync.Mutex
	lastUsed time.Time
}

func newUserRuntimes(ctx context.Context, shared sharedRuntime) *userRuntimes {
	runtimes := &userRuntimes{
		shared: shared, ctx: ctx, now: time.Now,
		runtimes:       make(map[string]*userRuntime),
		changedOwners:  make(map[string]struct{}),
		changedSignal:  make(chan struct{}, 1),
		scheduleSignal: make(chan struct{}, 1),
	}
	// The store calls back while it holds its lock, so the change is only
	// noted here and passed on by dispatchChanges.
	shared.store.OnChange(runtimes.noteChange)
	go runtimes.dispatchChanges()
	go runtimes.reapIdle()
	return runtimes
}

// Session implements localserver.Sessions.
func (runtimes *userRuntimes) Session(_ context.Context, identity localserver.Identity) (localserver.Session, error) {
	runtime, err := runtimes.get(identity.ID)
	if err != nil {
		return nil, err
	}
	runtime.touch(runtimes.now())
	return runtime, nil
}

// get returns userID's runtime, starting it when there is none.
func (runtimes *userRuntimes) get(userID string) (*userRuntime, error) {
	if userID == "" || userID == localstore.LegacyUserID {
		return nil, errors.New("the person is unknown")
	}
	runtimes.mu.Lock()
	if runtimes.closed {
		runtimes.mu.Unlock()
		return nil, errors.New("the server is shutting down")
	}
	runtime := runtimes.runtimes[userID]
	if runtime == nil {
		runtime = &userRuntime{userID: userID, ready: make(chan struct{}), lastUsed: runtimes.now()}
		runtimes.runtimes[userID] = runtime
		runtimes.mu.Unlock()
		// Starting writes to the store, whose change listener must not
		// wait for this lock, so it runs outside of it.
		runtime.err = runtimes.start(runtime)
		close(runtime.ready)
		if runtime.err != nil {
			runtimes.mu.Lock()
			if runtimes.runtimes[userID] == runtime {
				delete(runtimes.runtimes, userID)
			}
			runtimes.mu.Unlock()
		}
	} else {
		runtimes.mu.Unlock()
	}
	<-runtime.ready
	if runtime.err != nil {
		return nil, runtime.err
	}
	return runtime, nil
}

func (runtimes *userRuntimes) start(runtime *userRuntime) error {
	shared := runtimes.shared
	userID := runtime.userID
	runtime.ctx, runtime.cancel = context.WithCancel(runtimes.ctx)
	runtime.store = shared.store.ForUser(userID)
	runtime.scheduleChanged = make(chan struct{}, 1)
	var screen browserfactory.Display
	if shared.displays != nil {
		runtime.display = shared.displays.For(userID)
		screen = runtime.display
	}
	warmPool, err := newWarmBookingPool(runtime.ctx, shared.browsers, userID, screen)
	if err != nil {
		runtime.cancel()
		return err
	}
	runtime.warmPool = warmPool
	runtime.host = newBookingAutomationHost(warmPool, shared.probe)
	runtime.host.loads = shared.loads
	runtime.hooks = eventhook.New(nil)
	server, err := webui.New(webui.Dependencies{
		ScannerStatus: shared.probe.ScanStatus,
		Repository:    runtime.store,
		Factory:       newAutomationFactory(shared.browsers, runtime.host, shared.probe, userID, screen),
		IDs:           platform.IDGenerator{}, Clock: platform.Clock{}, Waiter: platform.Waiter{}, Events: runtime.hooks,
		UserID: userID, PosterCacheDir: filepath.Join(shared.dataDir, "posters"),
		OpeningReport:     shared.openings.Report,
		SetSurveyTheaters: surveyTheaterSetter(shared.openings, shared.store),
		LogPath:           filepath.Join(shared.dataDir, "client.log"),
		NetworkCaptureDir: shared.networkCapture.Root(),
		NetworkStatistics: shared.networkCapture.SessionStatistics,
		ClearLogs: func(context.Context) error {
			if err := shared.networkCapture.Clear(); err != nil {
				return err
			}
			return shared.logJournal.Clear()
		},
		BookingDemandChanged:     runtime.host.SetDemand,
		BookingCapacityAvailable: runtime.host.CanAccept,
		MonitoringChanged:        shared.probe.CancelMonitorScan,
		MonitoringBlockReason: func() string {
			return providerMonitoringBlockReason(shared.networkCapture)
		},
	})
	if err != nil {
		runtime.close()
		return err
	}
	runtime.server = server
	runtime.handler = server.ServerHandler()
	server.SetRemoteLinks(shared.config.AppLink(), shared.config.PaymentLink())
	warmPool.SetReadyNotifier(server.NotifyBookingCapacityChanged)
	warmPool.SetStartupFailureNotifier(func(err error) {
		server.NotifyBookingPreparationFailed(err, errors.Is(err, cgv.ErrAuthenticationRequired) || errors.Is(err, cgv.ErrAuthenticationUnverified))
	})
	runtime.hooks.SetFailureHandler(func(failure eventhook.Failure) {
		server.RecordLocalSystemEvent(desktopErrorEvent(
			userID, "hook.delivery_failed",
			fmt.Sprintf("%s 알림을 보내지 못했습니다. 외부 알림 설정을 확인하세요.", failure.Target.GetName()),
		))
	})
	runtime.viewers = localserver.NewViewers(func(ctx context.Context) (time.Duration, error) {
		name := ""
		if runtime.display != nil {
			name = runtime.display.Name()
		}
		return localserver.DisplayIdle(ctx, name)
	})
	if runtime.display != nil {
		server.SetPaymentAttendance(runtime.viewers.UsedSince)
		screenSize := shared.config.ScreenSize
		runtime.viewers.WhenFittingViewersLeft(func() {
			restoreDisplaySize(runtime.ctx, runtime.display.Name(), screenSize)
		})
	}
	runtime.app = newDesktopApp(server, runtime.store, runtime.hooks)
	runtime.app.setUserID(userID)
	runtime.app.monitor = &desktopMonitorWorker{
		store: runtime.store, server: server, scheduleChanged: runtime.scheduleChanged,
		summary: shared.summary, hold: runtime.host.Hold, canLook: runtime.host.canLook, siteQueued: runtime.host.siteQueued,
		tabs: shared.tabs, tabLimit: shared.tabsPerUser,
	}
	runtime.app.startup(runtime.ctx, func(name string, _ ...any) { shared.changes.Emit(userID, name) }, func() {
		go runtimes.stop(runtime, "monitor_failed")
	})
	logging.Info(runtime.ctx, "Person's runtime started", "event", "client.user_runtime.started",
		"user_hash", userHash(userID))
	return nil
}

// startActive starts the runtime of every person with an active monitor,
// so that their account is checked and their monitors run although nobody
// has opened a page yet.
func (runtimes *userRuntimes) startActive(ctx context.Context) {
	for _, userID := range runtimes.shared.store.ActiveMonitorOwners(ctx) {
		if _, err := runtimes.get(userID); err != nil {
			logging.Warn(ctx, "Person's runtime did not start", "event", "client.user_runtime.start_failed",
				"user_hash", userHash(userID), "error", err.Error())
		}
	}
}

// noteChange is the store's change listener. owner is "" for shared data.
func (runtimes *userRuntimes) noteChange(owner string) {
	runtimes.changedMu.Lock()
	runtimes.changedOwners[owner] = struct{}{}
	runtimes.changedMu.Unlock()
	select {
	case runtimes.changedSignal <- struct{}{}:
	default:
	}
}

// dispatchChanges tells each person's open pages about their own changes
// only, and everyone's about changes of shared data.
func (runtimes *userRuntimes) dispatchChanges() {
	for {
		select {
		case <-runtimes.ctx.Done():
			return
		case <-runtimes.changedSignal:
		}
		runtimes.changedMu.Lock()
		owners := runtimes.changedOwners
		runtimes.changedOwners = make(map[string]struct{})
		runtimes.changedMu.Unlock()
		for owner := range owners {
			event := dataChangedEvent
			if owner == "" {
				event = catalogChangedEvent
			}
			runtimes.shared.changes.Emit(owner, event)
			for _, runtime := range runtimes.live() {
				if owner == "" || runtime.userID == owner {
					runtime.server.NotifyExecutionEvent()
				}
			}
		}
	}
}

// scheduleChanged passes the scanner's news to every person's monitor
// worker.
func (runtimes *userRuntimes) forwardScheduleChanges(source <-chan struct{}) {
	for {
		select {
		case <-runtimes.ctx.Done():
			return
		case <-source:
		}
		for _, runtime := range runtimes.live() {
			select {
			case runtime.scheduleChanged <- struct{}{}:
			default:
			}
		}
	}
}

// live lists the runtimes that have started.
func (runtimes *userRuntimes) live() []*userRuntime {
	runtimes.mu.Lock()
	candidates := make([]*userRuntime, 0, len(runtimes.runtimes))
	for _, runtime := range runtimes.runtimes {
		candidates = append(candidates, runtime)
	}
	runtimes.mu.Unlock()
	result := make([]*userRuntime, 0, len(candidates))
	for _, runtime := range candidates {
		select {
		case <-runtime.ready:
			if runtime.err == nil {
				result = append(result, runtime)
			}
		default:
		}
	}
	return result
}

// recordForEveryone writes one event into the notifications of everyone
// whose runtime runs.
func (runtimes *userRuntimes) recordForEveryone(kind, message string) {
	for _, runtime := range runtimes.live() {
		runtime.server.RecordLocalSystemEvent(desktopErrorEvent(runtime.userID, kind, message))
	}
}

func (runtimes *userRuntimes) reapIdle() {
	ticker := time.NewTicker(userRuntimeReap)
	defer ticker.Stop()
	for {
		select {
		case <-runtimes.ctx.Done():
			return
		case <-ticker.C:
		}
		now := runtimes.now()
		for _, runtime := range runtimes.live() {
			if runtime.idle(runtimes.ctx, now) {
				runtimes.stop(runtime, "idle")
			}
		}
	}
}

// stop ends runtime and forgets it, so that the person's next request
// starts a new one.
func (runtimes *userRuntimes) stop(runtime *userRuntime, reason string) {
	runtimes.mu.Lock()
	if runtimes.runtimes[runtime.userID] != runtime {
		runtimes.mu.Unlock()
		return
	}
	delete(runtimes.runtimes, runtime.userID)
	runtimes.mu.Unlock()
	runtime.close()
	logging.Info(runtimes.ctx, "Person's runtime stopped", "event", "client.user_runtime.stopped",
		"user_hash", userHash(runtime.userID), "reason", reason)
}

// Close ends every runtime.
func (runtimes *userRuntimes) Close() {
	runtimes.mu.Lock()
	runtimes.closed = true
	all := make([]*userRuntime, 0, len(runtimes.runtimes))
	for _, runtime := range runtimes.runtimes {
		all = append(all, runtime)
	}
	runtimes.runtimes = make(map[string]*userRuntime)
	runtimes.mu.Unlock()
	var wait sync.WaitGroup
	for _, runtime := range all {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-runtime.ready
			if runtime.err == nil {
				runtime.close()
			}
		}()
	}
	wait.Wait()
}

func (runtime *userRuntime) touch(now time.Time) {
	runtime.usedMu.Lock()
	if now.After(runtime.lastUsed) {
		runtime.lastUsed = now
	}
	runtime.usedMu.Unlock()
}

// idle reports whether nothing needs the runtime: no request for a while,
// no active monitor, no held seats, no browser task, and nobody at the
// remote view.
func (runtime *userRuntime) idle(ctx context.Context, now time.Time) bool {
	runtime.usedMu.Lock()
	lastUsed := runtime.lastUsed
	runtime.usedMu.Unlock()
	if now.Sub(lastUsed) < userRuntimeIdle {
		return false
	}
	if runtime.server.PaymentSessionCount() > 0 || runtime.server.HasActiveTasks() || runtime.viewers.SeenSince(now) {
		return false
	}
	monitors, err := runtime.store.ListMonitorsByUser(ctx, runtime.userID)
	if err != nil {
		return false
	}
	for _, resource := range monitors {
		if localMonitorActive(resource.GetMonitor()) {
			return false
		}
	}
	return true
}

func (runtime *userRuntime) close() {
	if runtime.cancel != nil {
		runtime.cancel()
	}
	if runtime.host != nil {
		runtime.host.Close()
	}
	if runtime.warmPool != nil {
		if err := runtime.warmPool.Close(); err != nil {
			logging.Warn(context.Background(), "Booking browsers did not close cleanly", "event", "client.user_runtime.pool_closed",
				"user_hash", userHash(runtime.userID), "error", err.Error())
		}
	}
	if runtime.hooks != nil {
		runtime.hooks.Close()
	}
	if runtime.display != nil {
		runtime.display.Stop()
	}
}

// Application implements localserver.Session.
func (runtime *userRuntime) Application() http.Handler { return runtime.handler }

// Hooks implements localserver.Session.
func (runtime *userRuntime) Hooks() localserver.HookBridge { return runtime.app }

// BrowserView implements localserver.Session.
func (runtime *userRuntime) BrowserView(ctx context.Context) (*url.URL, *localserver.Viewers, func(), error) {
	if runtime.display == nil {
		return nil, nil, nil, errors.New("remote browser view is not available")
	}
	target, release, err := runtime.display.View(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	return target, runtime.viewers, release, nil
}

// userHash names a person in the logs without writing down their id.
func userHash(userID string) string {
	digest := sha256.Sum256([]byte("cineko-user\x00" + userID))
	return hex.EncodeToString(digest[:6])
}
