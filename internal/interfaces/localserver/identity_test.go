package localserver

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestRequestsWithoutTheSignInProxyAreRefused(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t, func(options *Options) { options.BrowserView = true })
	anonymous := map[string]string{"Host": "localhost:8787", forwardedUserHeader: ""}
	for _, target := range []string{
		"/", "/app.js", "/api/state", "/api/server/user", "/api/server/settings/hooks",
		"/api/server/changes", "/browser/", "/browser/websockify", "/browser/vnc.html",
	} {
		response := serve(t, handler, http.MethodGet, target, "", anonymous)
		if response.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without a signed-in person = %d, want 401", target, response.Code)
		}
	}
	for _, target := range []string{"/healthz", "/favicon.ico"} {
		if response := serve(t, handler, http.MethodGet, target, "", anonymous); response.Code != http.StatusOK {
			t.Errorf("GET %s without a signed-in person = %d, want 200", target, response.Code)
		}
	}
	for _, id := range []string{strings.Repeat("x", maximumUserIDLength+1), "user\x00b"} {
		response := serve(t, handler, http.MethodGet, "/api/state", "", map[string]string{"Host": "localhost:8787", forwardedUserHeader: id})
		if response.Code != http.StatusUnauthorized {
			t.Errorf("user id %q = %d, want 401", id, response.Code)
		}
	}
}

func TestDevelopmentUserStandsInForTheSignInProxy(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t, func(options *Options) { options.DevUser = "developer" })
	response := serve(t, handler, http.MethodGet, "/api/server/user", "", map[string]string{"Host": "localhost:8787", forwardedUserHeader: ""})
	if response.Code != http.StatusOK ||
		strings.TrimSpace(response.Body.String()) != `{"userId":"developer","displayName":"developer","operator":true}` {
		t.Fatalf("development user = %d %s", response.Code, response.Body.String())
	}
	// The proxy's person still wins when the headers are there.
	response = serve(t, handler, http.MethodGet, "/api/server/user", "", map[string]string{"Host": "localhost:8787", forwardedUserHeader: "sub-b"})
	if !strings.Contains(response.Body.String(), `"userId":"sub-b"`) || !strings.Contains(response.Body.String(), `"operator":false`) {
		t.Fatalf("signed-in person with a development user set = %s", response.Body.String())
	}
}

func TestLegacyOwnerCannotSignIn(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t, func(options *Options) { options.ReservedUserIDs = []string{"local"} })
	response := serve(t, handler, http.MethodGet, "/api/state", "", map[string]string{"Host": "localhost:8787", forwardedUserHeader: "local"})
	if response.Code != http.StatusForbidden {
		t.Fatalf("legacy owner = %d, want 403", response.Code)
	}
}

func TestUserEndpointNamesTheSignedInPerson(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t, nil)
	for _, testCase := range []struct {
		headers map[string]string
		want    string
	}{
		{map[string]string{forwardedUserHeader: "sub-a", forwardedUsernameHeader: "alice", forwardedEmailHeader: "a@example.test"},
			`{"userId":"sub-a","displayName":"alice","operator":false}`},
		{map[string]string{forwardedUserHeader: "sub-a", forwardedEmailHeader: "a@example.test"},
			`{"userId":"sub-a","displayName":"a@example.test","operator":false}`},
		{map[string]string{forwardedUserHeader: "operator-1"},
			`{"userId":"operator-1","displayName":"operator-1","operator":true}`},
	} {
		testCase.headers["Host"] = "localhost:8787"
		response := serve(t, handler, http.MethodGet, "/api/server/user", "", testCase.headers)
		if got := strings.TrimSpace(response.Body.String()); response.Code != http.StatusOK || got != testCase.want {
			t.Errorf("user = %d %s, want %s", response.Code, got, testCase.want)
		}
	}
}

func TestOperatorPagesRefuseOtherPeople(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t, nil)
	cases := []struct {
		method, target string
		operatorOnly   bool
	}{
		{http.MethodGet, "/api/server/settings/scanner", true},
		{http.MethodPut, "/api/server/settings/scanner", true},
		{http.MethodGet, "/api/logs", true},
		{http.MethodDelete, "/api/logs", true},
		{http.MethodGet, "/api/logs/network", true},
		{http.MethodGet, "/api/logs/network/abc", true},
		{http.MethodGet, "/api/logs/network/abc/body/request", true},
		{http.MethodPut, "/api/openings/survey", true},
		{http.MethodPost, "/api/logs/client", false},
		{http.MethodGet, "/api/openings", false},
		{http.MethodGet, "/api/state", false},
		{http.MethodGet, "/api/server/settings/hooks", false},
	}
	for _, testCase := range cases {
		body := ""
		if testCase.method == http.MethodPut {
			body = `{}`
		}
		ordinary := serve(t, handler, testCase.method, testCase.target, body, map[string]string{"Host": "localhost:8787", forwardedUserHeader: "sub-b"})
		if wantForbidden := testCase.operatorOnly; (ordinary.Code == http.StatusForbidden) != wantForbidden {
			t.Errorf("%s %s by an ordinary person = %d, operator only = %t", testCase.method, testCase.target, ordinary.Code, testCase.operatorOnly)
		}
		operator := serve(t, handler, testCase.method, testCase.target, body, map[string]string{"Host": "localhost:8787"})
		if operator.Code == http.StatusForbidden || operator.Code == http.StatusUnauthorized {
			t.Errorf("%s %s by an operator = %d", testCase.method, testCase.target, operator.Code)
		}
	}
}

func TestEachPersonReachesOnlyTheirOwnSession(t *testing.T) {
	t.Parallel()
	sessions := &fakeSessions{prepare: func(session *fakeSession) {
		owner := session.userID
		session.application = http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			writer.Header().Set("X-Test-Path", request.URL.Path)
			_, _ = io.WriteString(writer, owner)
		})
	}}
	handler := newTestHandler(t, func(options *Options) { options.Sessions = sessions })
	for _, user := range []string{"sub-a", "sub-b"} {
		// A ?user= naming somebody else changes nothing.
		response := serve(t, handler, http.MethodGet, "/api/state?user=sub-c", "", map[string]string{"Host": "localhost:8787", forwardedUserHeader: user})
		if reached := response.Body.String() + " " + response.Header().Get("X-Test-Path"); reached != user+" /api/state" {
			t.Errorf("%s reached %q", user, reached)
		}
	}
	saved := serve(t, handler, http.MethodPut, "/api/server/settings/hooks", `{"webhooks":[{"id":"a"}]}`,
		map[string]string{"Host": "localhost:8787", forwardedUserHeader: "sub-a"})
	if saved.Code != http.StatusOK {
		t.Fatalf("save hooks = %d", saved.Code)
	}
	if got := sessions.session("sub-b").hooks.saved; len(got) != 0 {
		t.Fatalf("sub-a's hook settings reached sub-b: %v", got)
	}
}

func TestBrowserViewReachesOnlyTheRequestingPersonsDisplay(t *testing.T) {
	t.Parallel()
	upstream := func(name string) *url.URL {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			if request.Header.Get(forwardedUserHeader) != "" {
				t.Errorf("display %s learned who looks at it", name)
			}
			writer.Header().Set("X-Test-Path", request.URL.Path)
			_, _ = io.WriteString(writer, name)
		}))
		t.Cleanup(server.Close)
		target, err := url.Parse(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		return target
	}
	targets := map[string]*url.URL{"sub-a": upstream("display-a"), "sub-b": upstream("display-b")}
	sessions := &fakeSessions{prepare: func(session *fakeSession) { session.view = targets[session.userID] }}
	handler := newTestHandler(t, func(options *Options) { options.BrowserView, options.Sessions = true, sessions })
	for user, want := range map[string]string{"sub-a": "display-a /vnc.html", "sub-b": "display-b /vnc.html"} {
		response := serve(t, handler, http.MethodGet, "/browser/vnc.html", "", map[string]string{"Host": "localhost:8787", forwardedUserHeader: user})
		if reached := response.Body.String() + " " + response.Header().Get("X-Test-Path"); reached != want {
			t.Errorf("%s's remote view = %q, want %q", user, reached, want)
		}
	}
	if releases := sessions.session("sub-a").releases; releases != 1 {
		t.Fatalf("display leases released = %d, want 1", releases)
	}
	// Somebody without a display gets none, not somebody else's.
	response := serve(t, handler, http.MethodGet, "/browser/vnc.html", "", map[string]string{"Host": "localhost:8787", forwardedUserHeader: "sub-c"})
	if response.Code != http.StatusBadGateway {
		t.Fatalf("remote view without a display = %d %q", response.Code, response.Body.String())
	}
}

func TestChangeStreamCarriesOnlyThePersonsOwnEvents(t *testing.T) {
	t.Parallel()
	changes := NewChanges()
	server := httptest.NewServer(newTestHandler(t, func(options *Options) { options.Changes = changes }))
	t.Cleanup(server.Close)
	open := func(user string) *bufio.Reader {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/server/changes", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set(forwardedUserHeader, user)
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = response.Body.Close() })
		reader := bufio.NewReader(response.Body)
		if line, err := reader.ReadString('\n'); err != nil || line != ": connected\n" {
			t.Fatalf("stream of %s = %q, %v", user, line, err)
		}
		_, _ = reader.ReadString('\n')
		return reader
	}
	streamA, streamB := open("sub-a"), open("sub-b")
	changes.Emit("sub-a", "private:a")
	changes.Emit("", "data:changed")
	next := func(reader *bufio.Reader) string {
		lines := make(chan string, 1)
		go func() {
			line, _ := reader.ReadString('\n')
			_, _ = reader.ReadString('\n')
			_, _ = reader.ReadString('\n')
			lines <- strings.TrimSpace(line)
		}()
		select {
		case line := <-lines:
			return line
		case <-time.After(5 * time.Second):
			t.Fatal("no event arrived")
			return ""
		}
	}
	if got := next(streamA); got != "event: private:a" {
		t.Fatalf("sub-a's first event = %q", got)
	}
	if got := next(streamA); got != "event: data:changed" {
		t.Fatalf("sub-a's second event = %q", got)
	}
	// sub-b hears the shared change and nothing of sub-a's.
	if got := next(streamB); got != "event: data:changed" {
		t.Fatalf("sub-b's first event = %q, want only the shared change", got)
	}
}

func TestIdentityIsCarriedInTheRequestContext(t *testing.T) {
	t.Parallel()
	var seen Identity
	sessions := &fakeSessions{prepare: func(session *fakeSession) {
		session.application = http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
			seen, _ = IdentityFrom(request.Context())
		})
	}}
	handler := newTestHandler(t, func(options *Options) { options.Sessions = sessions })
	serve(t, handler, http.MethodGet, "/api/state", "", map[string]string{
		"Host": "localhost:8787", forwardedUserHeader: " sub-a ", forwardedUsernameHeader: "Alice\x07",
	})
	encoded, _ := json.Marshal(seen)
	if seen.ID != "sub-a" || seen.Name != "Alice" || seen.Operator {
		t.Fatalf("identity = %s", encoded)
	}
	if _, ok := IdentityFrom(t.Context()); ok {
		t.Fatal("a context without a person carried an identity")
	}
}
