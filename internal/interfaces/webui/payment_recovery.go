package webui

import (
	"context"
	"time"

	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
)

// untouchedHoldRepository remembers which holds nobody has used the payment
// window for. The note must outlive the process: after a restart it is the
// only proof that nothing was paid.
type untouchedHoldRepository interface {
	PutUntouchedHold(ctx context.Context, monitorID, reservationID string, heldAt time.Time) error
	// UntouchedHoldSince returns when the seats were held, or the zero time
	// when nothing proves that the hold was left alone.
	UntouchedHoldSince(ctx context.Context, monitorID, reservationID string) (time.Time, error)
	DeleteUntouchedHold(ctx context.Context, monitorID string) error
}

func (server *Server) rememberUntouchedHold(monitorID string, session *paymentSession) {
	repository, ok := server.repository.(untouchedHoldRepository)
	if !ok {
		return
	}
	if err := repository.PutUntouchedHold(server.lifetimeContext(), monitorID, session.reservationID, session.heldAt); err != nil {
		server.recordMaintenanceFailure("payment-hold:"+monitorID, err)
	}
}

// forgetUntouchedHold reports whether no note about the hold is left.
func (server *Server) forgetUntouchedHold(monitorID string) bool {
	repository, ok := server.repository.(untouchedHoldRepository)
	if !ok {
		return true
	}
	if err := repository.DeleteUntouchedHold(context.WithoutCancel(server.lifetimeContext()), monitorID); err != nil {
		server.recordMaintenanceFailure("payment-hold:"+monitorID, err)
		return false
	}
	return true
}

// recoverPaymentHolds settles the holds whose payment window went away with
// the previous process. Their monitors would otherwise wait for it forever.
func (server *Server) recoverPaymentHolds(ctx context.Context) {
	if server.userID == "" {
		return
	}
	monitors, err := server.repository.ListMonitorsByUser(ctx, server.userID)
	if err != nil {
		server.recordMaintenanceFailure("payment-recovery", err)
		return
	}
	for _, resource := range monitors {
		if monitor := resource.GetMonitor(); monitor.GetState().GetTriggered() != nil && !server.hasPaymentSession(monitor.GetId()) {
			server.recoverPaymentHold(ctx, monitor)
		}
	}
}

func (server *Server) recoverPaymentHold(ctx context.Context, monitor *clientpb.Monitor) {
	monitorID := monitor.GetId()
	session := &paymentSession{reservationID: monitor.GetReservationId(), userID: monitor.GetUserId()}
	heldAt := server.untouchedHoldSince(ctx, monitorID, session.reservationID)
	if heldAt.IsZero() {
		server.settleHold(ctx, monitorID, session, paymentUnknownState(), appWarningEvent(session.userID, paymentExpiredEventKind,
			server.paymentUnknownMessage("Cineko가 다시 시작되어 결제 화면이 닫혔습니다.")))
		return
	}
	wait := min(heldAt.Add(unattendedHoldLimit).Sub(server.clock.Now()), unattendedHoldLimit)
	if wait <= 0 {
		server.resumeInterruptedHold(ctx, monitorID, session)
		return
	}
	// Until CGV gives the seats back, looking for them again is pointless.
	timer := time.AfterFunc(wait, func() { server.resumeInterruptedHold(ctx, monitorID, session) })
	context.AfterFunc(ctx, func() { timer.Stop() })
}

func (server *Server) untouchedHoldSince(ctx context.Context, monitorID, reservationID string) time.Time {
	repository, ok := server.repository.(untouchedHoldRepository)
	if !ok {
		return time.Time{}
	}
	heldAt, err := repository.UntouchedHoldSince(ctx, monitorID, reservationID)
	if err != nil {
		server.recordMaintenanceFailure("payment-recovery:"+monitorID, err)
		return time.Time{}
	}
	return heldAt
}

// resumeInterruptedHold sends a monitor back to watching unless a person has
// already done so.
func (server *Server) resumeInterruptedHold(ctx context.Context, monitorID string, session *paymentSession) {
	if ctx.Err() != nil {
		return
	}
	resource, err := server.repository.GetMonitor(ctx, monitorID)
	if err != nil {
		server.recordMaintenanceFailure("payment-recovery:"+monitorID, err)
		return
	}
	if monitor := resource.GetMonitor(); monitor.GetState().GetTriggered() == nil || monitor.GetReservationId() != session.reservationID {
		return
	}
	server.forgetUntouchedHold(monitorID)
	server.settleHold(ctx, monitorID, session, pendingMonitorState(), appWarningEvent(session.userID, paymentExpiredEventKind,
		"Cineko가 다시 시작되어 결제 화면이 닫혔고, 그동안 CGV가 좌석을 풀었습니다. 같은 조건으로 다시 찾습니다."))
}
