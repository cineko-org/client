package webui

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cineko-org/client/internal/application"
	"github.com/cineko-org/client/internal/logging"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"
	seatmappb "github.com/cineko-org/contracts/v3/gen/go/cineko/seatmap"
	"github.com/cineko-org/probe/v2/networkcapture"
	"google.golang.org/protobuf/proto"
)

//go:embed assets/*
var assets embed.FS

type Repository interface {
	application.TheaterRepository
	application.AuditoriumRepository
	application.SeatMapRepository
	application.CatalogRepository
	application.LiveSeatObservationRepository
	application.PresetRepository
	application.MonitorRepository
	application.ReservationRepository
	application.ExternalOperationRepository
	DeleteReservation(context.Context, string) error
}

type seatMapResolver interface {
	ResolveSeatMap(context.Context, string) (*seatmappb.Resolution, error)
}

type Automation interface {
	application.BookingGateway
	AuthenticateManuallyUntil(context.Context, time.Duration) error
	IsAuthenticated(context.Context) (bool, error)
	Close()
}

type AutomationPurpose string

const (
	AutomationSession      AutomationPurpose = "session"
	AutomationScan         AutomationPurpose = "scan"
	AutomationCancellation AutomationPurpose = "cancellation"
)

type AutomationFactory func(context.Context, bool, AutomationPurpose, string) (Automation, error)

type lifetimeAutomation struct {
	Automation
	cancel context.CancelFunc
	once   sync.Once
}

// refreshingLifetimeAutomation keeps the in-place seat refresh of the tab it
// wraps. Embedding the Automation interface alone would hide that method, and
// the booking worker would then give up after one look instead of watching
// the open seat page.
type refreshingLifetimeAutomation struct {
	*lifetimeAutomation
	refresher application.LiveSeatSelectionRefresher
}

func (automation *refreshingLifetimeAutomation) RefreshSeatSelection(
	ctx context.Context,
	task *observationpb.SeatAvailabilityTask,
) (*seatmappb.LiveSeatObservation, error) {
	return automation.refresher.RefreshSeatSelection(ctx, task)
}

func newLifetimeAutomation(opened Automation, cancel context.CancelFunc) Automation {
	wrapped := &lifetimeAutomation{Automation: opened, cancel: cancel}
	if refresher, ok := opened.(application.LiveSeatSelectionRefresher); ok {
		return &refreshingLifetimeAutomation{lifetimeAutomation: wrapped, refresher: refresher}
	}
	return wrapped
}

func (automation *lifetimeAutomation) Close() {
	automation.once.Do(func() {
		automation.Automation.Close()
		automation.cancel()
	})
}

func (automation *lifetimeAutomation) RetainPayment() error {
	retention, ok := automation.Automation.(paymentRetention)
	if !ok {
		return nil
	}
	return retention.RetainPayment()
}

func (automation *lifetimeAutomation) PaymentFailure() <-chan struct{} {
	notifier, ok := automation.Automation.(paymentFailureNotifier)
	if !ok {
		return nil
	}
	return notifier.PaymentFailure()
}

func (automation *lifetimeAutomation) PaymentPresentationError() error {
	if reporter, ok := automation.Automation.(interface{ PaymentPresentationError() error }); ok {
		return reporter.PaymentPresentationError()
	}
	return nil
}

func (automation *lifetimeAutomation) ExtendHold() bool {
	extender, ok := automation.Automation.(holdExtender)
	return ok && extender.ExtendHold()
}

func (automation *lifetimeAutomation) PaymentEvidence() (paid, lapsed, leftBooking bool) {
	evidence := readPaymentEvidence(automation.Automation)
	return evidence.paid, evidence.lapsed, evidence.leftBooking
}

type Dependencies struct {
	ScannerStatus         func() string
	MonitoringBlockReason func() string
	MonitoringChanged     func()
	Repository            Repository
	Factory               AutomationFactory
	IDs                   application.IDGenerator
	Clock                 application.Clock
	Waiter                application.Waiter
	Events                application.EventPublisher
	AccountStateChanged   func(bool)
	UserID                string
	PosterCacheDir        string
	LogPath               string
	NetworkCaptureDir     string
	NetworkStatistics     func() networkcapture.Statistics
	ClearLogs             func(context.Context) error
	// BookingDemandChanged tells the Client runtime whether authenticated
	// active monitors need warm booking capacity.
	BookingDemandChanged func(bool)
	// BookingCapacityAvailable reports whether a ready booking slot exists.
	BookingCapacityAvailable func() bool
	// OpeningReport tells when auditoriums have opened showtimes. Nil
	// serves an empty report.
	OpeningReport func() application.OpeningReport
	// SetSurveyTheaters replaces the theaters read in full for the opening
	// statistics. It fails with application.ErrInvalidSurvey for a list it
	// cannot keep. Nil refuses changes.
	SetSurveyTheaters func(context.Context, []string) error
}

type Server struct {
	scannerStatus            func() string
	monitoringBlockReason    func() string
	monitoringChanged        func()
	monitoringRunning        bool // protected by tasksMu
	repository               Repository
	factory                  AutomationFactory
	ids                      application.IDGenerator
	clock                    application.Clock
	waiter                   application.Waiter
	eventPublisher           application.EventPublisher
	accountStateChanged      func(bool)
	userID                   string
	bookingDemandChanged     func(bool)
	bookingCapacityAvailable func() bool
	posterCache              *posterCache
	logPath                  string
	networkCaptureDir        string
	networkStatistics        func() networkcapture.Statistics
	bookingPreparationError  string // protected by tasksMu
	clearLogs                func(context.Context) error
	openingReport            func() application.OpeningReport
	setSurveyTheaters        func(context.Context, []string) error
	observabilityMu          sync.RWMutex
	observabilityStartedAt   time.Time
	executionReady           chan struct{}

	rootContext context.Context
	allowedHost string
	tasksMu     sync.RWMutex
	tasks       map[string]*clientpb.WebUITaskState
	taskCancels map[string]context.CancelFunc
	accountMu   sync.RWMutex
	account     *clientpb.WebUIAccountState
	// accountSettledAt is when the last check ended, and accountFailures how
	// many checks in a row ended in an error.
	accountSettledAt time.Time // protected by accountMu
	accountFailures  int       // protected by accountMu
	// loginLostAt is when the person was last told to log in again. It is
	// forgotten once a login has held for loginHeldAfter.
	loginLostAt time.Time // protected by accountMu
	// loggedInSince is when the present login was confirmed, zero without one.
	loggedInSince time.Time // protected by accountMu
	// loginDoubtedAt is when a look's report last had the account checked.
	loginDoubtedAt  time.Time // protected by accountMu
	paymentMu       sync.Mutex
	paymentSessions map[string]*paymentSession
	appLink         string // protected by paymentMu
	paymentLink     string // protected by paymentMu
	// paymentAttendance reports whether a person has had the payment window
	// on screen since the given time. Nil when that cannot be known.
	paymentAttendance func(since time.Time) bool // protected by paymentMu
	// unattendedHolds counts, per monitor, the holds in a row that nobody
	// opened the payment window for.
	unattendedHolds map[string]int // protected by paymentMu
}

func New(dependencies Dependencies) (*Server, error) {
	if dependencies.Repository == nil || dependencies.Factory == nil ||
		dependencies.IDs == nil || dependencies.Clock == nil || dependencies.Waiter == nil {
		return nil, errors.New("web UI dependencies are incomplete")
	}
	var posters *posterCache
	if source, ok := dependencies.Repository.(application.MoviePosterRepository); ok && strings.TrimSpace(dependencies.PosterCacheDir) != "" {
		var err error
		posters, err = newPosterCache(dependencies.PosterCacheDir, source)
		if err != nil {
			return nil, err
		}
	}
	return &Server{
		scannerStatus:         dependencies.ScannerStatus,
		monitoringBlockReason: dependencies.MonitoringBlockReason,
		monitoringChanged:     dependencies.MonitoringChanged,
		repository:            dependencies.Repository, factory: dependencies.Factory,
		ids: dependencies.IDs, clock: dependencies.Clock, waiter: dependencies.Waiter,
		eventPublisher: dependencies.Events, accountStateChanged: dependencies.AccountStateChanged,
		userID:                   strings.TrimSpace(dependencies.UserID),
		bookingDemandChanged:     dependencies.BookingDemandChanged,
		bookingCapacityAvailable: dependencies.BookingCapacityAvailable,
		posterCache:              posters,
		logPath:                  strings.TrimSpace(dependencies.LogPath),
		networkCaptureDir:        strings.TrimSpace(dependencies.NetworkCaptureDir),
		networkStatistics:        dependencies.NetworkStatistics,
		clearLogs:                dependencies.ClearLogs,
		openingReport:            dependencies.OpeningReport,
		setSurveyTheaters:        dependencies.SetSurveyTheaters,
		observabilityStartedAt:   dependencies.Clock.Now(),
		executionReady:           make(chan struct{}, 1),
		tasks:                    make(map[string]*clientpb.WebUITaskState), taskCancels: make(map[string]context.CancelFunc),
		paymentSessions: make(map[string]*paymentSession),
	}, nil
}

func ListenLoopback(address string) (net.Listener, string, error) {
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", address)
	if err != nil {
		return nil, "", err
	}
	tcpAddress, ok := listener.Addr().(*net.TCPAddr)
	if !ok || tcpAddress.IP == nil || !tcpAddress.IP.IsLoopback() {
		_ = listener.Close()
		return nil, "", errors.New("cineko UI must listen on a loopback address")
	}
	host := net.JoinHostPort(tcpAddress.IP.String(), fmt.Sprintf("%d", tcpAddress.Port))
	return listener, "http://" + host, nil
}

func (server *Server) Serve(ctx context.Context, listener net.Listener) error {
	server.Start(ctx)
	server.allowedHost = listener.Addr().String()
	httpServer := &http.Server{
		Handler:           server.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	done := make(chan struct{})
	// #nosec G118 -- this shutdown watcher exits on either the server or caller context.
	go func() {
		select {
		case <-ctx.Done():
			shutdownContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = httpServer.Shutdown(shutdownContext)
		case <-done:
		}
	}()
	err := httpServer.Serve(listener)
	close(done)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (server *Server) routes() http.Handler {
	mux := server.apiRoutes()
	assetFS, _ := fs.Sub(assets, "assets")
	mux.Handle("GET /", http.FileServer(http.FS(assetFS)))
	return logging.HTTPMiddleware(server.secure(mux))
}

func (server *Server) apiRoutes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/state", server.state)
	mux.HandleFunc("GET /api/account", server.accountStatus)
	mux.HandleFunc("GET /api/runtime", server.monitoringRuntime)
	mux.HandleFunc("POST /api/auth/open", server.openAuthentication)
	mux.HandleFunc("POST /api/catalog/seat-map", server.resolveAuditoriumSeatMap)
	mux.HandleFunc("GET /api/catalog/seat-map:watch", server.watchAuditoriumSeatMap)
	mux.HandleFunc("GET /api/auditoriums", server.auditoriums)
	mux.HandleFunc("GET /api/seat-map", server.seatMap)
	mux.HandleFunc("GET /api/catalog/posters/{movieId}", server.moviePoster)
	mux.HandleFunc("POST /api/presets", server.createPreset)
	mux.HandleFunc("PUT /api/presets", server.updatePreset)
	mux.HandleFunc("DELETE /api/presets", server.deletePreset)
	mux.HandleFunc("POST /api/monitors", server.createMonitor)
	mux.HandleFunc("PUT /api/monitors", server.updateMonitor)
	mux.HandleFunc("DELETE /api/monitors", server.deleteMonitor)
	mux.HandleFunc("POST /api/monitors/retry", server.retryMonitor)
	mux.HandleFunc("POST /api/monitors/stop", server.stopMonitor)
	mux.HandleFunc("POST /api/reservations/cancel", server.cancelReservation)
	mux.HandleFunc("DELETE /api/reservations", server.deleteReservation)
	mux.HandleFunc("GET /api/events", server.events)
	mux.HandleFunc("POST /api/events", server.createEvent)
	mux.HandleFunc("POST /api/events/read", server.readEvents)
	mux.HandleFunc("DELETE /api/events", server.clearEvents)
	mux.HandleFunc("GET /api/openings", server.openings)
	mux.HandleFunc("PUT /api/openings/survey", server.updateOpeningSurvey)
	mux.HandleFunc("GET /api/logs", server.logs)
	mux.HandleFunc("DELETE /api/logs", server.clearOperationLogs)
	mux.HandleFunc("GET /api/logs/network", server.networkLogs)
	mux.HandleFunc("GET /api/logs/network/{id}", server.networkLog)
	mux.HandleFunc("GET /api/logs/network/{id}/body/{side}", server.networkLogBody)
	mux.HandleFunc("POST /api/logs/client", server.recordClientLog)

	return mux
}

// Start supplies the application lifetime used by asynchronous browser tasks.
func (server *Server) Start(ctx context.Context) {
	server.rootContext = ctx
	if ctx.Done() != nil {
		go func() {
			<-ctx.Done()
			server.closePaymentSessions()
		}()
	}
	now := server.clock.Now()
	if events, ok := server.repository.(appEventRepository); ok {
		if err := events.DeleteAppEventsBefore(ctx, now.AddDate(0, -6, 0)); err != nil {
			server.recordMaintenanceFailure("event-retention", err)
		}
	}
	server.recoverPaymentHolds(ctx)
	server.refreshBookingDemand(ctx)
	// Monitors wait for the account check before booking. A server nobody
	// has opened a page on must still run it, and run it again while the
	// login is not confirmed.
	server.startAccountCheck()
	go server.watchAccount(ctx, accountWatchInterval)
}

// startAccountCheck starts the first account check unless one has started.
func (server *Server) startAccountCheck() {
	server.accountMu.Lock()
	defer server.accountMu.Unlock()
	if server.account != nil {
		return
	}
	server.account = accountStateMessage("checking", "", server.clock.Now())
	go func() { _, _ = server.checkAuthentication() }()
}

// NotifyBookingCapacityChanged wakes the desktop execution worker after a
// warm browser becomes ready or a retained payment session is released.
func (server *Server) NotifyBookingCapacityChanged() {
	if server.CanAcceptExecution() {
		server.tasksMu.Lock()
		_, recovering := server.tasks["booking-browser"]
		delete(server.tasks, "booking-browser")
		server.bookingPreparationError = ""
		server.tasksMu.Unlock()
		if recovering {
			logging.Info(server.lifetimeContext(), "booking.browser.ready", "event", "booking.browser.ready", "scenario", "booking_monitoring", "outcome", "recovered")
		}
	}
	server.signalExecutionAvailable()
}

// NotifyBookingBrowserFailed makes startup failures of the booking browser
// visible without changing the monitor's pending intent or retrying invalid
// credentials.
func (server *Server) NotifyBookingBrowserFailed(err error, authenticationFailure bool) {
	if err == nil {
		return
	}
	server.tasksMu.Lock()
	previous := server.bookingPreparationError
	server.bookingPreparationError = err.Error()
	message := publicErrorMessage(err)
	server.tasks["booking-browser"] = taskStateMessage("booking-browser", "failed", message, server.clock.Now())
	server.tasksMu.Unlock()
	if previous != err.Error() {
		logging.ErrorUnexpected(server.lifetimeContext(), "booking.browser.prepare.failed", "booking_monitoring", "prepare_booking_browser",
			"an authenticated browser ready for seat selection", "booking is waiting for browser preparation", err)
	}
	if authenticationFailure {
		server.accountMu.RLock()
		authenticated := server.account == nil || server.account.GetAuthenticated() != nil
		server.accountMu.RUnlock()
		if authenticated {
			server.setAccountState(false, err)
			server.skipQuickAccountRetry()
		}
	}
	if previous != err.Error() {
		// Persist after the account state changes: this wakes the App's
		// data:changed listener, which must not see stale authenticated=true.
		if authenticationFailure {
			// Monitoring cannot continue until someone signs in again, so
			// this one also goes to the external notification targets.
			server.sendLoginLost()
		} else {
			server.RecordLocalSystemEvent(appErrorEvent(server.userID, "booking.browser.prepare.failed", "예매 브라우저를 준비하지 못했습니다. "+publicErrorMessage(err)))
		}
	}
	server.signalExecutionAvailable()
}

// NotifyExecutionEvent wakes local booking capacity listeners after data changes.
func (server *Server) NotifyExecutionEvent() {
	server.signalExecutionAvailable()
}

// ExecutionAvailable is the local readiness event consumed by desktop execution.
func (server *Server) ExecutionAvailable() <-chan struct{} {
	return server.executionReady
}

// CanAcceptExecution prevents local monitor work while no browser slot is available.
func (server *Server) CanAcceptExecution() bool {
	if server.bookingCapacityAvailable != nil {
		return server.bookingCapacityAvailable()
	}
	server.paymentMu.Lock()
	defer server.paymentMu.Unlock()
	return len(server.paymentSessions) == 0
}

func (server *Server) signalExecutionAvailable() {
	if server.executionReady == nil {
		return
	}
	select {
	case server.executionReady <- struct{}{}:
	default:
	}
}

func (server *Server) refreshBookingDemand(ctx context.Context) {
	if server.bookingDemandChanged == nil {
		return
	}
	server.accountMu.RLock()
	authenticated := server.account != nil && server.account.GetAuthenticated() != nil
	server.accountMu.RUnlock()
	server.bookingDemandChanged(authenticated && server.HasActiveMonitors(ctx))
	server.signalExecutionAvailable()
}

// HasActiveMonitors reports whether the person has a monitor that waits for
// or watches a showtime.
func (server *Server) HasActiveMonitors(ctx context.Context) bool {
	if strings.TrimSpace(server.userID) == "" {
		return false
	}
	monitors, err := server.repository.ListMonitorsByUser(ctx, server.userID)
	if err != nil {
		server.recordMaintenanceFailure("booking-demand", err)
		return false
	}
	return slices.ContainsFunc(monitors, func(resource *clientpb.Resource) bool {
		return !monitorExecutionUnavailable(resource.GetMonitor())
	})
}

func (server *Server) recordMaintenanceFailure(id string, err error) {
	server.tasksMu.Lock()
	server.tasks[id] = taskStateMessage(id, "failed", publicErrorMessage(err), server.clock.Now())
	server.tasksMu.Unlock()
}

// HasActiveTasks protects configuration transfers from replacing records while
// a browser workflow can still write results based on the previous snapshot.
func (server *Server) HasActiveTasks() bool {
	server.tasksMu.RLock()
	defer server.tasksMu.RUnlock()
	for _, state := range server.tasks {
		if state.GetRunning() != nil {
			return true
		}
	}
	return false
}

// ServerHandler serves the API and the embedded UI over plain HTTP. It opens
// no listener and applies no access rule of its own; the caller guards the
// listener it attaches this handler to.
func (server *Server) ServerHandler() http.Handler {
	mux := server.apiRoutes()
	mux.Handle("GET /", http.FileServer(http.FS(Assets())))
	return logging.HTTPMiddleware(SecurityHeaders(mux))
}

func Assets() fs.FS {
	assetFS, _ := fs.Sub(assets, "assets")
	return assetFS
}

func (server *Server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		remoteHost, _, err := net.SplitHostPort(request.RemoteAddr)
		if err != nil || net.ParseIP(remoteHost) == nil || !net.ParseIP(remoteHost).IsLoopback() {
			http.Error(writer, "loopback access only", http.StatusForbidden)
			return
		}
		if request.Host != server.allowedHost {
			http.Error(writer, "invalid host", http.StatusForbidden)
			return
		}
		if request.Method != http.MethodGet && request.Method != http.MethodHead {
			if !sameOrigin(request) || !strings.HasPrefix(request.Header.Get("Content-Type"), "application/json") {
				http.Error(writer, "same-origin JSON request required", http.StatusForbidden)
				return
			}
		}
		SecurityHeaders(next).ServeHTTP(writer, request)
	})
}

func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("X-Content-Type-Options", "nosniff")
		writer.Header().Set("X-Frame-Options", "DENY")
		writer.Header().Set("Referrer-Policy", "no-referrer")
		if strings.HasPrefix(request.URL.Path, "/api/") {
			writer.Header().Set("Cache-Control", "no-store")
		}
		if request.Method == http.MethodGet && (request.URL.Path == "/" || request.URL.Path == "/index.html") {
			styleNonce, err := newStyleNonce()
			if err != nil {
				http.Error(writer, "cannot prepare application", http.StatusInternalServerError)
				return
			}
			writer.Header().Set("Content-Security-Policy", contentSecurityPolicy(styleNonce))
			serveApplicationPage(writer, styleNonce)
			return
		}
		writer.Header().Set("Content-Security-Policy", contentSecurityPolicy(""))
		next.ServeHTTP(writer, request)
	})
}

const styleNoncePlaceholder = "__CINEKO_STYLE_NONCE__"

// newStyleNonce creates the per-document nonce used by Mantine style tags.
func newStyleNonce() (string, error) {
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return "", fmt.Errorf("create style nonce: %w", err)
	}
	return base64.RawStdEncoding.EncodeToString(random), nil
}

// contentSecurityPolicy keeps scripts strict while allowing Mantine style properties.
func contentSecurityPolicy(styleNonce string) string {
	styleSources := "style-src 'self'"
	if styleNonce != "" {
		styleSources += " 'nonce-" + styleNonce + "'"
	}
	return "default-src 'self'; img-src 'self' data:; " + styleSources +
		"; style-src-attr 'unsafe-inline'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'"
}

// serveApplicationPage binds the document CSP nonce to Mantine's generated
// styles.
func serveApplicationPage(writer http.ResponseWriter, styleNonce string) {
	page, err := assets.ReadFile("assets/index.html")
	if err != nil {
		http.Error(writer, "cannot load application", http.StatusInternalServerError)
		return
	}
	placeholder := []byte(styleNoncePlaceholder)
	if !bytes.Contains(page, placeholder) {
		http.Error(writer, "application security metadata is missing", http.StatusInternalServerError)
		return
	}
	page = bytes.ReplaceAll(page, placeholder, []byte(styleNonce))
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(page)
}

func sameOrigin(request *http.Request) bool {
	origin := request.Header.Get("Origin")
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	return err == nil && parsed.Scheme == "http" && parsed.Host == request.Host
}

func (server *Server) state(writer http.ResponseWriter, request *http.Request) {
	// The state is the signed-in person's; a ?user= the page still sends
	// does not choose somebody else.
	userID := server.userID
	ctx := request.Context()
	catalog, err := server.repository.GetCatalog(ctx)
	if err != nil {
		server.writeError(writer, err)
		return
	}
	presets, err := server.repository.ListPresetsByUser(ctx, userID)
	if err != nil {
		server.writeError(writer, err)
		return
	}
	monitors, err := server.repository.ListMonitorsByUser(ctx, userID)
	if err != nil {
		server.writeError(writer, err)
		return
	}
	reservations, err := server.repository.ListReservationsByUser(ctx, userID)
	if err != nil {
		server.writeError(writer, err)
		return
	}
	resources := make([]*clientpb.Resource, 0, len(presets)+len(monitors)+len(reservations))
	resources = append(resources, presets...)
	for _, resource := range monitors {
		monitor := resource.GetMonitor()
		if failed := monitor.GetState().GetFailed(); failed != nil && failed.GetReason() != "" {
			resource = proto.CloneOf(resource)
			failure := resource.GetMonitor().GetState().GetFailed()
			failure.SetReason(publicErrorMessage(errors.New(failure.GetReason())))
		}
		resources = append(resources, resource)
	}
	resources = append(resources, reservations...)
	writeProtoJSON(writer, http.StatusOK, clientpb.WebUIState_builder{
		UserId: &userID, Catalog: catalog, Resources: resources,
	}.Build())
}

func (server *Server) accountStatus(writer http.ResponseWriter, _ *http.Request) {
	server.startAccountCheck()
	server.accountMu.RLock()
	value := server.account
	server.accountMu.RUnlock()
	writeProtoJSON(writer, http.StatusOK, value)
}

func (server *Server) checkAuthentication() (bool, error) {
	server.accountMu.Lock()
	server.account = accountStateMessage("checking", "", server.clock.Now())
	server.accountMu.Unlock()
	authenticated, err := server.readLogin()
	server.setAccountState(authenticated, err)
	return authenticated, err
}

// readLogin asks CGV in a browser of its own whether the account is logged in.
func (server *Server) readLogin() (bool, error) {
	ctx, cancel := context.WithTimeout(server.rootContext, 45*time.Second)
	defer cancel()
	automation, err := server.factory(ctx, true, AutomationSession, "account")
	if err != nil {
		return false, err
	}
	defer automation.Close()
	return automation.IsAuthenticated(ctx)
}

func (server *Server) setAccountState(authenticated bool, err error) {
	message := ""
	status := "unauthenticated"
	switch {
	case err != nil:
		status = "error"
		message = publicErrorMessage(err)
	case authenticated:
		status = "authenticated"
	}
	server.accountMu.Lock()
	now := server.clock.Now()
	server.account = accountStateMessage(status, message, now)
	server.accountSettledAt = now
	if status == "error" {
		server.accountFailures++
	} else {
		server.accountFailures = 0
	}
	switch held := !server.loggedInSince.IsZero(); {
	case status == "authenticated" && !held:
		server.loggedInSince = now
	case status != "authenticated" && held:
		if now.Sub(server.loggedInSince) >= loginHeldAfter {
			server.loginLostAt = time.Time{}
		}
		server.loggedInSince = time.Time{}
	}
	server.accountMu.Unlock()
	if err != nil {
		logging.Error(server.lifetimeContext(), "account.state.changed", "state", status, "authenticated", false, "error", fmt.Sprintf("%+v", err))
	} else {
		logging.Info(server.lifetimeContext(), "account.state.changed", "state", status, "authenticated", authenticated)
	}
	if server.accountStateChanged != nil {
		server.accountStateChanged(authenticated && err == nil)
	}
	server.refreshBookingDemand(server.lifetimeContext())
	server.alertLoginLost(server.lifetimeContext())
}

func (server *Server) lifetimeContext() context.Context {
	if server.rootContext != nil {
		return server.rootContext
	}
	return context.Background()
}

func (server *Server) openAuthentication(writer http.ResponseWriter, _ *http.Request) {
	if !server.beginTask("authentication") {
		server.writeAPIError(writer, nil, http.StatusConflict, "authentication_in_progress", "CGV 로그인 브라우저가 이미 열려 있습니다.", true)
		return
	}
	server.accountMu.Lock()
	server.account = accountStateMessage("checking", "", server.clock.Now())
	server.accountMu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(server.rootContext, 6*time.Minute)
		defer cancel()
		automation, err := server.factory(ctx, false, AutomationSession, "account")
		if err == nil {
			defer automation.Close()
			err = automation.AuthenticateManuallyUntil(ctx, 5*time.Minute)
		}
		if err == nil {
			// Closing a manual window is not proof of login. Verify the saved
			// session in a fresh background browser before enabling booking.
			automation.Close()
			var authenticated bool
			authenticated, err = server.checkAuthentication()
			if err == nil && !authenticated {
				err = errors.New("CGV authentication is required")
			}
		} else {
			server.setAccountState(false, err)
		}
		server.finishTask("authentication", err)
	}()
	writeProtoJSON(writer, http.StatusAccepted, actionStatus(true))
}

func (server *Server) resolveAuditoriumSeatMap(writer http.ResponseWriter, request *http.Request) {
	input := &clientpb.SeatMapRequest{}
	if !decodeProtoJSON(server, writer, request, input) {
		return
	}
	resolver, supportsResolution := server.repository.(seatMapResolver)
	if !supportsResolution {
		server.writeAPIError(writer, request, http.StatusServiceUnavailable, "seat_map_unavailable", "seat-map resolution is unavailable", true)
		return
	}
	auditoriumID := input.GetAuditoriumId()
	resolution, err := resolver.ResolveSeatMap(request.Context(), auditoriumID)
	if err != nil {
		server.writeError(writer, err)
		return
	}
	status := http.StatusOK
	if resolution.GetState() == nil || resolution.GetState().GetIdle() == nil {
		status = http.StatusAccepted
	}
	writeProtoJSON(writer, status, resolution)
}

func (server *Server) auditoriums(writer http.ResponseWriter, request *http.Request) {
	id := strings.TrimSpace(request.URL.Query().Get("theaterId"))
	if id == "" {
		server.writeAPIError(writer, request, http.StatusBadRequest, "invalid_request", "theaterId is required", false)
		return
	}
	auditoriums, err := server.repository.ListAuditoriumsByTheater(request.Context(), id)
	if err != nil {
		server.writeError(writer, err)
		return
	}
	writeProtoJSON(writer, http.StatusOK, clientpb.AuditoriumResponse_builder{Auditoriums: auditoriums}.Build())
}

func (server *Server) seatMap(writer http.ResponseWriter, request *http.Request) {
	id := strings.TrimSpace(request.URL.Query().Get("auditoriumId"))
	if id == "" {
		server.writeAPIError(writer, request, http.StatusBadRequest, "invalid_request", "auditoriumId is required", false)
		return
	}
	value, err := server.repository.GetSeatMap(request.Context(), id)
	if err != nil {
		server.writeError(writer, err)
		return
	}
	writeProtoJSON(writer, http.StatusOK, value)
}

func (server *Server) createPreset(writer http.ResponseWriter, request *http.Request) {
	service := application.NewPresetService(server.repository, server.ids, server.clock)
	server.mutatePreset(writer, request, http.StatusCreated, service.Create)
}

func (server *Server) updatePreset(writer http.ResponseWriter, request *http.Request) {
	service := application.NewPresetService(server.repository, server.ids, server.clock)
	server.mutatePreset(writer, request, http.StatusOK, service.Update)
}

func (server *Server) mutatePreset(
	writer http.ResponseWriter,
	request *http.Request,
	status int,
	mutate func(context.Context, *clientpb.WebUIResourceMutation) (*clientpb.Resource, error),
) {
	input := &clientpb.WebUIResourceMutation{}
	if !decodeProtoJSON(server, writer, request, input) {
		return
	}
	value, err := mutate(request.Context(), input)
	if err != nil {
		server.writeError(writer, err)
		return
	}
	writeProtoJSON(writer, status, value)
}

func (server *Server) deletePreset(writer http.ResponseWriter, request *http.Request) {
	input := &clientpb.WebUIResourceDeletion{}
	if !decodeProtoJSON(server, writer, request, input) {
		return
	}
	err := application.NewPresetService(
		server.repository, server.ids, server.clock,
	).Delete(request.Context(), input.GetUserId(), input.GetId(), input.GetMutation().GetExpectedRevision())
	if err != nil {
		server.writeError(writer, err)
		return
	}
	writeProtoJSON(writer, http.StatusOK, actionStatus(false))
}

// ExecuteAvailability runs the exact showtime selected by the local monitor.
// Schedule discovery is deliberately not repeated in the latency-critical
// authenticated browser path.
func (server *Server) ExecuteAvailability(
	ctx context.Context,
	monitorID string,
	showtime *catalogpb.Showtime,
	watchCancellations bool,
) error {
	return server.executeAvailability(ctx, monitorID, showtime, claimedSeatWatchPolicy(watchCancellations))
}

// ExecuteRotation looks at the showtime once and gives the tab back. The
// local monitor calls it when it has more showtimes to watch than tabs.
func (server *Server) ExecuteRotation(ctx context.Context, monitorID string, showtime *catalogpb.Showtime) error {
	return server.executeAvailability(ctx, monitorID, showtime, application.SingleLookSeatWatchPolicy())
}

func (server *Server) executeAvailability(
	ctx context.Context,
	monitorID string,
	showtime *catalogpb.Showtime,
	watchPolicy application.ClaimedSeatWatchPolicy,
) error {
	if server.hasPaymentSession(monitorID) {
		return nil
	}
	job, err := server.repository.GetMonitor(ctx, monitorID)
	if err != nil {
		return err
	}
	if monitorExecutionUnavailable(job.GetMonitor()) {
		return application.ErrSeatUnavailable
	}
	monitor, preset, theater, auditorium, err := server.claimedBooking(ctx, monitorID)
	if err != nil {
		return err
	}
	browserContext := server.rootContext
	if browserContext == nil {
		browserContext = context.Background()
	}
	browserLifetimeContext, cancelBrowserLifetime := context.WithCancel(
		withBookingLook(browserContext, BookingLook{Showtime: showtime, Urgent: UrgentLook(ctx)}))
	stopBrowserFenceWatch := context.AfterFunc(ctx, cancelBrowserLifetime)
	openedAutomation, err := server.factory(browserLifetimeContext, false, AutomationSession, monitorID)
	if err != nil {
		_ = stopBrowserFenceWatch()
		cancelBrowserLifetime()
		return err
	}
	automation := newLifetimeAutomation(openedAutomation, cancelBrowserLifetime)
	stopAutomationFenceWatch := context.AfterFunc(ctx, automation.Close)
	retained := false
	defer func() {
		if !retained {
			_ = stopBrowserFenceWatch()
			_ = stopAutomationFenceWatch()
			// Closing comes first: an unfinished lifetime is what tells the
			// tab that its look ended normally and the page can be kept.
			automation.Close()
			cancelBrowserLifetime()
		}
	}()
	worker := application.NewBookingWorker(application.BookingWorkerDependencies{
		Monitors: server.repository, Reservations: server.repository,
		Booking: automation, Observations: server.repository,
		IDs: server.ids, Clock: server.clock,
		Waiter:       server.waiter,
		ClaimedWatch: watchPolicy,
	})
	reservation, err := worker.WatchClaimedShowtime(ctx, monitor, preset, theater, auditorium, showtime)
	if !stopBrowserFenceWatch() || !stopAutomationFenceWatch() || ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil && reservation.GetReservation().GetPrepared() != nil {
		retained = server.retainHeldSeats(monitorID, reservation, automation, theater, auditorium, showtime)
	}
	if err == nil && !retained {
		return errors.New("booking finished without a retained payment session")
	}
	return err
}

func monitorExecutionUnavailable(monitor *clientpb.Monitor) bool {
	return monitor == nil || (monitor.GetState().GetPending() == nil && monitor.GetState().GetRunning() == nil)
}

func claimedSeatWatchPolicy(watchCancellations bool) application.ClaimedSeatWatchPolicy {
	if watchCancellations {
		return application.ClaimedSeatWatchPolicy{
			UntilShowtime: true,
			MinInterval:   time.Second,
			MaxInterval:   2 * time.Second,
		}
	}
	return application.ClaimedSeatWatchPolicy{
		Window: 3 * time.Second, RefreshLimit: 2,
		MinInterval: 750 * time.Millisecond, MaxInterval: 1250 * time.Millisecond,
	}
}

func (server *Server) claimedBooking(
	ctx context.Context,
	monitorID string,
) (*clientpb.Resource, *clientpb.Resource, *catalogpb.Theater, *catalogpb.Auditorium, error) {
	job, err := server.repository.GetMonitor(ctx, monitorID)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	monitor := job.GetMonitor()
	if monitor == nil {
		return nil, nil, nil, nil, application.ErrNotFound
	}
	preset, err := server.repository.GetPreset(ctx, monitor.GetPresetId())
	if err != nil {
		return nil, nil, nil, nil, err
	}
	presetMessage := preset.GetPreset()
	if presetMessage == nil {
		return nil, nil, nil, nil, application.ErrNotFound
	}
	theater, err := server.repository.GetTheater(ctx, presetMessage.GetTheaterId())
	if err != nil {
		return nil, nil, nil, nil, err
	}
	auditorium, err := server.repository.GetAuditorium(ctx, presetMessage.GetAuditoriumId())
	if err != nil {
		return nil, nil, nil, nil, err
	}
	return job, preset, theater, auditorium, nil
}

func (server *Server) cancelReservation(writer http.ResponseWriter, request *http.Request) {
	input := &clientpb.WebUIReservationCancellationRequest{}
	if !decodeProtoJSON(server, writer, request, input) {
		return
	}
	reservation := input.GetReservation()
	if !server.bookingIdentified(request.Context(), reservation.GetId()) {
		server.writeAPIError(writer, request, http.StatusConflict, "booking_number_missing",
			"예매 번호를 몰라 Cineko에서 취소할 수 없습니다. CGV 예매 내역에서 취소하세요.", false)
		return
	}
	server.withAutomationKey(writer, request.Context(), !input.GetHeadful(), AutomationCancellation, reservation.GetId(), func(automation Automation) (*clientpb.WebUICancellationResult, error) {
		result, err := application.NewCancellationService(
			server.repository, automation, server.clock, server.repository,
		).Cancel(request.Context(), input)
		if err == nil && input.GetCommit() {
			server.addEvent(appSuccessEvent(reservation.GetUserId(), "reservation.cancelled", "예매 취소가 완료되었습니다."))
		}
		if err != nil {
			return nil, err
		}
		return result, nil
	})
}

func (server *Server) withAutomationKey(
	writer http.ResponseWriter,
	ctx context.Context,
	background bool,
	purpose AutomationPurpose,
	sessionKey string,
	action func(Automation) (*clientpb.WebUICancellationResult, error),
) {
	automation, err := server.factory(ctx, background, purpose, sessionKey)
	if err != nil {
		server.writeError(writer, err)
		return
	}
	defer automation.Close()
	value, err := action(automation)
	if err != nil {
		server.writeError(writer, err)
		return
	}
	writeProtoJSON(writer, http.StatusOK, value)
}

func (server *Server) beginTask(id string) bool {
	server.tasksMu.Lock()
	defer server.tasksMu.Unlock()
	if state, exists := server.tasks[id]; exists && state.GetRunning() != nil {
		return false
	}
	server.tasks[id] = taskStateMessage(id, "running", "", server.clock.Now())
	return true
}

func (server *Server) finishTask(id string, err error) {
	status := "completed"
	message := ""
	if errors.Is(err, context.Canceled) {
		status = "stopped"
	} else if err != nil {
		status = "failed"
		message = publicErrorMessage(err)
	}
	server.tasksMu.Lock()
	server.tasks[id] = taskStateMessage(id, status, message, server.clock.Now())
	delete(server.taskCancels, id)
	server.tasksMu.Unlock()
	if err != nil {
		logging.Error(server.lifetimeContext(), "local.task.completed", "task_id", id, "status", status, "error", fmt.Sprintf("%+v", err))
		return
	}
	logging.Debug(server.lifetimeContext(), "local.task.completed", "task_id", id, "status", status)
}

func (server *Server) writeError(writer http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, application.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, application.ErrConflict):
		status = http.StatusConflict
	case errors.Is(err, application.ErrBookingNotOpen), errors.Is(err, application.ErrSeatUnavailable):
		status = http.StatusUnprocessableEntity
	}
	server.writeAPIError(writer, nil, status, "request_failed", publicErrorMessage(err), status >= http.StatusInternalServerError)
}

func publicErrorMessage(err error) string {
	if err == nil {
		return "요청을 처리하지 못했습니다."
	}
	switch {
	case errors.Is(err, application.ErrNotFound):
		return "요청한 정보를 찾을 수 없습니다. 새로고침 후 다시 시도하세요."
	case errors.Is(err, application.ErrConflict):
		return "다른 변경사항이 먼저 저장되었습니다. 새로고침 후 다시 시도하세요."
	case errors.Is(err, application.ErrBookingNotOpen):
		return "아직 예매할 수 없는 회차입니다."
	case errors.Is(err, application.ErrSeatUnavailable):
		return "조건에 맞는 좌석을 찾지 못했습니다."
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "요청 시간이 초과되었습니다. 잠시 후 다시 시도하세요."
	}
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "authentication could not be verified"):
		return "CGV의 인증 응답을 확인하지 못했습니다. 로그인 창에서 로그인 상태를 확인한 뒤 다시 시도하세요."
	case strings.Contains(message, "authentication is required"):
		return "CGV 로그인이 필요합니다. 다시 로그인한 뒤 예매 찾기를 계속하세요."
	case strings.Contains(message, "proxy"), strings.Contains(message, "soxy"), strings.Contains(message, "socks"):
		return "프록시 설정이나 연결 상태를 확인하세요."
	case strings.Contains(message, "credential"), strings.Contains(message, "authenticate"), strings.Contains(message, "authentication"), strings.Contains(message, "login"):
		return "CGV 로그인에 실패했습니다. 로그인 정보를 확인하고 다시 시도하세요."
	case strings.Contains(message, "connect"), strings.Contains(message, "dial"), strings.Contains(message, "network"):
		return "Cineko 서비스에 연결할 수 없습니다. 잠시 후 다시 시도하세요."
	default:
		return "요청을 처리하지 못했습니다. 입력값을 확인하고 다시 시도하세요."
	}
}
