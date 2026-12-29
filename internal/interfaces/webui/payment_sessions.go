package webui

import (
	"context"
	"errors"
	"time"

	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
)

const (
	// paymentSessionTTL is how long the payment browser stays open.
	paymentSessionTTL = 15 * time.Minute
	// seatHoldWindow is how long CGV keeps confirmed seats for an account that
	// has not reached the payment page. On 2026-12-20 a hold on the IMAX hall
	// lapsed between 5 and 6.5 minutes after it was made.
	seatHoldWindow = 5 * time.Minute
	// unattendedHoldLimit is when a hold nobody has touched is given up. It lies
	// past the longest hold measured, so CGV has released the seats.
	unattendedHoldLimit = 7 * time.Minute
	// seatHoldExtension is how much longer CGV holds the seats once its offer
	// to extend the hold is accepted. It makes that offer once for each hold.
	seatHoldExtension = 5 * time.Minute
	// maxUnattendedHolds is how many holds in a row a monitor may lose to an
	// absent person before it stops. Without the bound it would take the same
	// seats again as soon as CGV frees them, for as long as nobody answers.
	maxUnattendedHolds = 2
	// unattendedStopReason marks a monitor that stopped for that reason.
	unattendedStopReason = "payment_unattended"
)

type paymentSession struct {
	automation    Automation
	reservationID string
	userID        string
	heldAt        time.Time
	timer         *time.Timer
	holdTimer     *time.Timer
	pageTimer     *time.Timer
	// touched is set once the durable note that nobody has used the payment
	// window is gone. Only the page timer's goroutine uses it.
	touched bool
	// extended is set once CGV's offer to hold the seats longer has been
	// accepted. Only the page timer's goroutine uses it.
	extended bool
}

// SetPaymentAttendance tells the server how to learn whether a person has
// used the payment window. With it, a hold nobody has touched is released after
// unattendedHoldLimit. Without it the server cannot rule out a payment in
// progress and keeps the window for paymentSessionTTL.
func (server *Server) SetPaymentAttendance(seenSince func(since time.Time) bool) {
	server.paymentMu.Lock()
	server.paymentAttendance = seenSince
	server.paymentMu.Unlock()
}

type paymentRetention interface {
	RetainPayment() error
}

type paymentFailureNotifier interface {
	PaymentFailure() <-chan struct{}
}

func (server *Server) retainPaymentSession(
	monitorID string,
	resource *clientpb.Resource,
	automation Automation,
) bool {
	reservation := resource.GetReservation()
	if reservation == nil {
		automation.Close()
		return false
	}
	if retention, ok := automation.(paymentRetention); ok {
		if err := retention.RetainPayment(); err != nil {
			automation.Close()
			server.recordMaintenanceFailure("payment-retention:"+monitorID, err)
			return false
		}
	}
	session := &paymentSession{
		automation: automation, reservationID: reservation.GetId(), userID: reservation.GetUserId(),
		heldAt: server.clock.Now(),
	}
	if server.attendance() != nil {
		server.rememberUntouchedHold(monitorID, session)
	}
	server.paymentMu.Lock()
	if server.paymentSessions == nil {
		server.paymentSessions = make(map[string]*paymentSession)
	}
	previous := server.paymentSessions[monitorID]
	server.paymentSessions[monitorID] = session
	session.timer = time.AfterFunc(paymentSessionTTL, func() {
		server.expirePaymentSession(monitorID, session)
	})
	if server.paymentAttendance != nil {
		session.holdTimer = time.AfterFunc(unattendedHoldLimit, func() {
			server.releaseUnattendedHold(monitorID, session)
		})
	}
	session.pageTimer = time.AfterFunc(paymentPageInterval, func() {
		server.followPayment(monitorID, session)
	})
	server.paymentMu.Unlock()
	closePaymentSession(previous)
	server.watchPaymentFailure(monitorID, session)
	if reporter, ok := automation.(interface{ PaymentPresentationError() error }); ok {
		if err := reporter.PaymentPresentationError(); err != nil {
			server.RecordLocalSystemEvent(appWarningEvent(session.userID, "payment.window_not_visible",
				"좌석은 확보했지만 결제 창을 표시하지 못했습니다. Chrome의 결제 탭을 직접 열어 주세요. 좌석 점유와 브라우저는 유지 중입니다."))
		}
	}
	return true
}

func (server *Server) watchPaymentFailure(monitorID string, expected *paymentSession) {
	notifier, ok := expected.automation.(paymentFailureNotifier)
	if !ok {
		return
	}
	failure := notifier.PaymentFailure()
	if failure == nil {
		return
	}
	go func() {
		select {
		case <-failure:
			if server.lifetimeContext().Err() != nil {
				// A stopping server closes its browsers. The next start
				// settles their holds.
				return
			}
			session := server.removePaymentSession(monitorID, expected)
			if session == nil {
				return
			}
			closePaymentSession(session)
			server.forgetUntouchedHold(monitorID)
			ctx := server.lifetimeContext()
			if err := server.finishPaymentAttempt(ctx, monitorID, session, paymentUnknownState()); err != nil {
				server.recordMaintenanceFailure("payment-crash:"+monitorID, err)
				server.refreshBookingDemand(ctx)
				return
			}
			server.refreshBookingDemand(ctx)
			server.addEvent(appErrorEvent(session.userID, "payment.browser_failed",
				"결제 화면이 종료되었습니다. CGV 예매 내역을 확인한 뒤 다시 시도하세요."))
		case <-server.lifetimeContext().Done():
		}
	}()
}

// PaymentSessionCount is how many held seats wait for their payment.
func (server *Server) PaymentSessionCount() int {
	server.paymentMu.Lock()
	defer server.paymentMu.Unlock()
	return len(server.paymentSessions)
}

func (server *Server) hasPaymentSession(monitorID string) bool {
	server.paymentMu.Lock()
	defer server.paymentMu.Unlock()
	return server.paymentSessions[monitorID] != nil
}

func (server *Server) abandonPaymentSession(ctx context.Context, monitorID string) (bool, error) {
	server.forgetUnattendedHolds(monitorID)
	session := server.removePaymentSession(monitorID, nil)
	if session == nil {
		job, err := server.repository.GetMonitor(ctx, monitorID)
		monitor := job.GetMonitor()
		if err != nil || monitor == nil || monitor.GetState().GetTriggered() == nil && monitor.GetState().GetPaymentUnknown() == nil || monitor.GetReservationId() == "" {
			return false, err
		}
		session = &paymentSession{reservationID: monitor.GetReservationId(), userID: monitor.GetUserId()}
	}
	closePaymentSession(session)
	server.forgetUntouchedHold(monitorID)
	server.signalExecutionAvailable()
	err := server.finishPaymentAttempt(ctx, monitorID, session, pendingMonitorState())
	server.refreshBookingDemand(ctx)
	return true, err
}

func (server *Server) countUnattendedHold(monitorID string) int {
	server.paymentMu.Lock()
	defer server.paymentMu.Unlock()
	if server.unattendedHolds == nil {
		server.unattendedHolds = make(map[string]int)
	}
	server.unattendedHolds[monitorID]++
	return server.unattendedHolds[monitorID]
}

// forgetUnattendedHolds starts the count over once a person has dealt with
// the monitor's payment window.
func (server *Server) forgetUnattendedHolds(monitorID string) {
	server.paymentMu.Lock()
	delete(server.unattendedHolds, monitorID)
	server.paymentMu.Unlock()
}

func (server *Server) finishPaymentAttempt(
	ctx context.Context,
	monitorID string,
	session *paymentSession,
	monitorState *clientpb.MonitorState,
) error {
	var result error
	if reservation, err := server.repository.GetReservation(ctx, session.reservationID); err != nil {
		result = errors.Join(result, err)
	} else if monitorState.GetBooked() != nil {
		result = errors.Join(result, server.markReservationBooked(ctx, reservation))
	}
	if monitorState == nil {
		return result
	}
	job, err := server.repository.GetMonitor(ctx, monitorID)
	if err != nil {
		return errors.Join(result, err)
	}
	monitor := job.GetMonitor()
	if monitor != nil && (monitor.GetState().GetTriggered() != nil || monitor.GetState().GetPaymentUnknown() != nil) &&
		monitor.GetReservationId() == session.reservationID {
		if monitorState.GetPaymentUnknown() == nil && monitorState.GetBooked() == nil {
			monitor.SetReservationId("")
		}
		monitor.SetState(monitorState)
		monitor.SetUpdatedAt(timestamp(server.clock.Now()))
		result = errors.Join(result, server.repository.PutMonitor(ctx, job))
	}
	return result
}

func (server *Server) markReservationBooked(ctx context.Context, resource *clientpb.Resource) error {
	now := timestamp(server.clock.Now())
	reservation := resource.GetReservation()
	reservation.SetBooked(clientpb.ReservationBooked_builder{}.Build())
	reservation.SetBookedAt(now)
	return server.repository.PutReservation(ctx, resource)
}

func (server *Server) removePaymentSession(monitorID string, expected *paymentSession) *paymentSession {
	server.paymentMu.Lock()
	defer server.paymentMu.Unlock()
	session := server.paymentSessions[monitorID]
	if session == nil || expected != nil && session != expected {
		return nil
	}
	delete(server.paymentSessions, monitorID)
	server.signalExecutionAvailable()
	return session
}

// closePaymentSessions closes every payment window of a stopping server. The
// monitors stay as they are: the next start settles them the same way after a
// clean stop and after a crash, when the notification can be delivered.
func (server *Server) closePaymentSessions() {
	server.paymentMu.Lock()
	sessions := server.paymentSessions
	server.paymentSessions = make(map[string]*paymentSession)
	server.paymentMu.Unlock()
	for monitorID, session := range sessions {
		if !server.holdUntouched(session) {
			server.forgetUntouchedHold(monitorID)
		}
		closePaymentSession(session)
	}
	server.signalExecutionAvailable()
}

func bookedMonitorState() *clientpb.MonitorState {
	return clientpb.MonitorState_builder{Booked: clientpb.MonitorBooked_builder{}.Build()}.Build()
}

func pendingMonitorState() *clientpb.MonitorState {
	return clientpb.MonitorState_builder{Pending: clientpb.MonitorPending_builder{}.Build()}.Build()
}

func stoppedMonitorState(reason string) *clientpb.MonitorState {
	return clientpb.MonitorState_builder{Stopped: clientpb.MonitorStopped_builder{Reason: &reason}.Build()}.Build()
}

func paymentUnknownState() *clientpb.MonitorState {
	return clientpb.MonitorState_builder{PaymentUnknown: clientpb.MonitorPaymentUnknown_builder{}.Build()}.Build()
}

func closePaymentSession(session *paymentSession) {
	if session == nil {
		return
	}
	for _, timer := range []*time.Timer{session.timer, session.holdTimer, session.pageTimer} {
		if timer != nil {
			timer.Stop()
		}
	}
	if session.automation != nil {
		session.automation.Close()
	}
}
