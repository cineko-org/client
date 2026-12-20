package webui

import (
	"context"
	"errors"
	"fmt"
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
	// unattendedHoldLimit is when a hold nobody has looked at is given up. It
	// lies past the longest hold measured, so CGV has released the seats.
	unattendedHoldLimit = 7 * time.Minute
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
}

// SetPaymentAttendance tells the server how to learn whether a person has
// opened the payment window. With it, a hold nobody opened is released after
// unattendedHoldLimit and its monitor resumes. Without it the server cannot
// rule out a payment in progress and keeps the window for paymentSessionTTL.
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
			session := server.removePaymentSession(monitorID, expected)
			if session == nil {
				return
			}
			closePaymentSession(session)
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
	server.signalExecutionAvailable()
	err := server.finishPaymentAttempt(ctx, monitorID, session, pendingMonitorState())
	server.refreshBookingDemand(ctx)
	return true, err
}

func (server *Server) expirePaymentSession(monitorID string, expected *paymentSession) {
	session := server.removePaymentSession(monitorID, expected)
	if session == nil {
		return
	}
	server.forgetUnattendedHolds(monitorID)
	closePaymentSession(session)
	server.signalExecutionAvailable()
	ctx := server.rootContext
	if ctx == nil || ctx.Err() != nil {
		ctx = context.Background()
	}
	if err := server.finishPaymentAttempt(ctx, monitorID, session, paymentUnknownState()); err != nil {
		server.recordMaintenanceFailure("payment-session:"+monitorID, err)
		server.refreshBookingDemand(ctx)
		return
	}
	server.refreshBookingDemand(ctx)
	server.addEvent(appWarningEvent(
		session.userID, "payment.expired", "결제 대기 시간이 끝났습니다. CGV 예매 내역을 확인한 뒤 다시 실행하세요.",
	))
}

// releaseUnattendedHold gives up a hold nobody opened the payment window for.
// No payment can have started, so the monitor goes straight back to watching
// instead of waiting for a person to confirm the outcome. After
// maxUnattendedHolds such holds in a row the monitor stops.
func (server *Server) releaseUnattendedHold(monitorID string, expected *paymentSession) {
	server.paymentMu.Lock()
	attendance := server.paymentAttendance
	server.paymentMu.Unlock()
	if attendance == nil || attendance(expected.heldAt) {
		return
	}
	session := server.removePaymentSession(monitorID, expected)
	if session == nil {
		return
	}
	closePaymentSession(session)
	state := pendingMonitorState()
	message := "결제 화면을 쓰지 않아 CGV가 좌석을 풀었습니다. 같은 조건으로 다시 찾습니다."
	if server.countUnattendedHold(monitorID) >= maxUnattendedHolds {
		server.forgetUnattendedHolds(monitorID)
		state = stoppedMonitorState(unattendedStopReason)
		message = fmt.Sprintf("좌석을 %d번 잡았지만 결제 화면을 쓰지 않아 예매 찾기를 멈췄습니다. 다시 켜면 이어서 찾습니다.", maxUnattendedHolds)
	}
	ctx := server.lifetimeContext()
	if err := server.finishPaymentAttempt(ctx, monitorID, session, state); err != nil {
		server.recordMaintenanceFailure("payment-unattended:"+monitorID, err)
		server.refreshBookingDemand(ctx)
		return
	}
	server.refreshBookingDemand(ctx)
	server.addEvent(appWarningEvent(session.userID, "payment.expired", message))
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
	if _, err := server.repository.GetReservation(ctx, session.reservationID); err != nil {
		result = errors.Join(result, err)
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
		if monitorState.GetPaymentUnknown() == nil {
			monitor.SetReservationId("")
		}
		monitor.SetState(monitorState)
		monitor.SetUpdatedAt(timestamp(server.clock.Now()))
		result = errors.Join(result, server.repository.PutMonitor(ctx, job))
	}
	return result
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

func (server *Server) closePaymentSessions() {
	server.paymentMu.Lock()
	type retainedSession struct {
		monitorID string
		session   *paymentSession
	}
	sessions := make([]retainedSession, 0, len(server.paymentSessions))
	for monitorID, session := range server.paymentSessions {
		sessions = append(sessions, retainedSession{monitorID: monitorID, session: session})
		delete(server.paymentSessions, monitorID)
	}
	server.paymentMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, retained := range sessions {
		closePaymentSession(retained.session)
		if err := server.finishPaymentAttempt(
			ctx, retained.monitorID, retained.session, paymentUnknownState(),
		); err != nil {
			server.recordMaintenanceFailure("payment-shutdown:"+retained.monitorID, err)
		}
	}
	server.signalExecutionAvailable()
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
	if session.timer != nil {
		session.timer.Stop()
	}
	if session.holdTimer != nil {
		session.holdTimer.Stop()
	}
	if session.automation != nil {
		session.automation.Close()
	}
}
