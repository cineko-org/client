package webui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/testsupport/memoryrepo"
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

func TestAFailedAccountCheckIsRetried(t *testing.T) {
	t.Parallel()
	var checks atomic.Int32
	loggedOut := false
	server := &Server{
		rootContext: t.Context(),
		clock:       webTestClock{time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)},
		factory: func(context.Context, bool, AutomationPurpose, string) (Automation, error) {
			switch checks.Add(1) {
			case 1:
				return nil, errors.New("browser did not start")
			case 2:
				return &webProbeAutomation{authenticated: &loggedOut}, nil
			}
			return &webProbeAutomation{}, nil
		},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go server.retryFailedAccountChecks(ctx, time.Millisecond)
	server.startAccountCheck()
	server.startAccountCheck()
	// The error is retried; a logged-out account waits for a login.
	waitForAccount(t, server, func() bool { return server.account.GetUnauthenticated() != nil })
	time.Sleep(20 * time.Millisecond)
	if got := checks.Load(); got != 2 {
		t.Fatalf("checks = %d, want a retry after the error and none after the logout", got)
	}
}
