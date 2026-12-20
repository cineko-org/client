package soxy

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/adapters/egress"
)

type fakeSoxy struct {
	mu          sync.Mutex
	requests    []string
	bodies      []map[string]any
	createCode  int
	createBody  string
	renewCode   int
	renewed     chan struct{}
	authHeaders []string
}

func (fake *fakeSoxy) handler() http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(request.Body).Decode(&body)
		fake.mu.Lock()
		fake.requests = append(fake.requests, request.Method+" "+request.URL.RequestURI())
		fake.bodies = append(fake.bodies, body)
		fake.authHeaders = append(fake.authHeaders, request.Header.Get("Authorization"))
		createCode, createBody, renewCode := fake.createCode, fake.createBody, fake.renewCode
		fake.mu.Unlock()
		writer.Header().Set("Content-Type", "application/json")
		switch {
		case request.Method == http.MethodGet && request.URL.Path == "/v1/capacity":
			_, _ = writer.Write([]byte(`{"total":3}`))
		case request.Method == http.MethodDelete && request.URL.Path == "/v1/sessions":
			_, _ = writer.Write([]byte(`{"released":2,"session_ids":["ses_a","ses_b"]}`))
		case request.Method == http.MethodPost && request.URL.Path == "/v1/sessions":
			writer.WriteHeader(createCode)
			_, _ = writer.Write([]byte(createBody))
		case request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, "/extend"):
			writer.WriteHeader(renewCode)
			_, _ = writer.Write([]byte(`{"error":{"code":"session_inactive"}}`))
			if fake.renewed != nil {
				select {
				case fake.renewed <- struct{}{}:
				default:
				}
			}
		case request.Method == http.MethodDelete:
			writer.WriteHeader(http.StatusNoContent)
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	})
}

func (fake *fakeSoxy) seen() []string {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return append([]string(nil), fake.requests...)
}

const readySession = `{"id":"ses_1","status":"active","ready":true,"proxy":{"scheme":"http","host":"10.0.0.7","port":11002}}`

func newTestClient(t *testing.T, fake *fakeSoxy, adjust func(*Config)) *Client {
	t.Helper()
	server := httptest.NewServer(fake.handler())
	t.Cleanup(server.Close)
	config := Config{URL: server.URL, Token: " secret ", Client: "cineko-test", HTTPClient: server.Client()}
	if adjust != nil {
		adjust(&config)
	}
	client, err := New(config)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return client
}

func TestNewRejectsInvalidConfiguration(t *testing.T) {
	t.Parallel()
	valid := Config{URL: "https://soxy.example.test", Token: "secret", Client: "cineko"}
	cases := map[string]func(*Config){
		"missing scheme":    func(config *Config) { config.URL = "soxy.example.test:8080" },
		"path":              func(config *Config) { config.URL = "https://soxy.example.test/v1" },
		"credentials":       func(config *Config) { config.URL = "https://user:pass@soxy.example.test" },
		"empty token":       func(config *Config) { config.Token = "  " },
		"client name":       func(config *Config) { config.Client = "cineko booking" },
		"short ttl":         func(config *Config) { config.SessionTTL = time.Minute },
		"long ttl":          func(config *Config) { config.SessionTTL = 48 * time.Hour },
		"slow renewal":      func(config *Config) { config.RenewInterval = defaultSessionTTL },
		"negative failures": func(config *Config) { config.MaxRenewFailures = -1 },
	}
	for name, mutate := range cases {
		config := valid
		mutate(&config)
		if _, err := New(config); err == nil {
			t.Errorf("New(%s) error = nil", name)
		}
	}
	if _, err := New(valid); err != nil {
		t.Fatalf("New(valid) error = %v", err)
	}
}

func TestCheckAndReleaseStaleUseBearerToken(t *testing.T) {
	t.Parallel()
	fake := &fakeSoxy{}
	client := newTestClient(t, fake, nil)
	if err := client.Check(context.Background()); err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	released, err := client.ReleaseStale(context.Background())
	if err != nil || released != 2 {
		t.Fatalf("ReleaseStale() = %d, %v; want 2 released", released, err)
	}
	want := []string{"GET /v1/capacity", "DELETE /v1/sessions?client=cineko-test"}
	if got := fake.seen(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests = %v, want %v", got, want)
	}
	for _, header := range fake.authHeaders {
		if header != "Bearer secret" {
			t.Fatalf("Authorization = %q", header)
		}
	}
}

func TestLeaseCreatesNamedSessionAndReleasesIt(t *testing.T) {
	t.Parallel()
	fake := &fakeSoxy{createCode: http.StatusCreated, createBody: readySession}
	client := newTestClient(t, fake, nil)
	lease, err := client.Lease(context.Background(), egress.PurposeSession)
	if err != nil {
		t.Fatalf("Lease() error = %v", err)
	}
	if lease.Proxy.Server != "http://10.0.0.7:11002" {
		t.Fatalf("proxy = %q", lease.Proxy.Server)
	}
	if body := fake.bodies[0]; body["client"] != "cineko-test" || body["ttl_seconds"] != float64(600) {
		t.Fatalf("create body = %v", body)
	}
	if err := lease.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if lease.Context.Err() == nil {
		t.Fatal("lease context survived Close")
	}
	want := []string{"POST /v1/sessions", "DELETE /v1/sessions/ses_1"}
	if got := fake.seen(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests = %v, want %v", got, want)
	}
}

func TestLeaseReportsCapacityAndUnusableSessions(t *testing.T) {
	t.Parallel()
	full := &fakeSoxy{createCode: http.StatusConflict, createBody: `{"error":{"code":"no_capacity"}}`}
	if _, err := newTestClient(t, full, nil).Lease(context.Background(), egress.PurposeScan); !errors.Is(err, ErrNoCapacity) {
		t.Fatalf("Lease(full) error = %v, want ErrNoCapacity", err)
	}

	denied := &fakeSoxy{createCode: http.StatusUnauthorized, createBody: `{"error":{"code":"unauthorized"}}`}
	_, err := newTestClient(t, denied, nil).Lease(context.Background(), egress.PurposeScan)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("Lease(denied) error = %v", err)
	}

	unready := &fakeSoxy{createCode: http.StatusCreated, createBody: `{"id":"ses_2","status":"active","ready":false}`}
	if _, err := newTestClient(t, unready, nil).Lease(context.Background(), egress.PurposeScan); err == nil {
		t.Fatal("Lease(unready session) error = nil")
	}
	if got := unready.seen(); len(got) != 2 || got[1] != "DELETE /v1/sessions/ses_2" {
		t.Fatalf("unready session was not released: %v", got)
	}

	invalid := &fakeSoxy{createCode: http.StatusCreated, createBody: `{"id":"ses_3","status":"active","ready":true,"proxy":{"scheme":"ftp","host":"10.0.0.7","port":21}}`}
	if _, err := newTestClient(t, invalid, nil).Lease(context.Background(), egress.PurposeScan); err == nil {
		t.Fatal("Lease(invalid proxy) error = nil")
	}
	if got := invalid.seen(); len(got) != 2 || got[1] != "DELETE /v1/sessions/ses_3" {
		t.Fatalf("invalid proxy session was not released: %v", got)
	}
}

func TestLeaseRenewsWithFreshTTLAndEndsWhenSoxyClosesIt(t *testing.T) {
	t.Parallel()
	fake := &fakeSoxy{createCode: http.StatusCreated, createBody: readySession, renewCode: http.StatusConflict}
	client := newTestClient(t, fake, nil)
	client.renewInterval = 5 * time.Millisecond
	lease, err := client.Lease(context.Background(), egress.PurposeSession)
	if err != nil {
		t.Fatalf("Lease() error = %v", err)
	}
	select {
	case <-lease.Context.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("lease context survived a closed Soxy session")
	}
	if cause := context.Cause(lease.Context); !errors.Is(cause, ErrLeaseLost) {
		t.Fatalf("lease cause = %v, want ErrLeaseLost", cause)
	}
	if body := fake.bodies[1]; body["ttl_seconds"] != float64(600) {
		t.Fatalf("renew body = %v", body)
	}
	if err := lease.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}

func TestLeaseToleratesTransientRenewalFailuresUpToTheLimit(t *testing.T) {
	t.Parallel()
	fake := &fakeSoxy{
		createCode: http.StatusCreated, createBody: readySession,
		renewCode: http.StatusInternalServerError, renewed: make(chan struct{}, 8),
	}
	client := newTestClient(t, fake, func(config *Config) { config.MaxRenewFailures = 2 })
	client.renewInterval = 5 * time.Millisecond
	lease, err := client.Lease(context.Background(), egress.PurposeSession)
	if err != nil {
		t.Fatalf("Lease() error = %v", err)
	}
	<-fake.renewed
	if lease.Context.Err() != nil {
		t.Fatal("lease ended after the first transient renewal failure")
	}
	select {
	case <-lease.Context.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("lease survived repeated renewal failures")
	}
	_ = lease.Close()
}

func TestPrivateDialContextRejectsPublicAddresses(t *testing.T) {
	t.Parallel()
	lookup := func(_ context.Context, host string) ([]net.IPAddr, error) {
		switch host {
		case "public.example.test":
			return []net.IPAddr{{IP: net.ParseIP("10.0.0.7")}, {IP: net.ParseIP("203.0.113.9")}}, nil
		case "missing.example.test":
			return nil, errors.New("no such host")
		}
		return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	dial := privateDialContext(&net.Dialer{Timeout: time.Second}, lookup)
	for _, host := range []string{"public.example.test", "missing.example.test"} {
		if connection, err := dial(context.Background(), "tcp", net.JoinHostPort(host, port)); err == nil {
			_ = connection.Close()
			t.Fatalf("dial(%s) succeeded", host)
		}
	}
	connection, err := dial(context.Background(), "tcp", net.JoinHostPort("soxy.example.test", port))
	if err != nil {
		t.Fatalf("dial(private host) error = %v", err)
	}
	_ = connection.Close()
}

func TestLoadSettingsPrefersSavedFileOverEnvironment(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	tokenPath := filepath.Join(directory, "token")
	if err := os.WriteFile(tokenPath, []byte("from-env\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	environment := map[string]string{
		"CINEKO_SOXY_URL":            "http://soxy.example.test:8080",
		"CINEKO_SOXY_API_TOKEN_FILE": tokenPath,
	}
	lookup := func(key string) (string, bool) {
		value, exists := environment[key]
		return value, exists
	}
	settingsPath := filepath.Join(directory, "scanner", "egress.json")
	settings, err := LoadSettings(settingsPath, lookup)
	if err != nil || !settings.Configured() || settings.Token != "from-env" || settings.URL != "http://soxy.example.test:8080" {
		t.Fatalf("LoadSettings(environment) = %+v, %v", settings, err)
	}

	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, []byte(`{"soxy_url":"http://saved.example.test:8080","token":"saved"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	settings, err = LoadSettings(settingsPath, lookup)
	if err != nil || settings.URL != "http://saved.example.test:8080" || settings.Token != "saved" {
		t.Fatalf("LoadSettings(saved) = %+v, %v", settings, err)
	}

	if err := os.WriteFile(settingsPath, []byte(`{"soxy_url":"http://saved.example.test:8080","token_file":"../token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	settings, err = LoadSettings(settingsPath, lookup)
	if err != nil || settings.Token != "from-env" {
		t.Fatalf("LoadSettings(token file) = %+v, %v", settings, err)
	}
}

func TestLoadSettingsBoundaries(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	missing := filepath.Join(directory, "egress.json")
	none := func(string) (string, bool) { return "", false }
	settings, err := LoadSettings(missing, none)
	if err != nil || settings.Configured() {
		t.Fatalf("LoadSettings(unconfigured) = %+v, %v", settings, err)
	}

	broad := filepath.Join(directory, "broad-token")
	if err := os.WriteFile(broad, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	// #nosec G302 -- the case needs a file broader than the reader accepts.
	if err := os.Chmod(broad, 0o644); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(directory, "empty-token")
	if err := os.WriteFile(empty, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tokenFile := range map[string]string{
		"relative": "token", "broad permissions": broad, "empty": empty, "missing": filepath.Join(directory, "absent"),
	} {
		lookup := func(key string) (string, bool) {
			if key == "CINEKO_SOXY_API_TOKEN_FILE" {
				return tokenFile, true
			}
			return "http://soxy.example.test:8080", true
		}
		if _, err := LoadSettings(missing, lookup); err == nil {
			t.Errorf("LoadSettings(%s token file) error = nil", name)
		}
	}

	if err := os.WriteFile(missing, []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSettings(missing, none); err == nil {
		t.Fatal("LoadSettings(invalid JSON) error = nil")
	}
}
