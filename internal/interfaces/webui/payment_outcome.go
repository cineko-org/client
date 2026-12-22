package webui

import (
	"context"
	"fmt"
	"time"

	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
)

const (
	// paymentPageInterval is how often the open payment page is read. The
	// read stays inside the browser and sends nothing to CGV.
	paymentPageInterval = 5 * time.Second
	// attendanceInterval is how often, from unattendedHoldLimit on, a hold
	// is checked for a person who still works on it.
	attendanceInterval = 30 * time.Second
	// recentInputWindow is how long a person counts as still working after
	// their last input. Approving a payment in a phone app takes minutes in
	// which the payment window receives none.
	recentInputWindow = 5 * time.Minute
	// paymentCompletedEventKind is the kind the webhook settings offer as
	// "payment finished".
	paymentCompletedEventKind = "payment.completed"
	paymentExpiredEventKind   = "payment.expired"
)

// paymentEvidence is what an open payment window proves.
type paymentEvidence struct {
	// paid means CGV reported a finished purchase.
	paid bool
	// lapsed means CGV says it gave the seats back.
	lapsed bool
	// leftBooking is false only while no page has gone where a payment can
	// be made, so that nothing can have been paid.
	leftBooking bool
}

type paymentEvidenceReader interface {
	PaymentEvidence() (paid, lapsed, leftBooking bool)
}

// readPaymentEvidence asks a browser what its payment window proves. One that
// cannot tell may have been paid in.
func readPaymentEvidence(automation Automation) paymentEvidence {
	reader, ok := automation.(paymentEvidenceReader)
	if !ok {
		return paymentEvidence{leftBooking: true}
	}
	paid, lapsed, leftBooking := reader.PaymentEvidence()
	return paymentEvidence{paid: paid, lapsed: lapsed, leftBooking: leftBooking}
}

// followPayment reads the payment window and ends the hold once CGV shows
// that it was paid or that the seats are gone.
func (server *Server) followPayment(monitorID string, session *paymentSession) {
	evidence := readPaymentEvidence(session.automation)
	if evidence.paid || evidence.lapsed {
		server.endHold(monitorID, session, evidence)
		return
	}
	server.noteAttendance(monitorID, session)
	server.rearmPaymentTimer(monitorID, session, &session.pageTimer, paymentPageInterval)
}

// rearmPaymentTimer runs timer again unless the session has ended.
func (server *Server) rearmPaymentTimer(monitorID string, session *paymentSession, timer **time.Timer, after time.Duration) {
	server.paymentMu.Lock()
	defer server.paymentMu.Unlock()
	if server.paymentSessions[monitorID] == session && *timer != nil {
		(*timer).Reset(after)
	}
}

func (server *Server) attendance() func(since time.Time) bool {
	server.paymentMu.Lock()
	defer server.paymentMu.Unlock()
	return server.paymentAttendance
}

// holdUntouched reports whether it is certain that nobody has used the
// payment window since the seats were held.
func (server *Server) holdUntouched(session *paymentSession) bool {
	attendance := server.attendance()
	return attendance != nil && !attendance(session.heldAt)
}

// noteAttendance drops the durable note that nobody has used the payment
// window as soon as somebody has, so that a restart cannot take a payment in
// progress for an ignored hold.
func (server *Server) noteAttendance(monitorID string, session *paymentSession) {
	if session.touched || server.holdUntouched(session) {
		return
	}
	session.touched = server.forgetUntouchedHold(monitorID)
}

// releaseUnattendedHold gives up a hold nobody works on any more. It asks
// again every attendanceInterval while somebody does.
func (server *Server) releaseUnattendedHold(monitorID string, session *paymentSession) {
	attendance := server.attendance()
	if attendance == nil {
		return
	}
	since := server.clock.Now().Add(-recentInputWindow)
	if since.Before(session.heldAt) {
		since = session.heldAt
	}
	if attendance(since) {
		server.rearmPaymentTimer(monitorID, session, &session.holdTimer, attendanceInterval)
		return
	}
	server.endHold(monitorID, session, readPaymentEvidence(session.automation))
}

func (server *Server) expirePaymentSession(monitorID string, session *paymentSession) {
	server.endHold(monitorID, session, readPaymentEvidence(session.automation))
}

// endHold closes the payment window and settles the monitor by what is known
// about the payment.
func (server *Server) endHold(monitorID string, expected *paymentSession, evidence paymentEvidence) {
	ctx := server.lifetimeContext()
	if ctx.Err() != nil {
		// The next start settles the holds of a server that is stopping.
		return
	}
	untouched := server.holdUntouched(expected)
	session := server.removePaymentSession(monitorID, expected)
	if session == nil {
		return
	}
	closePaymentSession(session)
	server.forgetUntouchedHold(monitorID)
	state, event := server.holdOutcome(monitorID, session.userID, evidence, untouched)
	server.settleHold(ctx, monitorID, session, state, event)
}

// settleHold stores the outcome of a hold and tells the person about it.
func (server *Server) settleHold(ctx context.Context, monitorID string, session *paymentSession, state *clientpb.MonitorState, event *clientpb.AppEvent) {
	if err := server.finishPaymentAttempt(ctx, monitorID, session, state); err != nil {
		server.recordMaintenanceFailure("payment-session:"+monitorID, err)
		server.refreshBookingDemand(ctx)
		return
	}
	server.refreshBookingDemand(ctx)
	server.addEvent(event)
}

// holdOutcome decides how the monitor of an ended hold goes on. It resumes
// only when nothing can have been paid: nobody used the payment window, or no
// page of it went where a payment can be made.
func (server *Server) holdOutcome(monitorID, userID string, evidence paymentEvidence, untouched bool) (*clientpb.MonitorState, *clientpb.AppEvent) {
	switch {
	case evidence.paid:
		server.forgetUnattendedHolds(monitorID)
		return bookedMonitorState(), appSuccessEvent(userID, paymentCompletedEventKind,
			"결제가 끝나 예매가 완료되었습니다. 예매 번호는 CGV 예매 내역에서 확인하세요.")
	case untouched:
		return server.unattendedOutcome(monitorID, userID)
	case !evidence.leftBooking:
		server.forgetUnattendedHolds(monitorID)
		return pendingMonitorState(), appWarningEvent(userID, paymentExpiredEventKind,
			"결제를 시작하지 않아 CGV가 좌석을 풀었습니다. 같은 조건으로 다시 찾습니다.")
	default:
		server.forgetUnattendedHolds(monitorID)
		return paymentUnknownState(), appWarningEvent(userID, paymentExpiredEventKind,
			server.paymentUnknownMessage("결제 대기 시간이 끝났습니다."))
	}
}

// unattendedOutcome sends the monitor back to watching instead of waiting for
// a person to confirm the outcome. After maxUnattendedHolds such holds in a
// row the monitor stops.
func (server *Server) unattendedOutcome(monitorID, userID string) (*clientpb.MonitorState, *clientpb.AppEvent) {
	if server.countUnattendedHold(monitorID) < maxUnattendedHolds {
		return pendingMonitorState(), appWarningEvent(userID, paymentExpiredEventKind,
			"결제 화면을 쓰지 않아 CGV가 좌석을 풀었습니다. 같은 조건으로 다시 찾습니다.")
	}
	server.forgetUnattendedHolds(monitorID)
	return stoppedMonitorState(unattendedStopReason), appWarningEvent(userID, paymentExpiredEventKind,
		fmt.Sprintf("좌석을 %d번 잡았지만 결제 화면을 쓰지 않아 예매 찾기를 멈췄습니다. 다시 켜면 이어서 찾습니다.", maxUnattendedHolds))
}

// paymentUnknownMessage tells how to go on when only CGV's booking list can
// show whether the payment went through.
func (server *Server) paymentUnknownMessage(reason string) string {
	message := reason + " 결제됐는지 알 수 없어 이 예매 찾기를 멈췄습니다. " +
		"CGV 예매 내역에 예매가 없으면 '확인 후 다시 찾기'를 누르세요."
	if appLink, _ := server.remoteLinks(); appLink != "" {
		message += "\n" + appLink
	}
	return message
}
