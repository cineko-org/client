package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/cineko-org/client/internal/adapters/cgv"
	"github.com/cineko-org/client/internal/application"
	"github.com/cineko-org/client/internal/interfaces/webui"
	"github.com/cineko-org/client/internal/logging"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"
	seatmappb "github.com/cineko-org/contracts/v3/gen/go/cineko/seatmap"
)

// bookingQueryInterval spaces the looks that merely take their turn. At two or
// three requests a look it keeps the sweep near 80 requests a minute.
const bookingQueryInterval = 2 * time.Second

// bookingRefusedPause is the first pause after CGV refused the browser.
const bookingRefusedPause = 15 * time.Minute

// One start budget for all seat-query tabs, not one budget per showtime.
// This only paces reads. Preparing the selected seats never waits here.
type bookingQueryPacer struct {
	once     sync.Once
	token    chan struct{}
	next     time.Time
	mu       sync.Mutex
	failures int
	paused   *bookingQueryPausedError
}

// One shared failure deadline prevents another showtime from immediately
// repeating a broken cinema/login flow. It does not change provider 429 gates.
type bookingQueryPausedError struct {
	since time.Time
	after time.Time
	cause error
}

func (err *bookingQueryPausedError) Error() string {
	return fmt.Sprintf("booking queries paused until %s: %v", err.after.Format(time.RFC3339), err.cause)
}

func (err *bookingQueryPausedError) Unwrap() error { return err.cause }

func (p *bookingQueryPacer) pauseError() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.paused != nil && time.Now().Before(p.paused.after) {
		return p.paused
	}
	return nil
}

// claimTurn takes the token when the interval has passed, or at once for an
// urgent query. An ordinary query waits out the interval without the token,
// so an urgent one never queues behind a wait.
func (p *bookingQueryPacer) claimTurn(ctx context.Context) error {
	p.once.Do(func() { p.token = make(chan struct{}, 1); p.token <- struct{}{} })
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.token:
		}
		if err := errors.Join(ctx.Err(), p.pauseError()); err != nil {
			p.token <- struct{}{}
			return err
		}
		delay := time.Until(p.next)
		if delay <= 0 || webui.UrgentLook(ctx) {
			return nil
		}
		p.token <- struct{}{}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (p *bookingQueryPacer) run(ctx context.Context, query func() error) error {
	if err := p.claimTurn(ctx); err != nil {
		return err
	}
	defer func() { p.token <- struct{}{} }()
	started := time.Now()
	p.next = started.Add(bookingQueryInterval)
	// Keep the token until the read completes, so queued tabs observe its
	// failure before issuing requests of their own. Seat claims bypass this.
	err := query()
	p.settle(ctx, started, err)
	return err
}

// settle starts or ends the shared pause after a query or a refused claim.
// Only a query that went out after the pause began can end it: one already on
// its way when a claim was refused says nothing about the refusal.
func (p *bookingQueryPacer) settle(ctx context.Context, started time.Time, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if delay, pause := p.pauseAfter(err); pause {
		p.paused = &bookingQueryPausedError{since: time.Now(), after: time.Now().Add(delay), cause: err}
		logging.WarnUnexpected(ctx, "booking.queries.paused", "booking_monitoring", "query_seats",
			"shared CGV page is ready before other tabs query", "all seat queries paused after a common browser failure",
			"retry_at", p.paused.after, "failures", p.failures, "error", err.Error())
	} else if err == nil && (p.paused == nil || started.After(p.paused.since)) {
		p.failures, p.paused = 0, nil
	}
}

// providerRefused reports whether CGV turned the browser itself away.
func providerRefused(err error) bool {
	return errors.Is(err, cgv.ErrProviderAccessBlocked) || errors.Is(err, cgv.ErrCaptchaRequired)
}

// pauseAfter returns how long every seat query stops after err. CGV has kept
// a refused browser out for 15 to 45 minutes, so a refusal or a CAPTCHA waits
// far longer than a page that did not come up. The caller holds p.mu.
func (p *bookingQueryPacer) pauseAfter(err error) (time.Duration, bool) {
	first, longest := 30*time.Second, 15*time.Minute
	switch {
	case providerRefused(err):
		first, longest = bookingRefusedPause, time.Hour
	case errors.Is(err, cgv.ErrUIContractChanged), errors.Is(err, cgv.ErrAuthenticationRequired),
		errors.Is(err, cgv.ErrAuthenticationUnverified):
	default:
		return 0, false
	}
	p.failures++
	return min(first*time.Duration(1<<min(p.failures-1, 5)), longest), true
}

func (automation *bookingTabAutomation) OpenSeatSelection(ctx context.Context, task *observationpb.SeatAvailabilityTask, count int) (*seatmappb.LiveSeatObservation, error) {
	var observation *seatmappb.LiveSeatObservation
	automation.looked(errTabBusy)
	err := automation.host.queryPacer.run(ctx, func() error {
		var err error
		observation, err = automation.Adapter.OpenSeatSelection(ctx, task, count)
		return err
	})
	automation.looked(err)
	return observation, closedShowtimeAsNotOpen(err)
}

// closedShowtimeAsNotOpen reports a target CGV does not take bookings for as
// an unavailable round. The monitor then retries it quietly instead of
// treating a finished or not yet scheduled showtime as a broken page.
func closedShowtimeAsNotOpen(err error) error {
	if errors.Is(err, cgv.ErrShowtimeClosed) {
		return errors.Join(application.ErrBookingNotOpen, err)
	}
	return err
}

func (automation *bookingTabAutomation) RefreshSeatSelection(ctx context.Context, task *observationpb.SeatAvailabilityTask) (*seatmappb.LiveSeatObservation, error) {
	var observation *seatmappb.LiveSeatObservation
	automation.looked(errTabBusy)
	err := automation.host.queryPacer.run(ctx, func() error {
		var err error
		observation, err = automation.Adapter.RefreshSeatSelection(ctx, task)
		return err
	})
	automation.looked(err)
	return observation, closedShowtimeAsNotOpen(err)
}
