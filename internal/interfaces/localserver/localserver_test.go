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
	"testing"
	"time"
)

type fakeBridge struct {
	saved     []string
	saveError error
}

func (bridge *fakeBridge) GetUserID() (string, error) { return "user-1", nil }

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

func newTestHandler(t *testing.T, adjust func(*Options)) http.Handler {
	t.Helper()
	options := Options{
		Application: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			// #nosec G705 -- test double; the path is echoed as plain text.
			_, _ = io.WriteString(writer, "application "+request.URL.Path)
		}),
		Bridge:  &fakeBridge{},
		Changes: NewChanges(),
		Info:    func() Info { return Info{Version: "2.8.10", BookingEgress: "soxy"} },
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

func serve(t *testing.T, handler http.Handler, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	for name, value := range headers {
		if name == "Host" {
			request.Host = value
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
	if err != nil || config.Listen != "127.0.0.1:8787" || len(config.AllowedHosts) != 0 || config.BrowserView != nil {
		t.Fatalf("default config = %+v, %v, want loopback only", config, err)
	}
	config, err = ConfigFromEnvironment(lookup(map[string]string{
		"CINEKO_SERVER_LISTEN":        "0.0.0.0:8080",
		"CINEKO_SERVER_ALLOWED_HOSTS": " Cineko.Home.Test:8787 , ,[fd00::7]",
		"CINEKO_BROWSER_VIEW_URL":     "http://127.0.0.1:6080/",
	}))
	if err != nil {
		t.Fatalf("ConfigFromEnvironment() error = %v", err)
	}
	if config.Listen != "0.0.0.0:8080" || strings.Join(config.AllowedHosts, ",") != "cineko.home.test,fd00::7" {
		t.Fatalf("config = %+v", config)
	}
	if config.BrowserView == nil || config.BrowserView.String() != "http://127.0.0.1:6080" {
		t.Fatalf("browser view = %v", config.BrowserView)
	}
	for name, values := range map[string]map[string]string{
		"listen without port": {"CINEKO_SERVER_LISTEN": "localhost"},
		"wildcard host":       {"CINEKO_SERVER_ALLOWED_HOSTS": "*"},
		"host with path":      {"CINEKO_SERVER_ALLOWED_HOSTS": "cineko.test/admin"},
		"browser view scheme": {"CINEKO_BROWSER_VIEW_URL": "ws://127.0.0.1:6080"},
		"browser view path":   {"CINEKO_BROWSER_VIEW_URL": "http://127.0.0.1:6080/vnc"},
		// #nosec G101 -- placeholder credentials that the parser must reject.
		"browser view credentials": {"CINEKO_BROWSER_VIEW_URL": "http://user:pass@127.0.0.1:6080"},
	} {
		if _, err := ConfigFromEnvironment(lookup(values)); err == nil {
			t.Errorf("%s: invalid configuration was accepted", name)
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
	handler := newTestHandler(t, func(options *Options) {
		options.BrowserView = &url.URL{Scheme: "http", Host: "127.0.0.1:1"}
	})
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
		options.Bridge = bridge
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
	user := serve(t, handler, http.MethodGet, "/api/server/user", "", headers)
	if user.Code != http.StatusOK || strings.TrimSpace(user.Body.String()) != `{"userId":"user-1"}` {
		t.Fatalf("user = %d %s", user.Code, user.Body.String())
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
	handler := newTestHandler(t, func(options *Options) {
		options.BrowserView = &url.URL{Scheme: "http", Host: "127.0.0.1:1"}
	})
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
	changes.Emit("bad\nname")
	changes.Emit("data:changed", "ignored payload")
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
	server := httptest.NewServer(newTestHandler(t, func(options *Options) { options.BrowserView = target }))
	t.Cleanup(server.Close)
	host := strings.TrimPrefix(server.URL, "http://")

	client := server.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	get := func(path string) (status int, location, body string) {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		content, _ := io.ReadAll(response.Body)
		return response.StatusCode, response.Header.Get("Location"), string(content)
	}
	if status, location, _ := get("/browser/"); status != http.StatusFound ||
		location != "/browser/vnc.html?autoconnect=1&reconnect=1&resize=scale&path=browser/websockify" {
		t.Fatalf("browser view entry = %d %q", status, location)
	}
	if _, _, body := get("/browser/app/ui.js"); body != "upstream /app/ui.js" {
		t.Fatalf("proxied page = %q, want the path without the prefix", body)
	}

	connection, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	_ = connection.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(connection, "GET /browser/websockify HTTP/1.1\r\nHost: "+host+
		"\r\nOrigin: http://"+host+"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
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
