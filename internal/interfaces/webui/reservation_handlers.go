package webui

import (
	"context"
	"fmt"
	"net/http"

	"github.com/cineko-org/client/internal/application"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
)

// deleteReservation removes the record of a seat hold that ended without a
// payment. A booking keeps its record, and so does a hold whose monitor still
// waits for the payment or its outcome.
func (server *Server) deleteReservation(writer http.ResponseWriter, request *http.Request) {
	input := &clientpb.WebUIResourceDeletion{}
	if !decodeProtoJSON(server, writer, request, input) {
		return
	}
	ctx := request.Context()
	resource, err := server.repository.GetReservation(ctx, input.GetId())
	reservation := resource.GetReservation()
	if err != nil || reservation == nil || reservation.GetUserId() != input.GetUserId() {
		server.writeError(writer, application.ErrNotFound)
		return
	}
	if resource.GetIdentity().GetRevision() != input.GetMutation().GetExpectedRevision() {
		server.writeError(writer, application.ErrConflict)
		return
	}
	if reservation.GetPrepared() == nil {
		server.writeError(writer, fmt.Errorf("%w: only a seat hold that was never paid for can be removed", application.ErrConflict))
		return
	}
	if server.monitorAwaitsPayment(request, reservation) {
		server.writeError(writer, fmt.Errorf("%w: the monitor still waits for this payment", application.ErrConflict))
		return
	}
	if err := server.repository.DeleteReservation(ctx, reservation.GetId()); err != nil {
		server.writeError(writer, err)
		return
	}
	writeProtoJSON(writer, http.StatusOK, actionStatus(false))
}

// monitorAwaitsPayment reports whether the reservation's monitor is still in
// a payment state that points at it.
func (server *Server) monitorAwaitsPayment(request *http.Request, reservation *clientpb.Reservation) bool {
	job, err := server.repository.GetMonitor(request.Context(), reservation.GetMonitorId())
	monitor := job.GetMonitor()
	if err != nil || monitor == nil || monitor.GetReservationId() != reservation.GetId() {
		return false
	}
	return monitor.GetState().GetTriggered() != nil || monitor.GetState().GetPaymentUnknown() != nil
}

// bookingIdentified refuses a booking that a person paid for in the payment
// window: Cineko knows no booking number for it. CGV's list would then be
// searched by movie title alone, which may find another booking.
func (server *Server) bookingIdentified(ctx context.Context, reservationID string) bool {
	resource, err := server.repository.GetReservation(ctx, reservationID)
	reservation := resource.GetReservation()
	return err != nil || reservation.GetBooked() == nil || reservation.GetBookingNumber() != ""
}
