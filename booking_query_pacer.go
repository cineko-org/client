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

const (
	// sweepQueryInterval spaces the looks of the sweep. A look costs two or
	// three requests on an open page and about 25 with a change of day, so the
	// sweep stays near 30 requests a minute. CGV has refused the browser after
	// hours at 1,600.
	sweepQueryInterval = 10 * time.Second
	// refreshQueryInterval spaces the refreshes of tabs that stay on their
	// showtime.
	refreshQueryInterval = 2 * time.Second
	// Urgent looks do not wait for either, but there is a limit to them as
	// well: urgentQueryBurst at once, then one every urgentQueryInterval.
	urgentQueryBurst    = 4
	urgentQueryInterval = 3 * time.Second
)

// siteBusyAfterQueue is how long after a line another one is expected.
const siteBusyAfterQueue = 5 * time.Minute

// behindSiteQueueRetry is when a look that stayed out of the line asks again.
const behindSiteQueueRetry = 5 * time.Second

// bookingRefusedPause is the first pause after CGV refused the browser.
const bookingRefusedPause = 15 * time.Minute

// One start budget for all seat-query tabs, not one budget per showtime.
// This only paces reads. Preparing the selected seats never waits here.
type bookingQueryPacer struct {
	once  sync.Once
	token chan struct{}
	next  time.Time
	// urgentPaid is when the urgent looks so far will have been paid for at
	// one per urgentQueryInterval. Like next it belongs to the token's holder.
	urgentPaid time.Time
	mu         sync.Mutex
	failures   int
	paused     *bookingQueryPausedError
	// inSiteQueue counts the looks that wait in CGV's line, and siteQueueSeen
	// is when one last entered or left it.
	inSiteQueue   int
	siteQueueSeen time.Time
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
// urgent query within its limit. Others wait out their delay without the
// token, so an urgent one never queues behind a wait.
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
		delay := p.delay(webui.UrgentLook(ctx), time.Now())
		if delay <= 0 {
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

// delay returns how long the next query still has to wait, and books an urgent
// one that need not. The caller holds the token.
func (p *bookingQueryPacer) delay(urgent bool, now time.Time) time.Duration {
	ordinary := p.next.Sub(now)
	if !urgent || ordinary <= 0 {
		return ordinary
	}
	paid := p.urgentPaid
	if paid.Before(now) {
		paid = now
	}
	if wait := paid.Sub(now) - (urgentQueryBurst-1)*urgentQueryInterval; wait > 0 {
		return min(wait, ordinary)
	}
	p.urgentPaid = paid.Add(urgentQueryInterval)
	return 0
}

// run starts the query in its turn and keeps the next ordinary one spacing
// behind it.
func (p *bookingQueryPacer) run(ctx context.Context, spacing time.Duration, query func(context.Context) error) error {
	if err := p.claimTurn(ctx); err != nil {
		return err
	}
	queued := false
	defer func() {
		if !queued {
			p.token <- struct{}{}
		}
	}()
	started := time.Now()
	p.next = started.Add(spacing)
	// Keep the token until the read completes, so queued tabs observe its
	// failure before issuing requests of their own. Seat claims bypass this.
	// A look that has to stand in CGV's line gives the token back: looks on
	// open seat pages do not stand in it.
	err := query(cgv.WithSiteQueueNotice(ctx, func() {
		if queued {
			return
		}
		queued = true
		p.addSiteQueue(1)
		p.token <- struct{}{}
	}))
	if queued {
		p.addSiteQueue(-1)
	}
	p.settle(ctx, started, err)
	return err
}

func (p *bookingQueryPacer) addSiteQueue(looks int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.inSiteQueue += looks
	p.siteQueueSeen = time.Now()
}

// siteQueued returns how many looks wait in CGV's line now. Any other look
// that leaves its seat page would stand behind them.
func (p *bookingQueryPacer) siteQueued() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inSiteQueue
}

// siteBusy reports whether CGV had a line until just now, so that opening a
// page may take minutes again.
func (p *bookingQueryPacer) siteBusy(now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inSiteQueue > 0 || !p.siteQueueSeen.IsZero() && now.Sub(p.siteQueueSeen) < siteBusyAfterQueue
}

// errBehindSiteQueue keeps a look on its seat page while others wait in line.
var errBehindSiteQueue = errors.New("other looks already wait in CGV's line")

// mayLeaveSeatPage reports whether a look that has no seat page of its day may
// go and get one. One look waits in line for all, and an urgent one beside it.
func (p *bookingQueryPacer) mayLeaveSeatPage(urgent bool) bool {
	queued := p.siteQueued()
	return queued == 0 || urgent && queued == 1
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
	return errors.Is(err, cgv.ErrProviderAccessBlocked) || errors.Is(err, cgv.ErrCaptchaRequired) ||
		errors.Is(err, errHoldsRefused)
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
	err := automation.host.queryPacer.run(ctx, sweepQueryInterval, func(ctx context.Context) error {
		// The line may have formed while this look waited for its turn.
		open, _ := automation.SeatPageOpen()
		if open != cgv.SeatPageKey(task.GetShowtime()) && !automation.host.queryPacer.mayLeaveSeatPage(webui.UrgentLook(ctx)) {
			now := time.Now()
			return &bookingQueryPausedError{since: now, after: now.Add(behindSiteQueueRetry), cause: errBehindSiteQueue}
		}
		var err error
		observation, err = automation.Adapter.OpenSeatSelection(ctx, task, count)
		return err
	})
	if errors.Is(err, errBehindSiteQueue) {
		automation.looked(nil) // The tab was not touched.
	} else {
		automation.looked(err)
	}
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
	err := automation.host.queryPacer.run(ctx, refreshQueryInterval, func(ctx context.Context) error {
		var err error
		observation, err = automation.Adapter.RefreshSeatSelection(ctx, task)
		return err
	})
	automation.looked(err)
	return observation, closedShowtimeAsNotOpen(err)
}
