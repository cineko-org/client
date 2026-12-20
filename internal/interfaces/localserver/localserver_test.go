package localserver

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeBridge struct {
	saved     []string
	saveError error
}

func (bridge *fakeBridge) GetScannerSettings() (string, error) {
	return `{"url":"http://soxy.test:8080","hasToken":true}`, nil
}

func (bridge *fakeBridge) SaveScannerSettings(input string) (string, error) {
	if bridge.saveError != nil {
		return "", bridge.saveError
	}
	bridge.saved = append(bridge.saved, input)
	return `{"url":"http://soxy.test:8080","hasToken":true}`, nil
}

func (bridge *fakeBridge) GetHookSettings() (string, error) { return `{"webhooks":[]}`, nil }

func (bridge *fakeBridge) SaveHookSettings(input string) (string, error) { return input, nil }

// fakeSession is one person's session; its application names the person.
type fakeSession struct {
	userID      string
	application http.Handler
	hooks       *fakeBridge
	view        *url.URL
	viewers     *Viewers
	releases    int
	mu          sync.Mutex
}

func (session *fakeSession) Application() http.Handler {
	if session.application != nil {
		return session.application
	}
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		// #nosec G705 -- test double; the path is echoed as plain text.
		_, _ = io.WriteString(writer, "application "+request.URL.Path)
	})
}

func (session *fakeSession) Hooks() HookBridge { return session.hooks }

func (session *fakeSession) BrowserView(context.Context) (*url.URL, *Viewers, func(), error) {
	if session.view == nil {
		return nil, nil, nil, errors.New("no display")
	}
	return session.view, session.viewers, func() {
		session.mu.Lock()
		session.releases++
		session.mu.Unlock()
	}, nil
}

type fakeSessions struct {
	mu       sync.Mutex
	sessions map[string]*fakeSession
	// prepare adjusts a session when it is made.
	prepare func(*fakeSession)
}

func (sessions *fakeSessions) Session(_ context.Context, identity Identity) (Session, error) {
	return sessions.session(identity.ID), nil
}

func (sessions *fakeSessions) session(userID string) *fakeSession {
	sessions.mu.Lock()
	defer sessions.mu.Unlock()
	if sessions.sessions == nil {
		sessions.sessions = make(map[string]*fakeSession)
	}
	session := sessions.sessions[userID]
	if session == nil {
		session = &fakeSession{userID: userID, hooks: &fakeBridge{}, viewers: NewViewers(nil)}
		if sessions.prepare != nil {
			sessions.prepare(session)
		}
		sessions.sessions[userID] = session
	}
	return session
}

func newTestHandler(t *testing.T, adjust func(*Options)) http.Handler {
	t.Helper()
	options := Options{
		Sessions: &fakeSessions{},
		Scanner:  &fakeBridge{},
		Changes:  NewChanges(),
		Info:     func() Info { return Info{Version: "2.8.10", BookingEgress: "soxy"} },
	}
	if adjust != nil {
		adjust(&options)
	}
	handler, err := NewHandler(options)
	if err != nil {
		t.Fatalf("NewHandler() error = %v", err)
	}
	return handler
}

// The account ids the sign-in proxy forwards in these tests.
const (
	operatorID = "0b6a3c1e-5d2f-4a8b-9c7d-1e2f3a4b5c6d"
	userA      = "1f0e6c2a-7b3d-4e5f-8a9b-0c1d2e3f4a5b"
	userB      = "2a9b8c7d-6e5f-4a3b-9c2d-1e0f9a8b7c6d"
	userC      = "3c4d5e6f-7a8b-4c9d-8e0f-1a2b3c4d5e6f"
)

// serve sends one request. It is made for operatorID, the sign-in proxy's
// person with the operate permission, unless headers name another
// X-Forwarded-User or X-Forwarded-Groups; an empty one sends none.
func serve(t *testing.T, handler http.Handler, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	request.Header.Set(forwardedUserHeader, operatorID)
	if _, other := headers[forwardedUserHeader]; !other {
		request.Header.Set(forwardedGroupsHeader, operatePermission)
	}
	for name, value := range headers {
		if name == "Host" {
			request.Host = value
			continue
		}
		if value == "" {
			request.Header.Del(name)
			continue
		}
		request.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func TestConfigFromEnvironment(t *testing.T) {
	t.Parallel()
	lookup := func(values map[string]string) func(string) (string, bool) {
		return func(name string) (string, bool) {
			value, found := values[name]
			return value, found
		}
	}
	config, err := ConfigFromEnvironment(lookup(nil))
	if err != nil || config.Listen != "127.0.0.1:8787" || len(config.AllowedHosts) != 0 || config.BrowserView ||
		config.DevUser != "" || config.ScreenSize != "1920x1200" {
		t.Fatalf("default config = %+v, %v, want loopback only", config, err)
	}
	config, err = ConfigFromEnvironment(lookup(map[string]string{
		"CINEKO_SERVER_LISTEN":        "0.0.0.0:8080",
		"CINEKO_SERVER_ALLOWED_HOSTS": " Cineko.Home.Test:8787 , ,[fd00::7]",
		"CINEKO_VIRTUAL_DISPLAYS":     "on",
	}))
	if err != nil {
		t.Fatalf("ConfigFromEnvironment() error = %v", err)
	}
	if config.Listen != "0.0.0.0:8080" || strings.Join(config.AllowedHosts, ",") != "cineko.home.test,fd00::7" {
		t.Fatalf("config = %+v", config)
	}
	if !config.BrowserView || config.DevUser != "" {
		t.Fatalf("config = %+v", config)
	}
	for name, values := range map[string]map[string]string{
		"listen without port":     {"CINEKO_SERVER_LISTEN": "localhost"},
		"wildcard host":           {"CINEKO_SERVER_ALLOWED_HOSTS": "*"},
		"host with path":          {"CINEKO_SERVER_ALLOWED_HOSTS": "cineko.test/admin"},
		"virtual displays switch": {"CINEKO_VIRTUAL_DISPLAYS": "sometimes"},
		"development user":        {"CINEKO_SERVER_DEV_USER": strings.Repeat("x", 300)},
	} {
		if _, err := ConfigFromEnvironment(lookup(values)); err == nil {
			t.Errorf("%s: invalid configuration was accepted", name)
		}
	}
}

func TestDevelopmentUserNeedsALoopbackServerWithoutPublicAddress(t *testing.T) {
	t.Parallel()
	lookup := func(values map[string]string) func(string) (string, bool) {
		return func(name string) (string, bool) {
			value, found := values[name]
			return value, found
		}
	}
	for _, listen := range []string{"", "127.0.0.1:8787", "127.0.0.2:9000", "localhost:8787", "LOCALHOST:8787", "[::1]:8787"} {
		values := map[string]string{"CINEKO_SERVER_DEV_USER": " dev "}
		if listen != "" {
			values["CINEKO_SERVER_LISTEN"] = listen
		}
		config, err := ConfigFromEnvironment(lookup(values))
		if err != nil || config.DevUser != "dev" {
			t.Errorf("development user on %q = %+v, %v; want accepted", listen, config, err)
		}
	}
	for name, values := range map[string]map[string]string{
		"every interface":     {"CINEKO_SERVER_LISTEN": "0.0.0.0:8080"},
		"empty host":          {"CINEKO_SERVER_LISTEN": ":8787"},
		"every IPv6 address":  {"CINEKO_SERVER_LISTEN": "[::]:8787"},
		"LAN address":         {"CINEKO_SERVER_LISTEN": "192.168.0.10:8787"},
		"host name":           {"CINEKO_SERVER_LISTEN": "cineko.home.test:8787"},
		"public address":      {"CINEKO_SERVER_PUBLIC_URL": "https://cineko.example.test"},
		"loopback and public": {"CINEKO_SERVER_LISTEN": "127.0.0.1:8787", "CINEKO_SERVER_PUBLIC_URL": "http://127.0.0.1:8787"},
	} {
		values["CINEKO_SERVER_DEV_USER"] = "dev"
		_, err := ConfigFromEnvironment(lookup(values))
		if err == nil || !strings.Contains(err.Error(), "CINEKO_SERVER_DEV_USER is for local development only") {
			t.Errorf("%s: development user error = %v, want a refusal that names CINEKO_SERVER_DEV_USER", name, err)
		}
	}
	// The same listener without a development user serves the sign-in proxy.
	if _, err := ConfigFromEnvironment(lookup(map[string]string{
		"CINEKO_SERVER_LISTEN": "0.0.0.0:8080", "CINEKO_SERVER_PUBLIC_URL": "https://cineko.example.test",
	})); err != nil {
		t.Fatalf("server behind the proxy refused: %v", err)
	}
}

func TestNotificationLinksFollowThePublicAddress(t *testing.T) {
	t.Parallel()
	lookup := func(values map[string]string) func(string) (string, bool) {
		return func(name string) (string, bool) {
			value, found := values[name]
			return value, found
		}
	}
	config, err := ConfigFromEnvironment(lookup(map[string]string{"CINEKO_VIRTUAL_DISPLAYS": "on"}))
	if err != nil || config.AppLink() != "" || config.PaymentLink() != "" {
		t.Fatalf("links without a public address = %q, %q, %v; want none", config.AppLink(), config.PaymentLink(), err)
	}
	config, err = ConfigFromEnvironment(lookup(map[string]string{"CINEKO_SERVER_PUBLIC_URL": " https://cineko.home.test:8443/app/ "}))
	if err != nil || config.AppLink() != "https://cineko.home.test:8443/app/" || config.PaymentLink() != config.AppLink() {
		t.Fatalf("links without a browser view = %q, %q, %v", config.AppLink(), config.PaymentLink(), err)
	}
	config, err = ConfigFromEnvironment(lookup(map[string]string{
		"CINEKO_SERVER_PUBLIC_URL": "http://cineko.home.test:8787",
		"CINEKO_VIRTUAL_DISPLAYS":  "1",
	}))
	if err != nil || config.AppLink() != "http://cineko.home.test:8787/" || config.PaymentLink() != "http://cineko.home.test:8787/browser/" {
		t.Fatalf("links with a browser view = %q, %q, %v", config.AppLink(), config.PaymentLink(), err)
	}
	for name, value := range map[string]string{
		"no scheme": "cineko.home.test:8787",
		"scheme":    "ftp://cineko.home.test",
		"query":     "http://cineko.home.test/?next=1",
		// #nosec G101 -- placeholder credentials that the parser must reject.
		"credentials": "http://user:pass@cineko.home.test",
	} {
		if _, err := ConfigFromEnvironment(lookup(map[string]string{"CINEKO_SERVER_PUBLIC_URL": value})); err == nil {
			t.Errorf("%s: invalid public address was accepted", name)
		}
	}
}

func TestHandlerAcceptsOnlyKnownHosts(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t, func(options *Options) { options.AllowedHosts = []string{"cineko.home.test"} })
	for host, want := range map[string]int{
		"localhost:8787":        http.StatusOK,
		"127.0.0.1:8787":        http.StatusOK,
		"[::1]:8787":            http.StatusOK,
		"Cineko.Home.Test:8787": http.StatusOK,
		"cineko.home.test.":     http.StatusOK,
		"attacker.test:8787":    http.StatusForbidden,
		"localhost.attacker.io": http.StatusForbidden,
		"":                      http.StatusForbidden,
	} {
		if got := serve(t, handler, http.MethodGet, "/healthz", "", map[string]string{"Host": host}).Code; got != want {
			t.Errorf("Host %q status = %d, want %d", host, got, want)
		}
	}
}

func TestHandlerRefusesRequestsFromOtherSites(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t, func(options *Options) { options.BrowserView = true })
	const host = "localhost:8787"
	cases := []struct {
		name, method, target string
		headers              map[string]string
		want                 int
	}{
		{"same-origin save", http.MethodPut, "/api/server/settings/hooks", map[string]string{"Origin": "http://localhost:8787"}, http.StatusOK},
		{"save without browser headers", http.MethodPut, "/api/server/settings/hooks", nil, http.StatusOK},
		{"cross-origin save", http.MethodPut, "/api/server/settings/hooks", map[string]string{"Origin": "http://attacker.test"}, http.StatusForbidden},
		{"same host other port", http.MethodPut, "/api/server/settings/hooks", map[string]string{"Origin": "http://localhost:3000"}, http.StatusForbidden},
		{"opaque origin", http.MethodPost, "/api/auth/open", map[string]string{"Origin": "null"}, http.StatusForbidden},
		{"cross-site API read", http.MethodGet, "/api/state", map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"same-site API read", http.MethodGet, "/api/state", map[string]string{"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"same-origin API read", http.MethodGet, "/api/state", map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusOK},
		{"typed address", http.MethodGet, "/api/state", map[string]string{"Sec-Fetch-Site": "none"}, http.StatusOK},
		{"cross-site link to the UI", http.MethodGet, "/", map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusOK},
		{"cross-site browser view", http.MethodGet, "/browser/", map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"WebSocket without origin", http.MethodGet, "/browser/websockify", map[string]string{"Upgrade": "websocket", "Connection": "Upgrade"}, http.StatusForbidden},
		{"WebSocket from another site", http.MethodGet, "/browser/websockify", map[string]string{"Upgrade": "WebSocket", "Origin": "http://attacker.test"}, http.StatusForbidden},
	}
	for _, testCase := range cases {
		headers := map[string]string{"Host": host}
		for name, value := range testCase.headers {
			headers[name] = value
		}
		body := ""
		if testCase.method == http.MethodPut {
			body = `{"webhooks":[]}`
		}
		if got := serve(t, handler, testCase.method, testCase.target, body, headers).Code; got != testCase.want {
			t.Errorf("%s: status = %d, want %d", testCase.name, got, testCase.want)
		}
	}
}

func TestSettingsBridgeRelaysPayloadsAndErrors(t *testing.T) {
	t.Parallel()
	bridge := &fakeBridge{}
	reloads := 0
	handler := newTestHandler(t, func(options *Options) {
		options.Scanner = bridge
		options.ScannerSettingsSaved = func(context.Context) { reloads++ }
	})
	headers := map[string]string{"Host": "localhost:8787"}

	read := serve(t, handler, http.MethodGet, "/api/server/settings/scanner", "", headers)
	if read.Code != http.StatusOK || read.Body.String() != `{"url":"http://soxy.test:8080","hasToken":true}` {
		t.Fatalf("scanner settings = %d %s", read.Code, read.Body.String())
	}
	if read.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("settings response may be cached")
	}

	const input = `{"url":"http://soxy.test:8080","token":"secret"}`
	saved := serve(t, handler, http.MethodPut, "/api/server/settings/scanner", input, headers)
	if saved.Code != http.StatusOK || len(bridge.saved) != 1 || bridge.saved[0] != input || reloads != 1 {
		t.Fatalf("save = %d, bridge input = %v, reloads = %d", saved.Code, bridge.saved, reloads)
	}

	bridge.saveError = errors.New("Soxy returned HTTP 401 (unauthorized)")
	failed := serve(t, handler, http.MethodPut, "/api/server/settings/scanner", input, headers)
	if failed.Code != http.StatusUnprocessableEntity ||
		strings.TrimSpace(failed.Body.String()) != `{"error":{"message":"Soxy returned HTTP 401 (unauthorized)"}}` {
		t.Fatalf("failed save = %d %s", failed.Code, failed.Body.String())
	}
	if reloads != 1 {
		t.Fatal("booking egress was reloaded after a rejected save")
	}

	oversized := serve(t, handler, http.MethodPut, "/api/server/settings/scanner", strings.Repeat("x", maximumSettingsBytes+1), headers)
	if oversized.Code != http.StatusRequestEntityTooLarge || len(bridge.saved) != 1 {
		t.Fatalf("oversized save = %d, bridge calls = %d", oversized.Code, len(bridge.saved))
	}
}

func TestInfoReportsRuntimeStateAndBrowserView(t *testing.T) {
	t.Parallel()
	headers := map[string]string{"Host": "localhost:8787"}
	without := serve(t, newTestHandler(t, nil), http.MethodGet, "/api/server/info", "", headers)
	if strings.TrimSpace(without.Body.String()) != `{"version":"2.8.10","bookingEgress":"soxy","browserView":false}` {
		t.Fatalf("info without browser view = %s", without.Body.String())
	}
	handler := newTestHandler(t, func(options *Options) { options.BrowserView = true })
	if with := serve(t, handler, http.MethodGet, "/api/server/info", "", headers); !strings.Contains(with.Body.String(), `"browserView":true`) {
		t.Fatalf("info with browser view = %s", with.Body.String())
	}
	if missing := serve(t, newTestHandler(t, nil), http.MethodGet, "/browser/", "", headers); missing.Code != http.StatusNotFound {
		t.Fatalf("browser view without a target = %d, want 404", missing.Code)
	}
}

func TestUnmatchedRoutesReachTheApplication(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t, nil)
	for _, target := range []string{"/", "/app.js", "/api/state"} {
		response := serve(t, handler, http.MethodGet, target, "", map[string]string{"Host": "localhost:8787"})
		if response.Body.String() != "application "+target {
			t.Errorf("GET %s = %q, want the application handler", target, response.Body.String())
		}
	}
}

func TestFaviconIsServedWithoutReachingTheApplication(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t, func(options *Options) {
		options.Sessions = &fakeSessions{prepare: func(session *fakeSession) {
			session.application = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Error("the favicon request reached the application")
			})
		}}
	})

	response := serve(t, handler, http.MethodGet, "/favicon.ico", "", map[string]string{"Host": "localhost:8787"})

	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("favicon response = %d %q", response.Code, response.Header().Get("Content-Type"))
	}
	if !strings.HasPrefix(response.Body.String(), "\x89PNG") {
		t.Fatal("favicon body is not a PNG image")
	}
}

func TestNewHandlerRequiresDependencies(t *testing.T) {
	t.Parallel()
	if _, err := NewHandler(Options{}); err == nil {
		t.Fatal("incomplete options were accepted")
	}
}

func TestChangeStreamDeliversEmittedEvents(t *testing.T) {
	t.Parallel()
	changes := NewChanges()
	server := httptest.NewServer(newTestHandler(t, func(options *Options) { options.Changes = changes }))
	t.Cleanup(server.Close)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/server/changes", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set(forwardedUserHeader, userA)
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream response = %d %q", response.StatusCode, response.Header.Get("Content-Type"))
	}
	reader := bufio.NewReader(response.Body)
	readLine := func() string {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read change stream: %v", err)
		}
		return strings.TrimRight(line, "\n")
	}
	// The first comment proves the subscription exists before the emit.
	if line := readLine(); line != ": connected" {
		t.Fatalf("first line = %q", line)
	}
	changes.Emit(userA, "bad\nname")
	changes.Emit(userA, "data:changed")
	if blank, event, data := readLine(), readLine(), readLine(); blank != "" || event != "event: data:changed" || data != "data: {}" {
		t.Fatalf("stream = %q, %q, %q", blank, event, data)
	}
}

func TestBrowserViewProxiesPagesAndWebSocket(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if !strings.EqualFold(request.Header.Get("Upgrade"), "websocket") {
			// #nosec G705 -- test double; the path is echoed as plain text.
			_, _ = io.WriteString(writer, "upstream "+request.URL.Path)
			return
		}
		connection, buffer, err := http.NewResponseController(writer).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = connection.Close() }()
		_, _ = buffer.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		_ = buffer.Flush()
		_, _ = io.Copy(connection, buffer)
	}))
	t.Cleanup(upstream.Close)
	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	viewers := NewViewers(nil)
	fittingLeft := make(chan struct{}, 1)
	viewers.WhenFittingViewersLeft(func() { fittingLeft <- struct{}{} })
	started := time.Now()
	later := started.Add(time.Hour)
	sessions := &fakeSessions{prepare: func(session *fakeSession) {
		session.view, session.viewers = target, viewers
	}}
	server := httptest.NewServer(newTestHandler(t, func(options *Options) {
		options.BrowserView, options.Sessions = true, sessions
	}))
	t.Cleanup(server.Close)
	host := strings.TrimPrefix(server.URL, "http://")

	client := server.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	get := func(path string) (status int, location, body string) {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set(forwardedUserHeader, userA)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		content, _ := io.ReadAll(response.Body)
		return response.StatusCode, response.Header.Get("Location"), string(content)
	}
	if status, location, _ := get("/browser"); status != http.StatusFound || location != "/browser/" {
		t.Fatalf("browser view without the slash = %d %q", status, location)
	}
	// The entry page asks noVNC to size the remote screen to a phone, with
	// the mark that has it restored, and to scale it on a larger screen. Both
	// reach the WebSocket through this server.
	if status, _, body := get("/browser/"); status != http.StatusOK ||
		!strings.Contains(body, `'vnc.html?autoconnect=1&reconnect=1&resize=remote&path=browser/websockify%3Ffit'`) ||
		!strings.Contains(body, `'vnc.html?autoconnect=1&reconnect=1&resize=scale&path=browser/websockify'`) {
		t.Fatalf("browser view entry = %d %q", status, body)
	}
	if _, _, body := get("/browser/app/ui.js"); body != "upstream /app/ui.js" {
		t.Fatalf("proxied page = %q, want the path without the prefix", body)
	}
	if viewers.SeenSince(started) {
		t.Fatal("loading the viewer page counted as watching the browser")
	}

	connection, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	_ = connection.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(connection, "GET /browser/websockify?fit HTTP/1.1\r\nHost: "+host+
		"\r\nOrigin: http://"+host+"\r\nX-Forwarded-User: "+userA+"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
	reader := bufio.NewReader(connection)
	status, err := reader.ReadString('\n')
	if err != nil || !strings.HasPrefix(status, "HTTP/1.1 101") {
		t.Fatalf("WebSocket handshake = %q, %v", status, err)
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if line == "\r\n" {
			break
		}
	}
	_, _ = io.WriteString(connection, "frame")
	echoed := make([]byte, len("frame"))
	if _, err := io.ReadFull(reader, echoed); err != nil || string(echoed) != "frame" {
		t.Fatalf("WebSocket echo = %q, %v", echoed, err)
	}
	if !viewers.SeenSince(later) {
		t.Fatal("an open WebSocket did not count as watching the browser")
	}
	_ = connection.Close()
	for deadline := time.Now().Add(5 * time.Second); viewers.SeenSince(later); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the viewer still counted as watching after it disconnected")
		}
	}
	if !viewers.SeenSince(started) {
		t.Fatal("a viewer who has left was forgotten for the time it was connected")
	}
	select {
	case <-fittingLeft:
	case <-time.After(5 * time.Second):
		t.Fatal("a phone viewer leaving did not have the display size restored")
	}
}

func TestLastFittingViewerLeavingRunsTheRegisteredAction(t *testing.T) {
	t.Parallel()
	viewers := NewViewers(nil)
	runs := 0
	viewers.WhenFittingViewersLeft(func() { runs++ })
	viewers.enter(false)
	viewers.enter(true)
	viewers.enter(true)
	viewers.leave(true)
	if runs != 0 {
		t.Fatalf("ran %d times while a fitting viewer was still connected", runs)
	}
	viewers.leave(true)
	if runs != 1 {
		t.Fatalf("ran %d times, want once although a desktop viewer stayed", runs)
	}
	viewers.leave(false)
	viewers.enter(true)
	viewers.leave(true)
	if runs != 2 {
		t.Fatalf("ran %d times, want once for each time the fitting viewers left", runs)
	}
}

func TestDisplaySizeIsCheckedBeforeItIsSet(t *testing.T) {
	t.Parallel()
	lookup := func(value string) func(string) (string, bool) {
		return func(name string) (string, bool) {
			if name != "CINEKO_SCREEN_GEOMETRY" {
				return "", false
			}
			return value, true
		}
	}
	config, err := ConfigFromEnvironment(lookup(" 1920x1200 "))
	if err != nil || config.ScreenSize != "1920x1200" {
		t.Fatalf("screen size = %q, %v", config.ScreenSize, err)
	}
	for _, size := range []string{"1920", "1920x", "0x1200", "1920x1200+0+0", "1920x1200 --output VNC-0", "wide"} {
		if _, err := ConfigFromEnvironment(lookup(size)); err == nil {
			t.Fatalf("configuration accepted the screen size %q", size)
		}
		if err := SetDisplaySize(t.Context(), ":101", size); err == nil {
			t.Fatalf("SetDisplaySize accepted %q", size)
		}
	}
}

func TestServeStopsWithOpenChangeStream(t *testing.T) {
	t.Parallel()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan error, 1)
	go func() { finished <- Serve(ctx, listener, newTestHandler(t, nil)) }()

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+listener.Addr().String()+"/api/server/changes", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set(forwardedUserHeader, userA)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	if _, err := bufio.NewReader(response.Body).ReadString('\n'); err != nil {
		t.Fatalf("change stream did not open: %v", err)
	}
	cancel()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("Serve() error = %v", err)
		}
	case <-time.After(shutdownGrace - time.Second):
		t.Fatal("Serve() waited for the open stream instead of ending it")
	}
}

func TestRemoteViewCountsAsUsedOnlyWithInputSinceTheGivenTime(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	held := now.Add(-7 * time.Minute)
	tests := []struct {
		name string
		// open says whether a viewer is connected.
		open    bool
		idle    time.Duration
		idleErr error
		want    bool
	}{
		{name: "nobody has the view open", idle: time.Second},
		{name: "view open and touched after the hold", open: true, idle: 3 * time.Minute, want: true},
		{name: "view open but untouched since before the hold", open: true, idle: 8 * time.Minute},
		{name: "view open and the idle time cannot be read", open: true, idleErr: errors.New("no display"), want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			viewers := NewViewers(func(context.Context) (time.Duration, error) { return test.idle, test.idleErr })
			viewers.now = func() time.Time { return now }
			if test.open {
				viewers.enter(false)
			}
			if got := viewers.UsedSince(held); got != test.want {
				t.Fatalf("UsedSince() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestDisplayIdleTimeIsReadAsMilliseconds(t *testing.T) {
	t.Parallel()
	if idle, err := parseDisplayIdle("6943\n"); err != nil || idle != 6943*time.Millisecond {
		t.Fatalf("parseDisplayIdle() = %v, %v", idle, err)
	}
	for _, output := range []string{"", "soon", "-5"} {
		if _, err := parseDisplayIdle(output); err == nil {
			t.Errorf("parseDisplayIdle(%q) accepted a value that is not a count of milliseconds", output)
		}
	}
}
