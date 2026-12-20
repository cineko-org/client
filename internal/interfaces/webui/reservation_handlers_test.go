package webui

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/application"
	"github.com/cineko-org/client/internal/testsupport/memoryrepo"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
)

func TestOnlyAnUnpaidSeatHoldThatHasEndedCanBeRemoved(t *testing.T) {
	ctx := t.Context()
	pending := clientpb.MonitorState_builder{Pending: clientpb.MonitorPending_builder{}.Build()}.Build()
	triggered := clientpb.MonitorState_builder{Triggered: clientpb.MonitorTriggered_builder{}.Build()}.Build()
	unknown := clientpb.MonitorState_builder{PaymentUnknown: clientpb.MonitorPaymentUnknown_builder{}.Build()}.Build()
	tests := []struct {
		name string
		// monitorState is the state of the monitor that made the hold; nil
		// means that monitor no longer exists.
		monitorState *clientpb.MonitorState
		// held says whether the monitor still points at the reservation.
		held     bool
		booked   bool
		user     string
		revision int64
		status   int
	}{
		{name: "hold whose monitor went back to watching", monitorState: pending, user: "owner", status: http.StatusOK},
		{name: "hold whose monitor was deleted", user: "owner", status: http.StatusOK},
		{name: "hold whose payment window is open", monitorState: triggered, held: true, user: "owner", status: http.StatusConflict},
		{name: "hold whose payment outcome is unknown", monitorState: unknown, held: true, user: "owner", status: http.StatusConflict},
		{name: "monitor holding seats for a later reservation", monitorState: triggered, user: "owner", status: http.StatusOK},
		{name: "paid booking", monitorState: pending, booked: true, user: "owner", status: http.StatusConflict},
		{name: "another user's hold", monitorState: pending, user: "someone-else", status: http.StatusNotFound},
		{name: "revision from before another change", monitorState: pending, user: "owner", revision: 7, status: http.StatusConflict},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := memoryrepo.New()
			reservationID := ""
			if test.held {
				reservationID = "hold"
			}
			monitor := monitorProtoFixture("", "", "", nil, test.monitorState, reservationID)
			if test.monitorState != nil {
				if err := store.PutMonitor(ctx, resourceFromMonitor(monitor)); err != nil {
					t.Fatal(err)
				}
			}
			reservation := reservationProtoFixture("hold", "owner", monitor.GetId())
			if test.booked {
				reservation.SetBooked(clientpb.ReservationBooked_builder{}.Build())
			}
			if err := store.PutReservation(ctx, resourceFromReservation(reservation)); err != nil {
				t.Fatal(err)
			}
			server := &Server{
				repository: store, rootContext: ctx, ids: &webAtomicIDs{},
				clock: webTestClock{time.Date(2026, 12, 20, 21, 0, 0, 0, time.UTC)},
			}
			body := fmt.Sprintf(`{"mutation":{"commandId":"delete","expectedRevision":"%d"},"userId":%q,"kind":{"reservation":{}},"id":"hold"}`,
				test.revision, test.user)
			response := httptest.NewRecorder()
			server.apiRoutes().ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodDelete, "/api/reservations", strings.NewReader(body)))
			if response.Code != test.status {
				t.Fatalf("status/body = %d/%s, want %d", response.Code, response.Body.String(), test.status)
			}
			_, err := store.GetReservation(ctx, "hold")
			if removed := errors.Is(err, application.ErrNotFound); removed != (test.status == http.StatusOK) {
				t.Fatalf("record removed = %t (%v), want it to follow status %d", removed, err, test.status)
			}
		})
	}
}
