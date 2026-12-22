package cgv

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/cineko-org/client/internal/logging"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	"google.golang.org/protobuf/proto"
)

var (
	moneyPattern     = regexp.MustCompile(`(?:총\s*결제금액|결제금액|총금액)\s*([\d,]+원)`)
	payButtonPattern = regexp.MustCompile(`^([\d,]+원)\s*결제하기$`)
)

const (
	stageSelectSeats    = "select_seats"
	seatConfirmTimeout  = 3 * time.Second
	paymentTotalTimeout = 3 * time.Second
)

func stringPointer(value string) *string { return &value }

func (adapter *Adapter) PreparePayment(
	ctx context.Context,
	showtime *catalogpb.Showtime,
	seatLabels []string,
) (*clientpb.Reservation, error) {
	adapter.mu.Lock()
	defer adapter.mu.Unlock()
	started := time.Now()
	showtimeID := ""
	if showtime != nil {
		showtimeID = showtime.GetId()
	}
	fail := func(stage string, err error) (*clientpb.Reservation, error) {
		if errors.Is(err, errNotSelectable) {
			// The caller may try other seats on this page next.
			err = adapter.refuseSeats(ctx, stage, err)
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		if errors.Is(err, errNotSelectable) {
			logging.Info(ctx, "cgv.booking.round.unavailable",
				"event", "cgv.booking.round.unavailable", "scenario", "seat_selection",
				"operation", stage, "outcome", "unavailable", "showtime_id", showtimeID,
				"seat_labels", strings.Join(seatLabels, ","), "duration_ms", browserDurationMs(started),
				"error", fmt.Sprintf("%+v", err))
			return nil, err
		}
		adapter.recordFailureEvidence(ctx, "prepare_payment."+stage, err)
		logging.ErrorUnexpected(ctx, "cgv.booking.prepare.failed", "seat_selection", stage,
			"selected seats advance to a prepared payment screen", "booking preparation stopped", err,
			"showtime_id", showtimeID, "seat_labels", strings.Join(seatLabels, ","),
			"duration_ms", browserDurationMs(started))
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	held, stage, err := adapter.holdSeats(ctx, showtimeID, seatLabels)
	if err != nil {
		return fail(stage, err)
	}
	total, err := adapter.amountToPay(ctx, held, showtimeID, seatLabels)
	if err != nil {
		return fail("read_payment_total", err)
	}
	if err := adapter.checkRequiredAgreements(); err != nil {
		// The seats are held. The person who pays can tick these as well.
		logging.WarnUnexpected(ctx, "cgv.booking.agreements.failed", "seat_selection", "check_required_agreements",
			"required agreements are ticked", "they are left to the person who pays",
			"showtime_id", showtimeID, "error", fmt.Sprintf("%+v", err))
	}
	adapter.preparedPayment = true
	adapter.paymentHandoff.Store(true)
	if adapter.owner != nil {
		adapter.owner.paymentHandoff.Store(true)
	}
	if err := adapter.PresentPaymentWindow(); err != nil {
		// The provider hold is already prepared. Keep the successful reservation
		// alive even if the desktop window manager refuses the focus request.
		logging.WarnUnexpected(ctx, "cgv.booking.window.present.failed", "seat_selection", "present_payment_window",
			"the winning payment tab is restored and focused", "payment tab stayed in the background",
			"showtime_id", showtimeID, "error", fmt.Sprintf("%+v", err))
	}
	logging.Info(ctx, "cgv.booking.prepare.completed",
		"event", "cgv.booking.prepare.completed", "scenario", "seat_selection",
		"operation", "prepare_payment", "outcome", "succeeded",
		"showtime_id", showtimeID, "seat_labels", strings.Join(seatLabels, ","),
		"total_price", total, "hold_sent_ms", holdSentMs(started, adapter.seatHoldSent()),
		"duration_ms", browserDurationMs(started))
	return clientpb.Reservation_builder{
		SeatLabels: append([]string(nil), seatLabels...), TotalPrice: &total,
		Showtime: proto.CloneOf(showtime),
	}.Build(), nil
}

// holdSeats presses the seats and has CGV hold them. held is set once CGV said
// that it does. On failure it names the step that failed.
func (adapter *Adapter) holdSeats(ctx context.Context, showtimeID string, seatLabels []string) (held bool, stage string, err error) {
	for _, step := range []struct {
		stage string
		run   func() error
	}{
		{"verify_authentication", adapter.sessionAuthenticationError},
		{"ready_seat_page", func() error { return adapter.readySeatPage(showtimeID, seatLabels) }},
		{stageSelectSeats, func() error { return adapter.selectBookingSeats(seatLabels) }},
		{"confirm_seat_selection", func() error {
			adapter.resetSeatHoldResponses()
			// From here on seats that arrive are newer than those pressed.
			adapter.forgetSeatResponses()
			return adapter.confirmSeatSelection()
		}},
		{"hold_seats", func() (err error) {
			held, err = adapter.verifySeatHold(ctx, showtimeID, seatLabels)
			return err
		}},
	} {
		if err := step.run(); err != nil {
			return false, step.stage, err
		}
	}
	return held, "", nil
}

// amountToPay reads the amount for the pressed seats. Seats that CGV holds are
// handed over without one: whoever pays sees it on the page, with any alert
// there, and no other seats must be held beside them.
func (adapter *Adapter) amountToPay(ctx context.Context, held bool, showtimeID string, seatLabels []string) (string, error) {
	total, err := adapter.paymentTotal()
	if err == nil {
		return total, nil
	}
	if held && adapter.ctx.Err() == nil {
		adapter.recordFailureEvidence(ctx, "prepare_payment.read_payment_total", err)
		logging.WarnUnexpected(ctx, "cgv.booking.total.missing", "seat_selection", "read_payment_total",
			"the page shows the amount to pay for held seats", "the held seats are handed over without an amount",
			"showtime_id", showtimeID, "error", fmt.Sprintf("%+v", err))
		return "", nil
	}
	// Nothing says that CGV took the seats. An alert on the page says why.
	if answer := adapter.seatDialogText(); answer != "" {
		adapter.dismissSeatDialog()
		err = seatAlertError(strings.Join(seatLabels, ","), answer)
	}
	return "", err
}

// holdSentMs is the part of a claim that decides whether someone else is
// faster: from its start until the hold request left the browser.
func holdSentMs(started, sent time.Time) int64 {
	if sent.IsZero() {
		return -1
	}
	return sent.Sub(started).Milliseconds()
}

// verifySeatHold reads CGV's answer to the hold request that confirming the
// seats sends. The seats are only kept for the account once CGV accepts it.
// A missing answer is reported and left to the payment amount to settle. A
// refused browser is told apart from seats someone else took: pressing other
// seats would only repeat the refusal.
func (adapter *Adapter) verifySeatHold(ctx context.Context, showtimeID string, seatLabels []string) (held bool, err error) {
	response, answered, alert := adapter.awaitSeatHoldResponse()
	if alert != "" {
		adapter.dismissSeatDialog()
		return false, seatAlertError(strings.Join(seatLabels, ","), alert)
	}
	if !answered {
		logging.WarnUnexpected(ctx, "cgv.booking.hold.unanswered", "seat_selection", "hold_seats",
			"CGV answers the seat hold request", "no hold response was seen",
			"showtime_id", showtimeID, "seat_labels", strings.Join(seatLabels, ","))
		return false, nil
	}
	logging.Info(ctx, "cgv.booking.hold.answered",
		"event", "cgv.booking.hold.answered", "scenario", "seat_selection",
		"operation", "hold_seats", "outcome", "recorded", "showtime_id", showtimeID,
		"seat_labels", strings.Join(seatLabels, ","), "status", response.httpStatus,
		"provider_code", response.code, "provider_message", response.message)
	if response.challenged {
		return false, fmt.Errorf("%w: CGV asked for a security check before holding seats", ErrCaptchaRequired)
	}
	switch response.httpStatus {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
		return false, providerHTTPError(response.httpStatus)
	}
	if response.httpStatus < 200 || response.httpStatus > 299 {
		adapter.closeRefusalAlert(response)
		return false, fmt.Errorf("seats %s are %w: %w with HTTP %d",
			strings.Join(seatLabels, ","), errNotSelectable, ErrSeatHoldRefused, response.httpStatus)
	}
	// An accepted hold answers with status code 0, like CGV's other booking
	// requests. -1001 is their code for a session that is no longer logged in.
	switch {
	case !response.known || response.code == "0":
		return response.known, nil
	case response.code == "-1001":
		return false, ErrAuthenticationRequired
	default:
		adapter.closeRefusalAlert(response)
		return false, fmt.Errorf("seats %s are %w: %w with code %s %q",
			strings.Join(seatLabels, ","), errNotSelectable, ErrSeatHoldRefused, response.code, response.message)
	}
}

// confirmSeatSelection presses "선택완료". CGV enables the button only after
// it has registered every chosen seat, which takes a render or two, so the
// press is retried until seatConfirmTimeout.
func (adapter *Adapter) confirmSeatSelection() error {
	deadline := time.Now().Add(seatConfirmTimeout)
	for {
		clicked, err := adapter.clickButtonExact("선택완료")
		if err != nil {
			return err
		}
		if clicked {
			return nil
		}
		if !time.Now().Before(deadline) {
			break
		}
		if err := adapter.wait(seatPagePollInterval); err != nil {
			return err
		}
	}
	if present, _ := adapter.buttonExists("선택완료"); present {
		return fmt.Errorf("%w: seat confirmation stayed disabled after the seats were clicked", ErrUIContractChanged)
	}
	return fmt.Errorf("%w: seat confirmation button not found", ErrUIContractChanged)
}

// paymentTotal reads the amount to pay: from a labelled total where the page
// has one, otherwise from the pay button, which CGV labels "0원 결제하기" until
// seats are chosen and with the amount afterwards.
func (adapter *Adapter) paymentTotal() (string, error) {
	deadline := time.Now().Add(paymentTotalTimeout)
	for {
		body, err := adapter.bodyText()
		if err != nil {
			return "", err
		}
		if match := moneyPattern.FindStringSubmatch(normalize(body)); match != nil {
			return match[1], nil
		}
		var labels []string
		if err := adapter.evaluate(`(() => window.__cinekoQueryAll('button')
			.map(button => (button.innerText || button.textContent || '').replace(/\s+/g, ' ').trim())
			.filter(Boolean))()`, &labels); err != nil {
			return "", err
		}
		if total := payButtonTotal(labels); total != "" {
			return total, nil
		}
		if !time.Now().Before(deadline) {
			return "", fmt.Errorf("%w: payment total was not found", ErrUIContractChanged)
		}
		if err := adapter.wait(showtimePollInterval); err != nil {
			return "", err
		}
	}
}

// payButtonTotal returns the amount on the pay button, or "" while it still
// shows nothing to pay.
func payButtonTotal(labels []string) string {
	for _, label := range labels {
		match := payButtonPattern.FindStringSubmatch(label)
		if match != nil && strings.Trim(match[1], "0,원") != "" {
			return match[1]
		}
	}
	return ""
}

func (adapter *Adapter) PrepareCancellation(
	ctx context.Context,
	reservation *clientpb.Reservation,
) (*clientpb.WebUICancellationResult, error) {
	adapter.mu.Lock()
	defer adapter.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := adapter.navigate(homeURL); err != nil {
		return nil, err
	}
	clicked, err := adapter.clickButtonExact("티켓")
	if err != nil {
		return nil, err
	}
	if !clicked {
		return nil, fmt.Errorf("%w: ticket history button not found", ErrUIContractChanged)
	}
	if err := adapter.wait(800 * time.Millisecond); err != nil {
		return nil, err
	}
	showtime := reservation.GetShowtime()
	movieTitle := ""
	if showtime != nil && showtime.GetMovie() != nil {
		movieTitle = showtime.GetMovie().GetTitle()
	}
	clicked, err = adapter.openReservation(reservation.GetBookingNumber(), movieTitle)
	if err != nil {
		return nil, err
	}
	if !clicked {
		return nil, fmt.Errorf("reservation %s was not found", reservation.GetBookingNumber())
	}
	clicked, err = adapter.clickButtonMatching(`예매.*취소|예약.*취소`)
	if err != nil {
		return nil, err
	}
	if !clicked {
		return nil, fmt.Errorf("%w: cancellation button not found", ErrUIContractChanged)
	}
	if err := adapter.wait(500 * time.Millisecond); err != nil {
		return nil, err
	}
	body, err := adapter.bodyText()
	if err != nil {
		return nil, err
	}
	refund := ""
	if match := regexp.MustCompile(`(?:환불금액|취소금액)\s*([\d,]+원)`).FindStringSubmatch(normalize(body)); match != nil {
		refund = match[1]
	}
	adapter.preparedCancel = true
	return clientpb.WebUICancellationResult_builder{
		ReservationId: stringPointer(reservation.GetId()),
		BookingNumber: stringPointer(reservation.GetBookingNumber()),
		RefundAmount:  &refund,
	}.Build(), nil
}

func (adapter *Adapter) CommitCancellation(ctx context.Context) error {
	adapter.mu.Lock()
	defer adapter.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !adapter.preparedCancel {
		return errors.New("cancellation has not been prepared")
	}
	clicked, err := adapter.clickButtonMatching(`예매.*취소|예약.*취소|^확인$`)
	if err != nil {
		return err
	}
	if !clicked {
		return fmt.Errorf("%w: final cancellation button not found", ErrUIContractChanged)
	}
	if err := adapter.wait(time.Second); err != nil {
		return err
	}
	body, err := adapter.bodyText()
	if err != nil {
		return err
	}
	if !strings.Contains(body, "취소 완료") && !strings.Contains(body, "정상적으로 취소") {
		return fmt.Errorf("%w: cancellation completion was not confirmed", ErrUIContractChanged)
	}
	adapter.preparedCancel = false
	return nil
}

func (adapter *Adapter) clickSeat(label string) (bool, error) {
	expression := `(() => {` + seatControlsScript + `
		const target = ` + jsString(strings.ToUpper(strings.TrimSpace(label))) + `;
		const control = seatControls().find(item => item.label === target && !item.disabled);
		if (!control) return false;
		control.element.click();
		return true;
	})()`
	var clicked bool
	err := adapter.evaluate(expression, &clicked)
	return clicked, err
}

func (adapter *Adapter) checkRequiredAgreements() error {
	return adapter.evaluate(`(() => {
		const inputs = window.__cinekoQueryAll('input[type="checkbox"]')
			.filter(input => !input.disabled && !input.checked);
		for (const input of inputs) {
			const id = input.id;
			const label = id ? window.__cinekoQuery('label[for="' + CSS.escape(id) + '"]') : null;
			const text = ((label && label.innerText) || input.getAttribute('aria-label') || '').replace(/\s+/g, ' ').trim();
			if (/필수|전체.*동의/.test(text)) input.click();
		}
		return true;
	})()`, new(bool))
}

func (adapter *Adapter) openReservation(bookingNumber, movie string) (bool, error) {
	expression := fmt.Sprintf(`(() => {
		const bookingNumber = %s;
		const movie = %s;
		const normalize = value => (value || '').replace(/\s+/g, ' ').trim();
		const candidates = window.__cinekoQueryAll('article,li,[role="listitem"],button');
		const element = candidates.find(item => {
			const text = normalize(item.innerText || item.textContent);
			return (bookingNumber && text.includes(bookingNumber)) || (movie && text.includes(movie));
		});
		if (!element) return false;
		element.click();
		return true;
	})()`, jsString(bookingNumber), jsString(movie))
	var clicked bool
	err := adapter.evaluate(expression, &clicked)
	return clicked, err
}

func (adapter *Adapter) bodyText() (string, error) {
	var text string
	err := adapter.evaluate(`document.body ? document.body.innerText : ''`, &text)
	return text, err
}
