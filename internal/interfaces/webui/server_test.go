package webui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/domain"
	"github.com/cineko-org/client/internal/testsupport/memoryrepo"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	collectionpb "github.com/cineko-org/contracts/v3/gen/go/cineko/collection"
	commonpb "github.com/cineko-org/contracts/v3/gen/go/cineko/common"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"
	seatmappb "github.com/cineko-org/contracts/v3/gen/go/cineko/seatmap"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestListenLoopbackRejectsPublicBinding(t *testing.T) {
	t.Parallel()

	if listener, _, err := ListenLoopback("0.0.0.0:0"); err == nil {
		_ = listener.Close()
		t.Fatal("ListenLoopback() accepted a public bind address")
	}
}

func TestClientAPIExcludesAdministrativeOperations(t *testing.T) {
	t.Parallel()
	server := &Server{
		repository: memoryrepo.New(),
		ids:        &webAtomicIDs{},
		clock:      webTestClock{time.Date(2026, 8, 10, 10, 0, 0, 0, time.UTC)},
	}
	stateRequest := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/state?user=user", nil)
	stateResponse := httptest.NewRecorder()
	server.apiRoutes().ServeHTTP(stateResponse, stateRequest)
	if stateResponse.Code != http.StatusOK {
		t.Fatalf("state status = %d, body = %s", stateResponse.Code, stateResponse.Body.String())
	}
	for _, adminField := range []string{"openingInsights", "collections", "scheduleIntelligence"} {
		if strings.Contains(stateResponse.Body.String(), `"`+adminField+`"`) {
			t.Fatalf("Client state exposes administrative field %q: %s", adminField, stateResponse.Body.String())
		}
	}
	collectionRequest := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/collections", nil)
	collectionResponse := httptest.NewRecorder()
	server.apiRoutes().ServeHTTP(collectionResponse, collectionRequest)
	if collectionResponse.Code != http.StatusNotFound {
		t.Fatalf("Client collection API status = %d", collectionResponse.Code)
	}
}

func TestAccountCheckUsesStableAccountSession(t *testing.T) {
	t.Parallel()
	var gotPurpose AutomationPurpose
	var gotSessionKey string
	server := &Server{
		rootContext: context.Background(),
		clock:       webTestClock{time.Date(2026, 8, 10, 10, 0, 0, 0, time.UTC)},
		factory: func(_ context.Context, _ bool, purpose AutomationPurpose, sessionKey string) (Automation, error) {
			gotPurpose = purpose
			gotSessionKey = sessionKey
			return &webProbeAutomation{probes: &atomic.Int32{}}, nil
		},
	}
	_, _ = server.checkAuthentication()
	if gotPurpose != AutomationSession || gotSessionKey != "account" {
		t.Fatalf("account check browser = %q/%q", gotPurpose, gotSessionKey)
	}
	if server.account.GetAuthenticated() == nil {
		t.Fatalf("account state = %+v", server.account)
	}
}

func TestManualLoginCompletionRequiresFreshBackgroundVerification(t *testing.T) {
	for _, valid := range []bool{true, false} {
		t.Run(fmt.Sprint(valid), func(t *testing.T) {
			modes := make(chan bool, 2)
			server := &Server{rootContext: t.Context(), clock: webTestClock{time.Now()}, tasks: make(map[string]*clientpb.WebUITaskState),
				factory: func(_ context.Context, background bool, _ AutomationPurpose, _ string) (Automation, error) {
					modes <- background
					return &webProbeAutomation{authenticated: &valid}, nil
				},
			}
			response := httptest.NewRecorder()
			server.openAuthentication(response, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/auth/open", nil))
			deadline := time.Now().Add(time.Second)
			for {
				server.tasksMu.RLock()
				task := server.tasks["authentication"]
				done := task != nil && task.GetRunning() == nil
				server.tasksMu.RUnlock()
				if done {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("manual authentication did not finish")
				}
				time.Sleep(time.Millisecond)
			}
			if response.Code != http.StatusAccepted || len(modes) != 2 || <-modes || !<-modes {
				t.Fatal("manual login did not use a fresh background verifier")
			}
			server.accountMu.RLock()
			got := server.account.GetAuthenticated() != nil
			server.accountMu.RUnlock()
			if got != valid {
				t.Fatalf("closing manual browser marked an invalid session authenticated: %v", got)
			}
		})
	}
}

func TestRefreshBookingDemandRequiresAuthenticatedActiveMonitor(t *testing.T) {
	ctx := t.Context()
	store := memoryrepo.New()
	demands := make(chan bool, 4)
	server := &Server{
		repository: store, userID: "user",
		bookingDemandChanged: func(active bool) { demands <- active },
	}
	server.refreshBookingDemand(ctx)
	if active := <-demands; active {
		t.Fatal("unauthenticated account created warm demand")
	}
	monitor := monitorProtoFixture(
		"preset", "movie_1", "영화", []string{"2026-08-20"},
		clientpb.MonitorState_builder{Pending: clientpb.MonitorPending_builder{}.Build()}.Build(), "",
	)
	if err := store.PutMonitor(ctx, resourceFromMonitor(monitor)); err != nil {
		t.Fatal(err)
	}
	server.refreshBookingDemand(ctx)
	if active := <-demands; active {
		t.Fatal("unauthenticated active monitor created warm booking demand")
	}
	server.account = accountStateMessage("authenticated", "", time.Now())
	server.refreshBookingDemand(ctx)
	if active := <-demands; !active {
		t.Fatal("authenticated active monitor did not create warm booking demand")
	}
}

func TestBookingPreparationFailureInvalidatesAuthenticationAndRecovers(t *testing.T) {
	ready := false
	var activeDemand bool
	published := &webEventPublisher{}
	server := &Server{
		repository: memoryrepo.New(), userID: "user", ids: &webAtomicIDs{}, eventPublisher: published,
		clock: webTestClock{time.Now()}, tasks: make(map[string]*clientpb.WebUITaskState),
		bookingDemandChanged:     func(active bool) { activeDemand = active },
		bookingCapacityAvailable: func() bool { return ready },
	}
	server.account = accountStateMessage("authenticated", "", time.Now())
	failure := errors.New("CGV authentication is required")
	server.NotifyBookingPreparationFailed(failure, true)
	server.NotifyBookingPreparationFailed(failure, true)
	if server.account.GetAuthenticated() != nil || activeDemand {
		t.Fatal("failed authentication still permits booking")
	}
	server.account = accountStateMessage("authenticated", "", time.Now())
	server.NotifyBookingPreparationFailed(failure, true)
	if server.account.GetAuthenticated() != nil {
		t.Fatal("deduplicating the error skipped authentication invalidation")
	}
	if server.tasks["booking-browser"].GetFailed() == nil {
		t.Fatal("preparation failure missing from App task state")
	}
	repository, ok := server.repository.(appEventRepository)
	if !ok {
		t.Fatal("repository cannot read app events")
	}
	events, err := repository.ListAppEvents(t.Context(), "user", 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("deduplicated events=%d, error=%v", len(events), err)
	}
	const wantAlert = "CGV 로그인을 확인하지 못해 예매 찾기가 멈췄습니다. 다시 로그인하세요."
	if len(published.events) != 1 || published.events[0].GetKind() != "monitor.failed" || published.events[0].GetMessage() != wantAlert {
		t.Fatalf("published events = %v, want one login alert", published.events)
	}
	ready = true
	server.NotifyBookingCapacityChanged()
	if server.tasks["booking-browser"] != nil || server.bookingPreparationError != "" {
		t.Fatal("recovered browser retained stale error")
	}
	server.SetRemoteLinks("http://cineko.home.test:8787/", "")
	server.NotifyBookingPreparationFailed(failure, true)
	if len(published.events) != 2 || published.events[1].GetMessage() != wantAlert+"\nhttp://cineko.home.test:8787/" {
		t.Fatalf("published events after a second login loss = %v, want a new alert with the App link", published.events)
	}
	ready = true
	server.NotifyBookingCapacityChanged()
	server.NotifyBookingPreparationFailed(errors.New("browser did not start"), false)
	if len(published.events) != 2 {
		t.Fatalf("a local browser failure was sent to external targets: %v", published.events)
	}
}

func TestSeatNoticeLeavesOutWhatIsUnknown(t *testing.T) {
	t.Parallel()
	deadline := time.Date(2026, 12, 31, 15, 5, 0, 0, time.UTC)
	got := seatsHeldMessage(&clientpb.Reservation{}, nil, nil, nil, deadline, "")
	if want := "좌석을 잡았습니다. CGV는 좌석을 약 5분만 잡아 둡니다. 00:05 전에 결제를 시작하세요."; got != want {
		t.Fatalf("seat notice = %q, want %q", got, want)
	}
}

func TestSeatMapRequestReturnsWaitingWithoutOpeningBrowser(t *testing.T) {
	t.Parallel()
	var browserOpens atomic.Int32
	server := &Server{
		repository: memoryrepo.New(),
		clock:      webTestClock{time.Date(2026, 8, 10, 10, 0, 0, 0, time.UTC)},
		factory: func(context.Context, bool, AutomationPurpose, string) (Automation, error) {
			browserOpens.Add(1)
			return &webProbeAutomation{probes: &atomic.Int32{}}, nil
		},
	}
	request := httptest.NewRequestWithContext(
		t.Context(), http.MethodPost, "/api/catalog/seat-map",
		strings.NewReader(`{"auditoriumId":"auditorium"}`),
	)
	response := httptest.NewRecorder()
	server.apiRoutes().ServeHTTP(response, request)
	if response.Code != http.StatusAccepted || !strings.Contains(response.Body.String(), `"queued"`) {
		t.Fatalf("seat-map request = %d, %s", response.Code, response.Body.String())
	}
	if browserOpens.Load() != 0 {
		t.Fatalf("seat-map request opened %d local browsers", browserOpens.Load())
	}
}

func TestSeatMapRequestReturnsCentralStoredLayoutWithoutOpeningBrowser(t *testing.T) {
	t.Parallel()
	var browserOpens atomic.Int32
	repository := memoryrepo.New()
	want := domain.SeatMap{
		AuditoriumID: "auditorium", Version: "layout-hash",
		Seats: []domain.Seat{{ID: "seat-1", AuditoriumID: "auditorium", Label: "A1"}},
	}
	if err := repository.PutSeatMap(t.Context(), seatMapSnapshot(want)); err != nil {
		t.Fatal(err)
	}
	server := &Server{
		repository: repository,
		clock:      webTestClock{time.Date(2026, 8, 10, 10, 0, 0, 0, time.UTC)},
		factory: func(context.Context, bool, AutomationPurpose, string) (Automation, error) {
			browserOpens.Add(1)
			return &webProbeAutomation{probes: &atomic.Int32{}}, nil
		},
	}
	request := httptest.NewRequestWithContext(
		t.Context(), http.MethodPost, "/api/catalog/seat-map",
		strings.NewReader(`{"auditoriumId":"auditorium"}`),
	)
	response := httptest.NewRecorder()
	server.apiRoutes().ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"layoutHash":"layout-hash"`) {
		t.Fatalf("seat-map request = %d, %s", response.Code, response.Body.String())
	}
	if browserOpens.Load() != 0 {
		t.Fatalf("seat-map request opened %d local browsers", browserOpens.Load())
	}
}

type webSeatMapStreamRepository struct {
	*memoryrepo.Repository
	resolution *seatmappb.Resolution
	err        error
}

func (repository *webSeatMapStreamRepository) WatchSeatMap(
	_ context.Context,
	auditoriumID string,
	consume func(*seatmappb.Resolution) error,
) error {
	if auditoriumID != "auditorium" {
		return fmt.Errorf("unexpected auditorium %q", auditoriumID)
	}
	if repository.err != nil {
		return repository.err
	}
	return consume(repository.resolution)
}

func TestSeatMapWatchForwardsGeneratedStream(t *testing.T) {
	t.Parallel()
	state := &collectionpb.State{}
	trigger := &collectionpb.Trigger{}
	trigger.SetOperatorRequest(&collectionpb.OperatorRequest{})
	state.SetQueued(collectionpb.Queued_builder{QueuedAt: timestamppb.Now(), Trigger: trigger}.Build())
	server := &Server{repository: &webSeatMapStreamRepository{
		Repository: memoryrepo.New(), resolution: seatmappb.Resolution_builder{State: state}.Build(),
	}}
	request := httptest.NewRequestWithContext(
		t.Context(), http.MethodGet, "/api/catalog/seat-map:watch?auditoriumId=auditorium", nil,
	)
	response := httptest.NewRecorder()
	server.apiRoutes().ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "text/event-stream; charset=utf-8" ||
		!strings.Contains(response.Body.String(), "event: cineko.seat-map") || !strings.Contains(response.Body.String(), `"queued"`) {
		t.Fatalf("seat-map stream = %d, %q, %s", response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
	if !strings.HasSuffix(response.Body.String(), "event: cineko.seat-map.end\ndata: {}\n\n") {
		t.Fatalf("a finished watch must announce its end, got %q", response.Body.String())
	}
}

func TestSeatMapWatchReturnsErrorBeforeStartingStream(t *testing.T) {
	t.Parallel()
	server := &Server{repository: &webSeatMapStreamRepository{
		Repository: memoryrepo.New(), err: errors.New("local repository unavailable"),
	}}
	request := httptest.NewRequestWithContext(
		t.Context(), http.MethodGet, "/api/catalog/seat-map:watch?auditoriumId=auditorium", nil,
	)
	response := httptest.NewRecorder()
	server.apiRoutes().ServeHTTP(response, request)
	if response.Code != http.StatusInternalServerError || response.Header().Get("Content-Type") != "application/json; charset=utf-8" ||
		strings.Contains(response.Body.String(), "local repository unavailable") {
		t.Fatalf("seat-map stream error = %d, %q, %s", response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
}

func TestSeatMapWatchRejectsInvalidGeneratedResponseBeforeStartingStream(t *testing.T) {
	t.Parallel()
	state := &collectionpb.State{}
	state.SetIdle(&collectionpb.Idle{})
	server := &Server{repository: &webSeatMapStreamRepository{
		Repository: memoryrepo.New(), resolution: seatmappb.Resolution_builder{State: state}.Build(),
	}}
	request := httptest.NewRequestWithContext(
		t.Context(), http.MethodGet, "/api/catalog/seat-map:watch?auditoriumId=auditorium", nil,
	)
	response := httptest.NewRecorder()
	server.apiRoutes().ServeHTTP(response, request)
	if response.Code != http.StatusInternalServerError || response.Header().Get("Content-Type") != "application/json; charset=utf-8" ||
		strings.Contains(response.Body.String(), "idle_requires_snapshot") {
		t.Fatalf("invalid seat-map stream = %d, %q, %s", response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
}

func TestRemovedClientCatalogScanRoutesAreUnavailable(t *testing.T) {
	t.Parallel()
	server := &Server{repository: memoryrepo.New()}
	for _, path := range []string{"/api/catalog/sync", "/api/catalog/auditoriums"} {
		response := httptest.NewRecorder()
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, nil)
		server.apiRoutes().ServeHTTP(response, request)
		if response.Code != http.StatusNotFound {
			t.Fatalf("POST %s status = %d", path, response.Code)
		}
	}
}

type webAtomicIDs struct{ value atomic.Int32 }

func (ids *webAtomicIDs) NewID() string { return fmt.Sprintf("id-%d", ids.value.Add(1)) }

type webEventPublisher struct {
	events []*clientpb.AppEvent
	err    error
}

func (publisher *webEventPublisher) Publish(_ context.Context, event *clientpb.AppEvent) error {
	publisher.events = append(publisher.events, event)
	return publisher.err
}

type webProbeAutomation struct {
	probes        *atomic.Int32
	authenticated *bool
}

func (*webProbeAutomation) CaptureSchedules(context.Context, domain.Theater, []string) ([]domain.ScheduleCapture, error) {
	return nil, nil
}
func (*webProbeAutomation) OpenSeatSelection(
	context.Context,
	*observationpb.SeatAvailabilityTask,
	int,
) (*seatmappb.LiveSeatObservation, error) {
	return nil, nil
}
func (*webProbeAutomation) PreparePayment(context.Context, *catalogpb.Showtime, []string) (*clientpb.Reservation, error) {
	return nil, nil
}
func (*webProbeAutomation) PrepareCancellation(context.Context, *clientpb.Reservation) (*clientpb.WebUICancellationResult, error) {
	return nil, nil
}
func (*webProbeAutomation) CommitCancellation(context.Context) error { return nil }
func (*webProbeAutomation) AuthenticateManuallyUntil(context.Context, time.Duration) error {
	return nil
}
func (automation *webProbeAutomation) IsAuthenticated(context.Context) (bool, error) {
	if automation.authenticated != nil {
		return *automation.authenticated, nil
	}
	return true, nil
}
func (*webProbeAutomation) Close() {}

func TestSecureRejectsCrossOriginMutation(t *testing.T) {
	t.Parallel()

	server := &Server{allowedHost: "127.0.0.1:8877"}
	handler := server.secure(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequestWithContext(
		context.Background(), http.MethodPost, "http://127.0.0.1:8877/api/test", strings.NewReader(`{}`),
	)
	request.Host = "127.0.0.1:8877"
	request.RemoteAddr = "127.0.0.1:54321"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "https://attacker.example")
	recorder := httptest.NewRecorder()

	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusForbidden)
	}
}

func TestEventAPIUsesDurableStore(t *testing.T) {
	t.Parallel()
	store := memoryrepo.New()
	now := time.Date(2026, 8, 10, 10, 0, 0, 0, time.UTC)
	publisher := &webEventPublisher{}
	server := &Server{repository: store, ids: &webAtomicIDs{}, clock: webTestClock{now}, eventPublisher: publisher}
	handler := server.apiRoutes()

	create := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/events",
		strings.NewReader(`{"userId":"user","kind":"test","message":"done","success":{}}`))
	created := httptest.NewRecorder()
	handler.ServeHTTP(created, create)
	if created.Code != http.StatusCreated {
		t.Fatalf("create event status/body = %d/%s", created.Code, created.Body.String())
	}
	if len(publisher.events) != 1 || publisher.events[0].GetId() == "" || publisher.events[0].GetMessage() != "done" {
		t.Fatalf("published events = %+v", publisher.events)
	}
	server.RecordLocalSystemEvent(appErrorEvent("user", "hook.delivery_failed", "local only"))
	if len(publisher.events) != 1 {
		t.Fatalf("local event was republished: %+v", publisher.events)
	}
	listed := httptest.NewRecorder()
	handler.ServeHTTP(listed, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/events?user=user", nil))
	if listed.Code != http.StatusOK || !strings.Contains(listed.Body.String(), `"message":"done"`) {
		t.Fatalf("list events status/body = %d/%s", listed.Code, listed.Body.String())
	}
	for _, method := range []string{http.MethodPost, http.MethodDelete} {
		path := "/api/events/read"
		if method == http.MethodDelete {
			path = "/api/events"
		}
		request := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(`{"userId":"user"}`))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("%s %s = %d/%s", method, path, response.Code, response.Body.String())
		}
	}
}

func TestCreateMonitorIsIdempotent(t *testing.T) {
	t.Parallel()
	store := memoryrepo.New()
	now := time.Date(2026, 8, 10, 10, 0, 0, 0, time.UTC)
	if err := store.PutPreset(context.Background(), resourceFromPreset(
		presetProtoFixture("theater", "auditorium", nil),
	)); err != nil {
		t.Fatal(err)
	}
	server := &Server{
		repository: store, ids: &webAtomicIDs{}, clock: webTestClock{now},
	}
	body := monitorMutationJSON(t, "command", "user", "preset", "movie_1", "Movie")
	for range 2 {
		request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/monitors", strings.NewReader(body))
		response := httptest.NewRecorder()
		server.apiRoutes().ServeHTTP(response, request)
		if response.Code != http.StatusCreated {
			t.Fatalf("create status/body = %d/%s", response.Code, response.Body.String())
		}
	}
	monitors, err := store.ListMonitorsByUser(context.Background(), "user")
	if err != nil || len(monitors) != 1 || monitors[0].GetIdentity().GetId() != "command" {
		t.Fatalf("idempotent monitors = %+v, %v", monitors, err)
	}
}

func monitorMutationJSON(t *testing.T, commandID, userID, presetID, movieID, movieTitle string) string {
	t.Helper()
	command := commandID
	revision := int64(0)
	user := userID
	preset := presetID
	movie := movieID
	title := movieTitle
	value := clientpb.WebUIResourceMutation_builder{
		Mutation: commonpb.MutationIdentity_builder{CommandId: &command, ExpectedRevision: &revision}.Build(),
		Monitor: clientpb.Monitor_builder{
			UserId: &user, PresetId: &preset, MovieId: &movie, MovieTitle: &title,
			TargetWeekdays: []int32{int32(time.Thursday)},
			State: clientpb.MonitorState_builder{
				Pending: clientpb.MonitorPending_builder{}.Build(),
			}.Build(),
		}.Build(),
	}.Build()
	payload, err := protojson.Marshal(value)
	if err != nil {
		t.Fatalf("marshal monitor mutation: %v", err)
	}
	return string(payload)
}

func TestSecureAcceptsLoopbackSameOriginJSON(t *testing.T) {
	t.Parallel()

	server := &Server{allowedHost: "127.0.0.1:8877"}
	handler := server.secure(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequestWithContext(
		context.Background(), http.MethodPost, "http://127.0.0.1:8877/api/test", strings.NewReader(`{}`),
	)
	request.Host = "127.0.0.1:8877"
	request.RemoteAddr = "127.0.0.1:54321"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "http://127.0.0.1:8877")
	recorder := httptest.NewRecorder()

	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNoContent)
	}
	if recorder.Header().Get("Content-Security-Policy") == "" {
		t.Fatal("CSP header is missing")
	}
}

func TestSecurityHeadersBindMantineStylesToDocumentNonce(t *testing.T) {
	t.Parallel()

	handler := SecurityHeaders(http.NotFoundHandler())
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	if first.Code != http.StatusOK {
		t.Fatalf("first application page status = %d, body = %s", first.Code, first.Body.String())
	}
	firstNonce := applicationStyleNonce(t, first.Body.String())
	policy := first.Header().Get("Content-Security-Policy")
	if !strings.Contains(policy, "style-src 'self' 'nonce-"+firstNonce+"'") {
		t.Fatalf("CSP does not authorize the application nonce: %q", policy)
	}
	if !strings.Contains(policy, "style-src-attr 'unsafe-inline'") {
		t.Fatalf("CSP does not authorize Mantine style properties: %q", policy)
	}
	if strings.Contains(first.Body.String(), styleNoncePlaceholder) {
		t.Fatal("application page still contains the nonce placeholder")
	}

	second := httptest.NewRecorder()
	handler.ServeHTTP(second, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/index.html", nil))
	secondNonce := applicationStyleNonce(t, second.Body.String())
	if firstNonce == secondNonce {
		t.Fatal("application pages reused a CSP nonce")
	}
}

func TestServerHandlerServesTheUIWithTheServerRuntimeMarker(t *testing.T) {
	t.Parallel()

	const marker = `<meta name="cineko-runtime" content="server">`
	handler := (&Server{}).ServerHandler()
	page := httptest.NewRecorder()
	handler.ServeHTTP(page, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), marker+"\n</head>") {
		t.Fatalf("server page = %d, body = %s", page.Code, page.Body.String())
	}
	nonce := applicationStyleNonce(t, page.Body.String())
	if !strings.Contains(page.Header().Get("Content-Security-Policy"), "'nonce-"+nonce+"'") {
		t.Fatal("server page CSP does not authorize its style nonce")
	}

	script := httptest.NewRecorder()
	handler.ServeHTTP(script, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/app.js", nil))
	if script.Code != http.StatusOK || script.Body.Len() == 0 || script.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("server asset = %d, %d bytes", script.Code, script.Body.Len())
	}

	desktop := httptest.NewRecorder()
	SecurityHeaders(http.NotFoundHandler()).ServeHTTP(desktop, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	if strings.Contains(desktop.Body.String(), "cineko-runtime") {
		t.Fatal("desktop page carries the server runtime marker")
	}
}

func applicationStyleNonce(t *testing.T, page string) string {
	t.Helper()
	const marker = `name="cineko-style-nonce" content="`
	start := strings.Index(page, marker)
	if start < 0 {
		t.Fatal("application page is missing the style nonce metadata")
	}
	start += len(marker)
	end := strings.Index(page[start:], `"`)
	if end < 0 {
		t.Fatal("application style nonce metadata is malformed")
	}
	nonce := page[start : start+end]
	if nonce == "" {
		t.Fatal("application style nonce is empty")
	}
	return nonce
}

func TestEmbeddedUIContainsMantineApplication(t *testing.T) {
	t.Parallel()

	page, err := assets.ReadFile("assets/index.html")
	if err != nil {
		t.Fatalf("read embedded index: %v", err)
	}
	for _, required := range []string{`id="root"`, `/app.css`, `/app.js`, `name="cineko-style-nonce"`} {
		if !strings.Contains(string(page), required) {
			t.Fatalf("embedded UI is missing %s", required)
		}
	}
	for _, removed := range []string{"brand-mark", "schedule-widgets", "app-helpers", `id="project-gate"`} {
		if strings.Contains(string(page), removed) {
			t.Fatalf("embedded UI still contains removed shell element %s", removed)
		}
	}
	for _, asset := range []string{"assets/app.js", "assets/app.css", "assets/PretendardVariable.woff2"} {
		content, readErr := assets.ReadFile(asset)
		if readErr != nil || len(content) == 0 {
			t.Fatalf("embedded UI asset %s is missing: %v", asset, readErr)
		}
	}
	script, _ := assets.ReadFile("assets/app.js")
	for _, contract := range []string{"SaveNetworkSettings", "예매 찾기", "Pretendard Variable"} {
		if !strings.Contains(string(script), contract) {
			t.Fatalf("embedded app bundle is missing %s contract", contract)
		}
	}
}

func TestConfigurationTransferDetectsActiveTasks(t *testing.T) {
	t.Parallel()
	server := &Server{tasks: map[string]*clientpb.WebUITaskState{}}
	if server.HasActiveTasks() {
		t.Fatal("empty task set reported active work")
	}
	server.tasks["scan"] = clientpb.WebUITaskState_builder{
		Running: clientpb.WebUITaskRunning_builder{}.Build(),
	}.Build()
	if !server.HasActiveTasks() {
		t.Fatal("running task was not detected")
	}
	server.tasks["scan"] = clientpb.WebUITaskState_builder{
		Completed: clientpb.WebUITaskCompleted_builder{}.Build(),
	}.Build()
	if server.HasActiveTasks() {
		t.Fatal("completed task still blocks transfer")
	}
}

type webTestClock struct{ now time.Time }

func (clock webTestClock) Now() time.Time { return clock.now }
