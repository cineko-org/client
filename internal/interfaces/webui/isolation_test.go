package webui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	localstore "github.com/cineko-org/client/internal/adapters/storage/local"
	"github.com/cineko-org/client/internal/platform"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	commonpb "github.com/cineko-org/contracts/v3/gen/go/cineko/common"
	"google.golang.org/protobuf/encoding/protojson"
)

// newPersonServer is the server of one person over their view of store.
func newPersonServer(t *testing.T, store *localstore.Store, userID string) http.Handler {
	t.Helper()
	server, err := New(Dependencies{
		Repository: store.ForUser(userID),
		Factory: func(context.Context, bool, AutomationPurpose, string) (Automation, error) {
			return nil, errors.New("no browser in this test")
		},
		IDs: &webAtomicIDs{}, Clock: webTestClock{time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)}, Waiter: platform.Waiter{},
		UserID: userID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return server.apiRoutes()
}

func call(t *testing.T, handler http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func storedResource(t *testing.T, store *localstore.Store, put func(*localstore.UserStore, *clientpb.Resource) error, owner string, resource *clientpb.Resource) {
	t.Helper()
	revision := int64(0)
	resource.SetIdentity(commonpb.ResourceIdentity_builder{Id: resourceID(resource), Revision: &revision}.Build())
	if err := put(store.ForUser(owner), resource); err != nil {
		t.Fatal(err)
	}
}

func resourceID(resource *clientpb.Resource) *string {
	for _, id := range []string{
		resource.GetPreset().GetId(), resource.GetMonitor().GetId(), resource.GetReservation().GetId(), resource.GetAppEvent().GetId(),
	} {
		if id != "" {
			return &id
		}
	}
	return nil
}

func TestPersonCannotReachAnotherPersonsRecordsThroughTheAPI(t *testing.T) {
	t.Parallel()
	store, err := localstore.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	alice, bob := "sub-a", "sub-b"
	presetID, monitorID, reservationID, eventID, name := "preset-a", "monitor-a", "reservation-a", "event-a", "Alice's seats"
	storedResource(t, store, func(view *localstore.UserStore, value *clientpb.Resource) error { return view.PutPreset(ctx, value) }, alice,
		clientpb.Resource_builder{Preset: clientpb.Preset_builder{Id: &presetID, UserId: &alice, Name: &name}.Build()}.Build())
	storedResource(t, store, func(view *localstore.UserStore, value *clientpb.Resource) error { return view.PutMonitor(ctx, value) }, alice,
		clientpb.Resource_builder{Monitor: clientpb.Monitor_builder{
			Id: &monitorID, UserId: &alice, PresetId: &presetID,
			State: clientpb.MonitorState_builder{Stopped: clientpb.MonitorStopped_builder{}.Build()}.Build(),
		}.Build()}.Build())
	storedResource(t, store, func(view *localstore.UserStore, value *clientpb.Resource) error {
		return view.PutReservation(ctx, value)
	}, alice,
		clientpb.Resource_builder{Reservation: clientpb.Reservation_builder{
			Id: &reservationID, UserId: &alice, MonitorId: &monitorID, Prepared: clientpb.ReservationPrepared_builder{}.Build(),
		}.Build()}.Build())
	kind, message := "monitor.completed", "Alice's seats are held"
	storedResource(t, store, func(view *localstore.UserStore, value *clientpb.Resource) error { return view.PutAppEvent(ctx, value) }, alice,
		clientpb.Resource_builder{AppEvent: clientpb.AppEvent_builder{
			Id: &eventID, UserId: &alice, Kind: &kind, Message: &message, Success: clientpb.EventSuccess_builder{}.Build(),
		}.Build()}.Build())

	handler := newPersonServer(t, store, bob)
	// Bob names Alice everywhere a request carries a user id: the server
	// answers for Bob, who has none of these records.
	for _, testCase := range []struct {
		name, method, target, body string
		want                       int
	}{
		{"update preset", http.MethodPut, "/api/presets",
			`{"mutation":{"commandId":"cmd-1","expectedRevision":"1"},"preset":{"id":"preset-a","userId":"sub-a","name":"taken","theaterId":"t","auditoriumId":"a"}}`, http.StatusNotFound},
		{"delete preset", http.MethodDelete, "/api/presets",
			`{"mutation":{"commandId":"cmd-1","expectedRevision":"1"},"userId":"sub-a","kind":{"preset":{}},"id":"preset-a"}`, http.StatusNotFound},
		{"update monitor", http.MethodPut, "/api/monitors",
			`{"mutation":{"commandId":"cmd-1","expectedRevision":"1"},"monitor":{"id":"monitor-a","userId":"sub-a","presetId":"preset-a","seatCount":1,"seatType":"일반","state":{"stopped":{}}}}`, http.StatusNotFound},
		{"delete monitor", http.MethodDelete, "/api/monitors",
			`{"mutation":{"commandId":"cmd-1","expectedRevision":"1"},"userId":"sub-a","kind":{"monitor":{}},"id":"monitor-a"}`, http.StatusNotFound},
		{"stop monitor", http.MethodPost, "/api/monitors/stop", `{"monitor":{"id":"monitor-a","userId":"sub-a","seatCount":1,"seatType":"일반"}}`, http.StatusNotFound},
		{"retry monitor", http.MethodPost, "/api/monitors/retry", `{"monitor":{"id":"monitor-a","userId":"sub-a","seatCount":1,"seatType":"일반"}}`, http.StatusNotFound},
		{"delete reservation", http.MethodDelete, "/api/reservations",
			`{"mutation":{"commandId":"cmd-1","expectedRevision":"1"},"userId":"sub-a","kind":{"reservation":{}},"id":"reservation-a"}`, http.StatusNotFound},
		{"read events", http.MethodPost, "/api/events/read", `{"userId":"sub-a"}`, http.StatusOK},
		{"clear events", http.MethodDelete, "/api/events", `{"userId":"sub-a"}`, http.StatusOK},
	} {
		response := call(t, handler, testCase.method, testCase.target, testCase.body)
		if response.Code != testCase.want {
			t.Errorf("%s = %d %s, want %d", testCase.name, response.Code, response.Body.String(), testCase.want)
		}
	}

	state := call(t, handler, http.MethodGet, "/api/state?user=sub-a", "")
	decoded := &clientpb.WebUIState{}
	if err := protojson.Unmarshal(state.Body.Bytes(), decoded); err != nil || decoded.GetUserId() != bob || len(decoded.GetResources()) != 0 {
		t.Fatalf("bob's state = %s, %v", state.Body.String(), err)
	}
	events := call(t, handler, http.MethodGet, "/api/events?user=sub-a", "")
	if strings.Contains(events.Body.String(), "Alice") {
		t.Fatalf("bob's events = %s", events.Body.String())
	}
	created := call(t, handler, http.MethodPost, "/api/events", `{"userId":"sub-a","kind":"ui.feedback","message":"from bob","info":{}}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("bob's event = %d %s", created.Code, created.Body.String())
	}

	// Alice's records are untouched, and the event Bob wrote is his.
	view := store.ForUser(alice)
	for name, get := range map[string]func() (*clientpb.Resource, error){
		"preset":      func() (*clientpb.Resource, error) { return view.GetPreset(ctx, presetID) },
		"monitor":     func() (*clientpb.Resource, error) { return view.GetMonitor(ctx, monitorID) },
		"reservation": func() (*clientpb.Resource, error) { return view.GetReservation(ctx, reservationID) },
	} {
		if value, err := get(); err != nil || value.GetIdentity().GetRevision() != 1 {
			t.Errorf("alice's %s = %v, %v", name, value, err)
		}
	}
	aliceEvents, err := view.ListAppEvents(ctx, alice, 0)
	if err != nil || len(aliceEvents) != 1 || aliceEvents[0].GetAppEvent().GetReadAt() != nil {
		t.Fatalf("alice's events = %v, %v", aliceEvents, err)
	}
	bobEvents, err := store.ForUser(bob).ListAppEvents(ctx, bob, 0)
	if err != nil || len(bobEvents) != 1 || bobEvents[0].GetAppEvent().GetMessage() != "from bob" {
		t.Fatalf("bob's events = %v, %v", bobEvents, err)
	}
	// Alice herself still reaches her records through her own server.
	own := call(t, newPersonServer(t, store, alice), http.MethodGet, "/api/state", "")
	if !strings.Contains(own.Body.String(), "Alice's seats") {
		t.Fatalf("alice's state = %s", own.Body.String())
	}
}
