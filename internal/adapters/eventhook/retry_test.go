package eventhook

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
)

// answeringHook serves the given statuses in turn and the last one from
// then on. It returns a dispatcher with short waits that delivers to it.
func answeringHook(t *testing.T, header http.Header, statuses ...int) (*Dispatcher, *atomic.Int32, chan Failure) {
	t.Helper()
	calls := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		call := int(calls.Add(1))
		for name, values := range header {
			writer.Header()[name] = values
		}
		writer.WriteHeader(statuses[min(call, len(statuses))-1])
	}))
	t.Cleanup(server.Close)
	dispatcher := New(&http.Client{})
	t.Cleanup(dispatcher.Close)
	dispatcher.retryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	failures := make(chan Failure, 4)
	dispatcher.SetFailureHandler(func(failure Failure) { failures <- failure })
	if err := dispatcher.Configure([]*clientpb.WebhookTarget{targetForTest("hook", "Hook", server.URL, "", nil)}); err != nil {
		t.Fatal(err)
	}
	return dispatcher, calls, failures
}

func TestDeliveryIsRepeatedOnlyWhileItCanHelp(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		header   http.Header
		statuses []int
		calls    int32
		failure  string
	}{
		"delivered at once":              {statuses: []int{204}, calls: 1},
		"recovers after two errors":      {statuses: []int{502, 429, 204}, calls: 3},
		"stays down":                     {statuses: []int{503}, calls: 4, failure: "webhook returned HTTP 503"},
		"refused":                        {statuses: []int{404}, calls: 1, failure: "webhook returned HTTP 404"},
		"refused after an error":         {statuses: []int{500, 401}, calls: 2, failure: "webhook returned HTTP 401"},
		"asks for a wait past the limit": {header: http.Header{"Retry-After": {"60"}}, statuses: []int{429}, calls: 1, failure: "webhook returned HTTP 429"},
		"asks for a short wait":          {header: http.Header{"Retry-After": {"0.05"}}, statuses: []int{429, 204}, calls: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dispatcher, calls, failures := answeringHook(t, test.header, test.statuses...)
			if err := dispatcher.Publish(t.Context(), eventForTest("event", "", "failed", "", false)); err != nil {
				t.Fatal(err)
			}
			if test.failure != "" {
				select {
				case failure := <-failures:
					if failure.Err.Error() != test.failure {
						t.Fatalf("failure = %q, want %q", failure.Err, test.failure)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("the failure was not reported")
				}
			}
			deadline := time.Now().Add(5 * time.Second)
			for calls.Load() < test.calls && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			// Another attempt or report would come within a few milliseconds.
			time.Sleep(50 * time.Millisecond)
			if calls.Load() != test.calls || len(failures) != 0 {
				t.Fatalf("attempts/extra failures = %d/%d, want %d/0", calls.Load(), len(failures), test.calls)
			}
		})
	}
}

func TestAWaitingRetryDoesNotDelayTheNextEvent(t *testing.T) {
	t.Parallel()
	dispatcher, calls, failures := answeringHook(t, nil, http.StatusBadGateway, http.StatusNoContent)
	dispatcher.retryDelays = []time.Duration{10 * time.Second}
	for _, id := range []string{"first", "second"} {
		if err := dispatcher.Publish(t.Context(), eventForTest(id, "", "failed", "", false)); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatal("the second event waited for the first one's retry")
		}
		time.Sleep(time.Millisecond)
	}
	dispatcher.Close()
	select {
	case failure := <-failures:
		if failure.Event.GetId() != "first" {
			t.Fatalf("failed event = %q, want the first", failure.Event.GetId())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("closing did not report the delivery that was still waiting")
	}
}

type failingResolver struct{ calls atomic.Int32 }

func (resolver *failingResolver) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	resolver.calls.Add(1)
	return nil, errors.New("no such host")
}

func TestUnresolvedAndUnreachableHooksAreRetried(t *testing.T) {
	t.Parallel()
	dispatcher, _, _ := answeringHook(t, nil, http.StatusNoContent)
	resolver := &failingResolver{}
	dispatcher.resolver = resolver
	deadline := time.Now().Add(time.Minute)
	target := targetForTest("hook", "Hook", "https://hooks.example.com/secret", "", nil)
	event := eventForTest("event", "", "failed", "", false)
	err := dispatcher.attempt(target, event, deadline)
	if err == nil || !retryable(err) || dispatcher.retry(target, event, deadline, err) == nil || resolver.calls.Load() != 4 {
		t.Fatalf("unresolved hook: error = %v after %d lookups, want three more after the first", err, resolver.calls.Load())
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	err = dispatcher.attempt(targetForTest("hook", "Hook", closed.URL+"/secret", "", nil), event, deadline)
	if err == nil || !retryable(err) || err.Error() != "webhook request failed" {
		t.Fatalf("unreachable hook: error = %v, want a retryable one without the URL", err)
	}
}

func TestARequestTheReceiverGotIsNotSentAgain(t *testing.T) {
	t.Parallel()
	calls := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		calls.Add(1)
		if request.URL.Path == "/drops" {
			panic(http.ErrAbortHandler)
		}
		// The server notices that the sender left only after reading the body.
		_, _ = io.Copy(io.Discard, request.Body)
		<-request.Context().Done()
	}))
	t.Cleanup(server.Close)
	dispatcher := New(&http.Client{Timeout: 100 * time.Millisecond})
	t.Cleanup(dispatcher.Close)
	dispatcher.retryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	event, deadline := eventForTest("event", "", "failed", "", false), time.Now().Add(time.Minute)
	for path, want := range map[string]int32{"/slow": 1, "/drops": 3} {
		calls.Store(0)
		target := targetForTest("hook", "Hook", server.URL+path, "", nil)
		err := dispatcher.retry(target, event, deadline, dispatcher.attempt(target, event, deadline))
		if err == nil || err.Error() != "webhook request failed" || calls.Load() != want {
			t.Errorf("%s: %d requests and error %v, want %d requests", path, calls.Load(), err, want)
		}
	}
	// The connection is never made, so the receiver cannot have the request.
	target := targetForTest("hook", "Hook", "https://hooks.example.com/secret", "", nil)
	dispatcher.resolver = fixedResolver{addresses: []net.IPAddr{{IP: net.IPv4(8, 8, 8, 8)}}}
	dispatcher.dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err := dispatcher.attempt(target, event, deadline); !retryable(err) {
		t.Errorf("a connection that timed out: error = %v, want a retryable one", err)
	}
}

func TestRetryAfterReadsSecondsAndDates(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	for value, want := range map[string]time.Duration{
		"": 0, "soon": 0, "-1": 0, "NaN": 0, "2": 2 * time.Second, "0.25": 250 * time.Millisecond,
		"1e300": time.Hour, "Tue, 22 Dec 2026 03:00:07 GMT": 7 * time.Second, "Tue, 22 Dec 2026 02:59:00 GMT": 0,
	} {
		if got := retryAfter(value, now); got != want {
			t.Errorf("retryAfter(%q) = %v, want %v", value, got, want)
		}
	}
}
