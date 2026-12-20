package soxy

import (
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cineko-org/client/internal/adapters/egress"
)

// policyRecorder stands in for the browser factory and keeps the last policy.
type policyRecorder struct {
	config egress.Config
	err    error
}

func (recorder *policyRecorder) ConfigureEgress(config egress.Config) error {
	if recorder.err != nil {
		return recorder.err
	}
	recorder.config = config
	return nil
}

// acquire leases a booking session through the real egress manager, the way
// the browser factory does with the recorded policy.
func (recorder *policyRecorder) acquire(t *testing.T) (*egress.Lease, error) {
	t.Helper()
	manager, err := egress.New(recorder.config)
	if err != nil {
		t.Fatalf("recorded policy is invalid: %v", err)
	}
	return manager.Acquire(t.Context(), egress.PurposeSession)
}

func environment(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, found := values[name]
		return value, found
	}
}

func soxyEnvironment(t *testing.T, fake *fakeSoxy, extra map[string]string) (*BookingEgress, *policyRecorder) {
	t.Helper()
	server := httptest.NewServer(fake.handler())
	t.Cleanup(server.Close)
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	values := map[string]string{"CINEKO_SOXY_URL": server.URL, "CINEKO_SOXY_API_TOKEN_FILE": tokenPath}
	for name, value := range extra {
		values[name] = value
	}
	recorder := &policyRecorder{}
	booking, err := NewBookingEgress(recorder, filepath.Join(t.TempDir(), "egress.json"), environment(values))
	if err != nil {
		t.Fatalf("NewBookingEgress() error = %v", err)
	}
	booking.httpClient = server.Client()
	return booking, recorder
}

func TestBookingEgressLeasesSoxyProxyForBookingSessions(t *testing.T) {
	t.Parallel()
	fake := &fakeSoxy{createCode: 201, createBody: readySession}
	booking, recorder := soxyEnvironment(t, fake, nil)

	state, err := booking.Apply(t.Context())
	if state != EgressSoxy || err != nil || booking.State() != EgressSoxy {
		t.Fatalf("Apply() = %q, %v; State() = %q", state, err, booking.State())
	}
	lease, err := recorder.acquire(t)
	if err != nil {
		t.Fatalf("booking session lease error = %v", err)
	}
	if proxy := lease.Proxy(); proxy == nil || proxy.Server != "http://10.0.0.7:11002" {
		t.Fatalf("booking session proxy = %+v, want the Soxy slot", proxy)
	}
	if err := lease.Close(); err != nil {
		t.Fatalf("lease.Close() error = %v", err)
	}
	if !slices.Contains(fake.seen(), "DELETE /v1/sessions/ses_1") {
		t.Fatalf("closing the lease did not release the Soxy session: %v", fake.seen())
	}
}

func TestBookingEgressReleasesStaleSessionsOnlyOnFirstApply(t *testing.T) {
	t.Parallel()
	fake := &fakeSoxy{createCode: 201, createBody: readySession}
	booking, _ := soxyEnvironment(t, fake, map[string]string{"CINEKO_SOXY_CLIENT": "cineko-home"})

	for range 2 {
		if state, err := booking.Apply(t.Context()); state != EgressSoxy || err != nil {
			t.Fatalf("Apply() = %q, %v", state, err)
		}
	}
	if seen := fake.seen(); !slices.Equal(seen, []string{"DELETE /v1/sessions?client=cineko-home"}) {
		t.Fatalf("Soxy requests = %v, want one stale release under the configured name", seen)
	}
}

func TestBookingEgressBlocksSessionsWithoutSoxySettings(t *testing.T) {
	t.Parallel()
	recorder := &policyRecorder{}
	booking, err := NewBookingEgress(recorder, filepath.Join(t.TempDir(), "egress.json"), environment(nil))
	if err != nil {
		t.Fatal(err)
	}

	state, err := booking.Apply(t.Context())
	if state != EgressBlocked || err != nil {
		t.Fatalf("Apply() = %q, %v, want blocked without error", state, err)
	}
	if _, err := recorder.acquire(t); !errors.Is(err, egress.ErrProxyRequired) {
		t.Fatalf("booking session lease error = %v, want ErrProxyRequired", err)
	}
}

func TestBookingEgressStaysBlockedWhenSavedSettingsAreUnreadable(t *testing.T) {
	t.Parallel()
	settingsPath := filepath.Join(t.TempDir(), "egress.json")
	if err := os.WriteFile(settingsPath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	recorder := &policyRecorder{}
	booking, err := NewBookingEgress(recorder, settingsPath, environment(nil))
	if err != nil {
		t.Fatal(err)
	}

	state, err := booking.Apply(t.Context())
	if state != EgressBlocked || err == nil {
		t.Fatalf("Apply() = %q, %v, want blocked with the settings error", state, err)
	}
	if _, err := recorder.acquire(t); !errors.Is(err, egress.ErrProxyRequired) {
		t.Fatalf("booking session lease error = %v, want ErrProxyRequired", err)
	}
}

func TestBookingEgressDirectOptOutSkipsSoxy(t *testing.T) {
	t.Parallel()
	fake := &fakeSoxy{createCode: 201, createBody: readySession}
	booking, recorder := soxyEnvironment(t, fake, map[string]string{"CINEKO_BOOKING_EGRESS": " Direct "})

	state, err := booking.Apply(t.Context())
	if state != EgressDirect || err != nil {
		t.Fatalf("Apply() = %q, %v", state, err)
	}
	lease, err := recorder.acquire(t)
	if err != nil || lease.Proxy() != nil {
		t.Fatalf("direct lease = %+v, %v, want no proxy", lease, err)
	}
	_ = lease.Close()
	if seen := fake.seen(); len(seen) != 0 {
		t.Fatalf("direct mode contacted Soxy: %v", seen)
	}
}

func TestBookingEgressReportsNoStateWhenPolicyCannotBeInstalled(t *testing.T) {
	t.Parallel()
	recorder := &policyRecorder{err: errors.New("factory closed")}
	booking, err := NewBookingEgress(recorder, filepath.Join(t.TempDir(), "egress.json"), environment(nil))
	if err != nil {
		t.Fatal(err)
	}
	if state, err := booking.Apply(t.Context()); state != "" || err == nil || booking.State() != "" {
		t.Fatalf("Apply() = %q, %v; State() = %q, want no state and an error", state, err, booking.State())
	}
}

func TestNewBookingEgressRejectsInvalidSwitches(t *testing.T) {
	t.Parallel()
	for name, values := range map[string]map[string]string{
		"unknown mode":        {"CINEKO_BOOKING_EGRESS": "vpn"},
		"invalid client name": {"CINEKO_SOXY_CLIENT": "cineko booking"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := NewBookingEgress(&policyRecorder{}, "/data/scanner/egress.json", environment(values)); err == nil {
				t.Fatal("invalid switch was accepted")
			}
		})
	}
	if _, err := NewBookingEgress(nil, "/data/scanner/egress.json", environment(nil)); err == nil {
		t.Fatal("missing target was accepted")
	}
}
