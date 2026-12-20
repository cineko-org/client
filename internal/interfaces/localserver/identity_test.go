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
}

func TestOnlyACanonicalAccountIDSignsIn(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t, func(options *Options) { options.DevUser = "developer" })
	for _, id := range []string{
		"sub-a",
		strings.ToUpper(userA),
		" " + userA,
		userA + " ",
		"{" + userA + "}",
		"urn:uuid:" + userA,
		strings.ReplaceAll(userA, "-", ""),
		userA[:len(userA)-1],
		userA + "0",
		userA[:35] + "g",
		strings.Repeat("x", maximumUserIDLength+1),
		"user\x00b",
		"developer",
	} {
		response := serve(t, handler, http.MethodGet, "/api/state", "", map[string]string{"Host": "localhost:8787", forwardedUserHeader: id})
		if response.Code != http.StatusUnauthorized {
			t.Errorf("user id %q = %d, want 401", id, response.Code)
		}
	}
	// Two ids are not one person, even if one of them is well formed.
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/state", nil)
	request.Host = "localhost:8787"
	request.Header.Add(forwardedUserHeader, userA)
	request.Header.Add(forwardedUserHeader, userB)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("two user ids = %d, want 401", recorder.Code)
	}
	if response := serve(t, handler, http.MethodGet, "/api/state", "", map[string]string{"Host": "localhost:8787", forwardedUserHeader: userA}); response.Code != http.StatusOK {
		t.Fatalf("canonical user id = %d, want 200", response.Code)
	}
}

func TestOperatePermissionMakesAnOperator(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t, nil)
	for groups, want := range map[string]bool{
		"operate":                true,
		"viewer,operate":         true,
		" viewer , operate ":     true,
		"operate,viewer":         true,
		"":                       false,
		"viewer":                 false,
		"OPERATE":                false,
		"operator":               false,
		"operates":               false,
		"cineko:operate":         false,
		"role:operate,viewer":    false,
		"operate-logs, operator": false,
	} {
		headers := map[string]string{"Host": "localhost:8787", forwardedUserHeader: userA, forwardedGroupsHeader: groups}
		response := serve(t, handler, http.MethodGet, "/api/server/user", "", headers)
		if got := strings.Contains(response.Body.String(), `"operator":true`); response.Code != http.StatusOK || got != want {
			t.Errorf("groups %q = %d %s, want operator %t", groups, response.Code, response.Body.String(), want)
		}
		logs := serve(t, handler, http.MethodGet, "/api/logs", "", headers)
		if (logs.Code != http.StatusForbidden) != want {
			t.Errorf("groups %q reading the logs = %d, want operator %t", groups, logs.Code, want)
		}
	}
	// The proxy may also send the permissions as separate header lines.
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/server/user", nil)
	request.Host = "localhost:8787"
	request.Header.Set(forwardedUserHeader, userA)
	request.Header.Add(forwardedGroupsHeader, "viewer")
	request.Header.Add(forwardedGroupsHeader, "operate")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if !strings.Contains(recorder.Body.String(), `"operator":true`) {
		t.Fatalf("operate on a second header line = %s", recorder.Body.String())
	}
}

func TestDevelopmentUserStandsInForTheSignInProxy(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t, func(options *Options) { options.DevUser = "developer" })
	response := serve(t, handler, http.MethodGet, "/api/server/user", "", map[string]string{"Host": "localhost:8787", forwardedUserHeader: ""})
	if response.Code != http.StatusOK ||
		strings.TrimSpace(response.Body.String()) != `{"userId":"developer","displayName":"developer","operator":true,"development":true}` {
		t.Fatalf("development user = %d %s", response.Code, response.Body.String())
	}
	// The proxy's person still wins when the headers are there, and is an
	// operator only with the permission.
	response = serve(t, handler, http.MethodGet, "/api/server/user", "", map[string]string{"Host": "localhost:8787", forwardedUserHeader: userB})
	if !strings.Contains(response.Body.String(), `"userId":"`+userB+`"`) || !strings.Contains(response.Body.String(), `"operator":false`) {
		t.Fatalf("signed-in person with a development user set = %s", response.Body.String())
	}
}

func TestLegacyOwnerCannotSignIn(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t, func(options *Options) { options.ReservedUserIDs = []string{"local", userC} })
	for id, want := range map[string]int{"local": http.StatusUnauthorized, userC: http.StatusForbidden} {
		response := serve(t, handler, http.MethodGet, "/api/state", "", map[string]string{"Host": "localhost:8787", forwardedUserHeader: id})
		if response.Code != want {
			t.Errorf("reserved id %q = %d, want %d", id, response.Code, want)
		}
	}
	handler = newTestHandler(t, func(options *Options) { options.ReservedUserIDs, options.DevUser = []string{"local"}, "local" })
	response := serve(t, handler, http.MethodGet, "/api/state", "", map[string]string{"Host": "localhost:8787", forwardedUserHeader: ""})
	if response.Code != http.StatusForbidden {
		t.Fatalf("legacy owner as the development user = %d, want 403", response.Code)
	}
}

func TestUserEndpointNamesTheSignedInPerson(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t, nil)
	for _, testCase := range []struct {
		headers map[string]string
		want    string
	}{
		{map[string]string{forwardedUserHeader: userA, forwardedUsernameHeader: "alice", forwardedEmailHeader: "a@example.test"},
			`{"userId":"` + userA + `","displayName":"alice","operator":false,"development":false}`},
		{map[string]string{forwardedUserHeader: userA, forwardedEmailHeader: "a@example.test"},
			`{"userId":"` + userA + `","displayName":"a@example.test","operator":false,"development":false}`},
		{map[string]string{forwardedUserHeader: userA, forwardedGroupsHeader: "operate"},
			`{"userId":"` + userA + `","displayName":"` + userA + `","operator":true,"development":false}`},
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
		ordinary := serve(t, handler, testCase.method, testCase.target, body, map[string]string{"Host": "localhost:8787", forwardedUserHeader: userB})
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
	for _, user := range []string{userA, userB} {
		// A ?user= naming somebody else changes nothing.
		response := serve(t, handler, http.MethodGet, "/api/state?user="+userC, "", map[string]string{"Host": "localhost:8787", forwardedUserHeader: user})
		if reached := response.Body.String() + " " + response.Header().Get("X-Test-Path"); reached != user+" /api/state" {
			t.Errorf("%s reached %q", user, reached)
		}
	}
	saved := serve(t, handler, http.MethodPut, "/api/server/settings/hooks", `{"webhooks":[{"id":"a"}]}`,
		map[string]string{"Host": "localhost:8787", forwardedUserHeader: userA})
	if saved.Code != http.StatusOK {
		t.Fatalf("save hooks = %d", saved.Code)
	}
	if got := sessions.session(userB).hooks.saved; len(got) != 0 {
		t.Fatalf("userA's hook settings reached userB: %v", got)
	}
}

func TestBrowserViewReachesOnlyTheRequestingPersonsDisplay(t *testing.T) {
	t.Parallel()
	upstream := func(name string) *url.URL {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			if request.Header.Get(forwardedUserHeader) != "" || request.Header.Get(forwardedGroupsHeader) != "" {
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
	targets := map[string]*url.URL{userA: upstream("display-a"), userB: upstream("display-b")}
	sessions := &fakeSessions{prepare: func(session *fakeSession) { session.view = targets[session.userID] }}
	handler := newTestHandler(t, func(options *Options) { options.BrowserView, options.Sessions = true, sessions })
	for user, want := range map[string]string{userA: "display-a /vnc.html", userB: "display-b /vnc.html"} {
		response := serve(t, handler, http.MethodGet, "/browser/vnc.html", "", map[string]string{"Host": "localhost:8787", forwardedUserHeader: user})
		if reached := response.Body.String() + " " + response.Header().Get("X-Test-Path"); reached != want {
			t.Errorf("%s's remote view = %q, want %q", user, reached, want)
		}
	}
	if releases := sessions.session(userA).releases; releases != 1 {
		t.Fatalf("display leases released = %d, want 1", releases)
	}
	// Somebody without a display gets none, not somebody else's.
	response := serve(t, handler, http.MethodGet, "/browser/vnc.html", "", map[string]string{"Host": "localhost:8787", forwardedUserHeader: userC})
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
	streamA, streamB := open(userA), open(userB)
	changes.Emit(userA, "private:a")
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
		t.Fatalf("userA's first event = %q", got)
	}
	if got := next(streamA); got != "event: data:changed" {
		t.Fatalf("userA's second event = %q", got)
	}
	// userB hears the shared change and nothing of userA's.
	if got := next(streamB); got != "event: data:changed" {
		t.Fatalf("userB's first event = %q, want only the shared change", got)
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
		"Host": "localhost:8787", forwardedUserHeader: userA, forwardedUsernameHeader: " Alice\x07 ",
	})
	encoded, _ := json.Marshal(seen)
	if seen.ID != userA || seen.Name != "Alice" || seen.Operator || seen.Development {
		t.Fatalf("identity = %s", encoded)
	}
	if _, ok := IdentityFrom(t.Context()); ok {
		t.Fatal("a context without a person carried an identity")
	}
}
