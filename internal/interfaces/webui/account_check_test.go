package webui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cineko-org/client/internal/testsupport/memoryrepo"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
)

func waitForAccount(t *testing.T, server *Server, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		server.accountMu.RLock()
		finished := done()
		server.accountMu.RUnlock()
		if finished {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("account state = %+v", server.account)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestStartChecksTheAccountWithoutAPage(t *testing.T) {
	t.Parallel()
	var checks atomic.Int32
	server := &Server{
		repository: memoryrepo.New(),
		clock:      webTestClock{time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)},
		factory: func(context.Context, bool, AutomationPurpose, string) (Automation, error) {
			checks.Add(1)
			return &webProbeAutomation{}, nil
		},
	}
	server.Start(t.Context())
	waitForAccount(t, server, func() bool { return server.account.GetAuthenticated() != nil })

	response := httptest.NewRecorder()
	server.accountStatus(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/account", nil))
	if response.Code != http.StatusOK || checks.Load() != 1 {
		t.Fatalf("status = %d, checks = %d, want the page to read the started check", response.Code, checks.Load())
	}
}

// movingClock is a clock the test sets forward.
type movingClock struct {
	mu  sync.Mutex
	now time.Time
}

func (clock *movingClock) Now() time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.now
}

func (clock *movingClock) pass(duration time.Duration) {
	clock.mu.Lock()
	clock.now = clock.now.Add(duration)
	clock.mu.Unlock()
}

// accountServer checks an account whose checks end as answers says, the last
// answer repeating.
func accountServer(t *testing.T, withMonitor bool, answers ...error) (*Server, *movingClock, *webEventPublisher, *int) {
	t.Helper()
	store := memoryrepo.New()
	if withMonitor {
		if err := store.PutMonitor(t.Context(), resourceFromMonitor(monitorProtoFixture("", "", "", nil, pendingMonitorState(), ""))); err != nil {
			t.Fatal(err)
		}
	}
	clock := &movingClock{now: time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)}
	published := &webEventPublisher{}
	checks := 0
	server := &Server{
		repository: store, userID: "user", rootContext: t.Context(), clock: clock, ids: &webAtomicIDs{}, eventPublisher: published,
		tasks: make(map[string]*clientpb.WebUITaskState),
		factory: func(context.Context, bool, AutomationPurpose, string) (Automation, error) {
			answer := answers[min(checks, len(answers)-1)]
			checks++
			authenticated := answer == nil
			if errors.Is(answer, errLoggedOut) {
				answer = nil
			}
			return &webProbeAutomation{authenticated: &authenticated}, answer
		},
	}
	return server, clock, published, &checks
}

var errLoggedOut = errors.New("logged out")

// passAccountTime lets the account watch tick for duration.
func passAccountTime(server *Server, clock *movingClock, duration time.Duration) {
	for elapsed := time.Duration(0); elapsed < duration; elapsed += accountWatchInterval {
		clock.pass(accountWatchInterval)
		if server.accountCheckDue(context.Background()) {
			_, _ = server.checkAuthentication()
		}
		server.alertLoginLost(context.Background())
	}
}

func TestAFailedAccountCheckIsRetriedSoonAndThenRarely(t *testing.T) {
	t.Parallel()
	server, clock, published, checks := accountServer(t, true, errors.New("browser did not start"))
	_, _ = server.checkAuthentication()
	for _, step := range []struct {
		pass   time.Duration
		checks int
		alerts int
	}{
		{pass: 30 * time.Second, checks: 2},
		{pass: 4 * time.Minute, checks: 2},
		{pass: time.Minute, checks: 3, alerts: 1},
		{pass: 5 * time.Minute, checks: 4, alerts: 1},
	} {
		passAccountTime(server, clock, step.pass)
		if *checks != step.checks || len(published.events) != step.alerts {
			t.Fatalf("%v later: checks/alerts = %d/%d, want %d/%d", step.pass, *checks, len(published.events), step.checks, step.alerts)
		}
	}
}

func TestALostLoginIsReportedHourlyWhileMonitorsWait(t *testing.T) {
	t.Parallel()
	server, clock, published, checks := accountServer(t, true, errLoggedOut, errLoggedOut, errLoggedOut, errLoggedOut, errLoggedOut, nil)
	_, _ = server.checkAuthentication()
	if len(published.events) != 1 || published.events[0].GetKind() != loginLostEventKind || published.events[0].GetMessage() != loginLostMessage("") {
		t.Fatalf("events after a check at startup = %v, want the login alert", published.events)
	}
	passAccountTime(server, clock, 59*time.Minute)
	if len(published.events) != 1 || *checks != 4 {
		t.Fatalf("alerts/checks within the hour = %d/%d, want 1/4", len(published.events), *checks)
	}
	passAccountTime(server, clock, time.Minute)
	if len(published.events) != 2 {
		t.Fatalf("alerts after an hour = %d, want 2", len(published.events))
	}
	// The sixth check finds the login again.
	passAccountTime(server, clock, 3*time.Hour)
	if len(published.events) != 2 || *checks != 6 || server.account.GetAuthenticated() == nil {
		t.Fatalf("alerts/checks/account after the login = %d/%d/%v, want no more of either", len(published.events), *checks, server.account)
	}
}

func TestALoggedOutAccountWithoutMonitorsIsLeftAlone(t *testing.T) {
	t.Parallel()
	server, clock, published, checks := accountServer(t, false, errLoggedOut)
	_, _ = server.checkAuthentication()
	passAccountTime(server, clock, 2*time.Hour)
	if *checks != 1 || len(published.events) != 0 {
		t.Fatalf("checks/alerts = %d/%d, want 1/0", *checks, len(published.events))
	}
	if err := server.repository.PutMonitor(t.Context(), resourceFromMonitor(monitorProtoFixture("", "", "", nil, pendingMonitorState(), ""))); err != nil {
		t.Fatal(err)
	}
	server.monitoringBlockReason = func() string { return "CGV 요청 제한" }
	passAccountTime(server, clock, 30*time.Minute)
	if *checks != 1 || len(published.events) != 1 {
		t.Fatalf("checks/alerts for a new monitor while CGV refuses requests = %d/%d, want 1/1", *checks, len(published.events))
	}
}

func TestABookingBrowserLoginLossSkipsTheQuickRetryAndCountsAsReported(t *testing.T) {
	t.Parallel()
	server, clock, published, checks := accountServer(t, true, nil, errLoggedOut)
	_, _ = server.checkAuthentication()
	server.NotifyBookingBrowserFailed(errors.New("CGV authentication is required"), true)
	passAccountTime(server, clock, 4*time.Minute)
	if *checks != 1 || len(published.events) != 1 {
		t.Fatalf("checks/alerts = %d/%d, want 1/1", *checks, len(published.events))
	}
	passAccountTime(server, clock, 10*time.Minute)
	if *checks != 2 || len(published.events) != 1 {
		t.Fatalf("checks/alerts after the retry = %d/%d, want 2/1", *checks, len(published.events))
	}
}

func TestALookThatMissesTheLoginStopsNothingUntilACheckAgrees(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failed := errors.New("CGV page did not answer")
		server, clock, published, checks := accountServer(t, true, nil, nil, failed, errLoggedOut)
		var demands []bool
		server.bookingDemandChanged = func(active bool) { demands = append(demands, active) }
		blocked := ""
		server.monitoringBlockReason = func() string { return blocked }
		_, _ = server.checkAuthentication()
		demands = nil
		report := func() {
			server.NotifyBookingPreparationFailed(errors.New("CGV offers a booking without login"), true)
			synctest.Wait()
		}

		// Reports that keep coming have the account checked every five minutes.
		for range 10 {
			report()
			clock.pass(time.Minute)
		}
		if *checks != 3 || len(demands) != 0 || len(published.events) != 0 || server.account.GetAuthenticated() == nil {
			t.Fatalf("after unconfirmed reports: checks = %d, demand = %v, alerts = %v, account = %v", *checks, demands, published.events, server.account)
		}
		blocked = "CGV 요청 제한"
		report()
		blocked = ""
		server.NotifyBookingPreparationFailed(nil, true)
		server.NotifyBookingPreparationFailed(failed, false)
		synctest.Wait()
		if *checks != 3 {
			t.Fatalf("checks = %d, want none for these reports", *checks)
		}
		report()
		if *checks != 4 || !slices.Equal(demands, []bool{false}) || len(published.events) != 1 || server.account.GetUnauthenticated() == nil {
			t.Fatalf("after a confirmed report: checks = %d, demand = %v, alerts = %v, account = %v", *checks, demands, published.events, server.account)
		}
		// The account watch goes on from here.
		clock.pass(accountRetryInterval)
		report()
		if *checks != 4 {
			t.Fatal("a look had a known loss checked again")
		}
	})
}

func TestARecheckDoesNotOverrideANewerAccountState(t *testing.T) {
	t.Parallel()
	server, _, published, _ := accountServer(t, true, errLoggedOut)
	doubted := accountStateMessage("authenticated", "", server.clock.Now())
	server.account = accountStateMessage("authenticated", "", server.clock.Now())
	server.recheckLogin(doubted)
	if server.account.GetAuthenticated() == nil || len(published.events) != 0 {
		t.Fatalf("account/alerts = %v/%v, want the newer login kept", server.account, published.events)
	}
}

func TestALoginThatComesAndGoesIsReportedHourly(t *testing.T) {
	t.Parallel()
	server, clock, published, _ := accountServer(t, true, nil)
	lost := errors.New("CGV authentication is required")
	_, _ = server.checkAuthentication()
	for range 6 {
		server.NotifyBookingBrowserFailed(lost, true)
		passAccountTime(server, clock, accountRetryInterval)
		if server.account.GetAuthenticated() == nil {
			t.Fatalf("account = %v, want the login found again", server.account)
		}
		server.NotifyBookingCapacityChanged()
		clock.pass(loginHeldAfter - time.Minute)
	}
	if len(published.events) != 2 {
		t.Fatalf("alerts within 84 minutes = %d, want 2", len(published.events))
	}
	clock.pass(time.Minute)
	server.NotifyBookingBrowserFailed(lost, true)
	if len(published.events) != 3 {
		t.Fatal("the loss of a login that had held was not reported")
	}
}

func TestTheAccountWatchRunsUntilTheServerStops(t *testing.T) {
	t.Parallel()
	server, clock, _, _ := accountServer(t, true, errors.New("browser did not start"), nil)
	_, _ = server.checkAuthentication()
	clock.pass(time.Minute)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		server.watchAccount(ctx, time.Millisecond)
		close(stopped)
	}()
	waitForAccount(t, server, func() bool { return server.account.GetAuthenticated() != nil })
	cancel()
	<-stopped
}
