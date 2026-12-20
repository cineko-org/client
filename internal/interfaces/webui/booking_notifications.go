package webui

import (
	"fmt"
	"strings"
	"time"

	"github.com/cineko-org/client/internal/domain"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
)

const (
	// seatsHeldEventKind and loginLostEventKind are the kinds the webhook
	// settings offer as "seats found" and "monitoring has a problem".
	seatsHeldEventKind = "monitor.completed"
	loginLostEventKind = "monitor.failed"
)

var koreanWeekdays = [...]string{"일", "월", "화", "수", "목", "금", "토"}

// SetRemoteLinks records where a person on another device opens the App and
// the retained payment window. The desktop build leaves both empty because
// its windows are on the local screen.
func (server *Server) SetRemoteLinks(app, payment string) {
	server.paymentMu.Lock()
	server.appLink, server.paymentLink = strings.TrimSpace(app), strings.TrimSpace(payment)
	server.paymentMu.Unlock()
}

func (server *Server) remoteLinks() (app, payment string) {
	server.paymentMu.Lock()
	defer server.paymentMu.Unlock()
	return server.appLink, server.paymentLink
}

// retainHeldSeats keeps the payment window open and announces it once.
func (server *Server) retainHeldSeats(
	monitorID string,
	reservation *clientpb.Resource,
	automation Automation,
	theater *catalogpb.Theater,
	auditorium *catalogpb.Auditorium,
	showtime *catalogpb.Showtime,
) bool {
	if !server.retainPaymentSession(monitorID, reservation, automation) {
		return false
	}
	server.notifySeatsHeld(reservation.GetReservation(), theater, auditorium, showtime)
	return true
}

// notifySeatsHeld publishes the one event a person must not miss: the seats
// are held, and CGV lets the hold lapse after seatHoldWindow unless payment
// has started by then.
func (server *Server) notifySeatsHeld(
	reservation *clientpb.Reservation,
	theater *catalogpb.Theater,
	auditorium *catalogpb.Auditorium,
	showtime *catalogpb.Showtime,
) {
	if reservation.GetShowtime() != nil {
		showtime = reservation.GetShowtime()
	}
	_, payment := server.remoteLinks()
	deadline := server.clock.Now().Add(seatHoldWindow)
	server.addEvent(appSuccessEvent(reservation.GetUserId(), seatsHeldEventKind,
		seatsHeldMessage(reservation, theater, auditorium, showtime, deadline, payment)))
}

func seatsHeldMessage(
	reservation *clientpb.Reservation,
	theater *catalogpb.Theater,
	auditorium *catalogpb.Auditorium,
	showtime *catalogpb.Showtime,
	deadline time.Time,
	paymentLink string,
) string {
	lines := []string{fmt.Sprintf("좌석을 잡았습니다. CGV는 좌석을 약 5분만 잡아 둡니다. %s 전에 결제를 시작하세요.", deadline.In(domain.KoreaLocation).Format("15:04"))}
	details := make([]string, 0, 5)
	for _, detail := range []string{
		showtime.GetMovie().GetTitle(),
		showtimeStartLabel(showtime),
		strings.TrimSpace(theater.GetName() + " " + auditorium.GetName()),
		seatLabelsText(reservation.GetSeatLabels()),
		reservation.GetTotalPrice(),
	} {
		if detail = strings.TrimSpace(detail); detail != "" {
			details = append(details, detail)
		}
	}
	if len(details) > 0 {
		lines = append(lines, strings.Join(details, " · "))
	}
	if paymentLink != "" {
		lines = append(lines, "결제 화면: "+paymentLink)
	}
	return strings.Join(lines, "\n")
}

func showtimeStartLabel(showtime *catalogpb.Showtime) string {
	if showtime.GetStartsAt() == nil {
		return ""
	}
	startsAt := showtime.GetStartsAt().AsTime().In(domain.KoreaLocation)
	return fmt.Sprintf("%d월 %d일(%s) %s", int(startsAt.Month()), startsAt.Day(), koreanWeekdays[startsAt.Weekday()], startsAt.Format("15:04"))
}

func seatLabelsText(labels []string) string {
	if len(labels) == 0 {
		return ""
	}
	return "좌석 " + strings.Join(labels, ", ")
}

func loginLostMessage(appLink string) string {
	message := "CGV 로그인을 확인하지 못해 예매 찾기가 멈췄습니다. 다시 로그인하세요."
	if appLink != "" {
		message += "\n" + appLink
	}
	return message
}
