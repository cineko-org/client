package cgv

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/cineko-org/client/internal/domain"
	"github.com/cineko-org/client/internal/logging"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
)

const (
	seatResponseTimeout = 8 * time.Second
	// firstSeatResponseTimeout is how long a page that just opened gets to
	// deliver the seats it asks for by itself before Refresh is pressed.
	firstSeatResponseTimeout = 1500 * time.Millisecond
	seatPagePollInterval     = 40 * time.Millisecond
	// seatPageReadyTimeout bounds how long the page may take to show the
	// chosen showtime and offer its seats once a party size is chosen.
	seatPageReadyTimeout = 1500 * time.Millisecond
)

// SeatPageKey names the seat page a showtime can be opened from. CGV's seat
// page lists every showtime of one auditorium and day and changes between
// them in place, so showtimes with the same key share one open page. It is
// empty when the showtime carries no CGV identity.
func SeatPageKey(showtime *catalogpb.Showtime) string {
	identity := showtime.GetIdentity().GetCgv()
	date := identity.GetScheduleDate()
	if identity.GetSiteNo() == "" || identity.GetScreenNo() == "" || date == nil {
		return ""
	}
	return seatPageKey(showtimeSourceKey(identity.GetSiteNo(),
		fmt.Sprintf("%04d-%02d-%02d", date.GetYear(), date.GetMonth(), date.GetDay()), identity.GetScreenNo(), "0"))
}

// seatPageKey drops the sequence from a showtime source key.
func seatPageKey(sourceKey string) string {
	if at := strings.LastIndex(sourceKey, "/"); at > 0 {
		return sourceKey[:at]
	}
	return ""
}

// seatPage is the seat page a tab is on.
type seatPage struct {
	// showtime carries the clocks CGV displays for it.
	showtime domain.Showtime
	openedAt time.Time
	// checked is set once the drawn seat map was compared with the data.
	checked bool
}

// SeatPageOpen reports which seat page the tab is on and since when. The key
// is empty when the tab is on no seat page.
func (adapter *Adapter) SeatPageOpen() (key string, openedAt time.Time) {
	adapter.mu.Lock()
	defer adapter.mu.Unlock()
	if adapter.seatPage == nil {
		return "", time.Time{}
	}
	return seatPageKey(adapter.seatPage.showtime.SourceKey), adapter.seatPage.openedAt
}

// seatRequestKey reads the showtime a seat request asks for from its URL.
// The answer itself does not name the showtime.
func seatRequestKey(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	query := parsed.Query()
	date, err := canonicalProviderDate(query.Get("scnYmd"))
	site, screen, sequence := query.Get("siteNo"), query.Get("scnsNo"), query.Get("scnSseq")
	if err != nil || site == "" || screen == "" || sequence == "" {
		return ""
	}
	return showtimeSourceKey(site, date, screen, sequence)
}

// forgetSeatResponses drops answers to earlier requests, so that only what
// is asked for next is read.
func (adapter *Adapter) forgetSeatResponses() {
	for {
		select {
		case <-adapter.seatResponses:
		default:
			return
		}
	}
}

var errSeatResponseMissing = errors.New("timed out waiting for CGV seat data")

// awaitSeatSnapshot returns the seats CGV sends for one showtime. An answer
// for another showtime, still in flight from before, is passed over: reading
// it as this one's would press seats that are not free here.
func (adapter *Adapter) awaitSeatSnapshot(ctx context.Context, showtime domain.Showtime, timeout time.Duration) (parsedSeatSnapshot, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return parsedSeatSnapshot{}, ctx.Err()
		case <-adapter.ctx.Done():
			return parsedSeatSnapshot{}, adapter.ctx.Err()
		case <-timer.C:
			return parsedSeatSnapshot{}, errSeatResponseMissing
		case response := <-adapter.seatResponses:
			// A refusal concerns the browser, whichever showtime it answers.
			if response.sourceKey != showtime.SourceKey && !providerRefusal(response.err) {
				fields := []any{"event", "cgv.seat_data.other_showtime", "scenario", "seat_selection",
					"operation", "read_seat_data", "outcome", "skipped",
					"asked", showtime.SourceKey, "answered", response.sourceKey}
				if response.err != nil {
					fields = append(fields, "error", response.err.Error())
				}
				logging.Info(ctx, "cgv.seat_data.other_showtime", fields...)
				continue
			}
			if response.err != nil {
				return parsedSeatSnapshot{}, fmt.Errorf("read CGV seat data: %w", response.err)
			}
			snapshot, err := parseSeatSnapshot(response.body, showtime.AuditoriumID, time.Now())
			if err == nil && adapter.observeSeats != nil {
				adapter.observeSeats(showtime, snapshot.Live, snapshot.Captured)
			}
			return snapshot, err
		}
	}
}

// changeSeatPage shows another showtime of the open seat page, or reads the
// shown one again, and returns its seats.
func (adapter *Adapter) changeSeatPage(ctx context.Context, shown domain.Showtime) (parsedSeatSnapshot, error) {
	open := adapter.seatPage
	if open.showtime.SourceKey == shown.SourceKey {
		return adapter.refreshSeatSnapshot(ctx, shown)
	}
	if err := adapter.refuseCaptcha(); err != nil {
		return parsedSeatSnapshot{}, err
	}
	adapter.forgetSeatResponses()
	clicked, err := adapter.clickSeatPageShowtime(shown)
	if err != nil {
		return parsedSeatSnapshot{}, err
	}
	if !clicked {
		return parsedSeatSnapshot{}, fmt.Errorf("%w: the seat page has no single enabled button for %s", ErrUIContractChanged, shown.SourceKey)
	}
	// From here on the page no longer shows the previous showtime.
	open.showtime = shown
	snapshot, err := adapter.awaitSeatSnapshot(ctx, shown, firstSeatResponseTimeout)
	if !errors.Is(err, errSeatResponseMissing) {
		return snapshot, err
	}
	// CGV asks before it opens a showtime that starts soon.
	if err := adapter.waitForSeatSelectionPage(ctx); err != nil {
		return parsedSeatSnapshot{}, err
	}
	return adapter.awaitSeatSnapshot(ctx, shown, seatResponseTimeout)
}

// listedOnSeatPage returns the showtime with the clocks CGV displays when the
// open seat page has a button for it. The schedule read when the page was
// opened tells: a showtime it does not list was opened by CGV later.
func (adapter *Adapter) listedOnSeatPage(showtime domain.Showtime) (domain.Showtime, bool) {
	if seatPageKey(adapter.seatPage.showtime.SourceKey) != seatPageKey(showtime.SourceKey) {
		return domain.Showtime{}, false
	}
	rows, err := adapter.captureScheduleRows(showtimeSiteNo(showtime.SourceKey), showtime.Date)
	if err != nil {
		return domain.Showtime{}, false
	}
	shown, err := commandedShowtime(rows, showtime)
	return displayedShowtime(shown, showtime), err == nil
}

// displayedShowtime joins the identity of the asked showtime to the clocks
// and names CGV shows for it.
func displayedShowtime(shown, asked domain.Showtime) domain.Showtime {
	shown.ID, shown.AuditoriumID = asked.ID, asked.AuditoriumID
	shown.TheaterRegion, shown.TheaterName = asked.TheaterRegion, asked.TheaterName
	return shown
}

// returnToCinema leaves the seat page for the cinema page it was opened from,
// inside the loaded site. The theater stays chosen there, so another date is
// two presses away instead of a new load of the site.
func (adapter *Adapter) returnToCinema(ctx context.Context, theater string) error {
	adapter.resetScheduleResponses()
	if err := adapter.evaluate(`(() => { history.back(); return true; })()`, nil); err != nil {
		return err
	}
	expression := fmt.Sprintf(`(() => location.pathname === %s && window.__cinekoQueryAll('button')
		.some(button => (button.innerText || button.textContent || '').replace(/\s+/g, ' ').trim() === %s))()`,
		jsString(bookingCinemaPath), jsString(theater))
	return adapter.throughSiteQueue(ctx, func() error {
		deadline := time.Now().Add(showtimeRenderTimeout)
		for {
			var ready bool
			if err := adapter.evaluate(expression, &ready); err != nil {
				return err
			}
			if ready {
				return nil
			}
			if !time.Now().Before(deadline) {
				return fmt.Errorf("%w: the cinema page did not return with %s chosen", ErrUIContractChanged, theater)
			}
			if err := adapter.wait(seatPagePollInterval); err != nil {
				return err
			}
		}
	})
}

// clickSeatPageShowtime presses the seat page's button for the showtime,
// which CGV labels "13:10~15:50 15석/624석". It does not press when the
// clocks fit none or more than one button.
func (adapter *Adapter) clickSeatPageShowtime(showtime domain.Showtime) (bool, error) {
	if showtime.ProviderStartsAt == "" || showtime.ProviderEndsAt == "" {
		return false, fmt.Errorf("%w: provider schedule clocks are missing", ErrUIContractChanged)
	}
	expression := fmt.Sprintf(`(() => {
		const start = %s, end = %s;
		const matches = window.__cinekoQueryAll('button').filter(button => {
			const text = (button.innerText || button.textContent || '').replace(/\s+/g, '');
			const clocks = text.match(/^(\d{1,2}:\d{2})[~-](\d{1,2}:\d{2})/);
			return clocks && clocks[1] === start && clocks[2] === end;
		});
		if (matches.length !== 1 || matches[0].disabled) return false;
		matches[0].click();
		return true;
	})()`, jsString(showtime.ProviderStartsAt), jsString(showtime.ProviderEndsAt))
	var clicked bool
	err := adapter.evaluate(expression, &clicked)
	return clicked, err
}

func (adapter *Adapter) refuseCaptcha() error {
	visible, err := adapter.captchaVisible()
	if err != nil {
		return err
	}
	if visible {
		return ErrCaptchaRequired
	}
	return nil
}

// seatPageLost reports whether a failure only means that this page cannot be
// used any more. Loading the site again answers those; a refused session, a block,
// a CAPTCHA or a closed showtime would only be met again.
func seatPageLost(err error) bool {
	return err != nil && !providerRefusal(err) && !errors.Is(err, context.Canceled) &&
		!errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, ErrShowtimeClosed) &&
		!errors.Is(err, ErrSiteQueueTooLong)
}

// providerRefusal reports whether CGV turned the browser or its login away.
func providerRefusal(err error) bool {
	for _, refusal := range []error{
		ErrAuthenticationRequired, ErrAuthenticationUnverified, ErrCaptchaRequired, ErrProviderAccessBlocked, ErrProviderThrottled,
	} {
		if errors.Is(err, refusal) {
			return true
		}
	}
	return false
}

// readySeatPage prepares the page for pressing seats: it must show the
// showtime the seats belong to, with the party size chosen. CGV clears the
// party size on every change of showtime, and only then offers seats.
func (adapter *Adapter) readySeatPage(showtimeID string, seatLabels []string) error {
	open := adapter.seatPage
	if open == nil {
		return fmt.Errorf("%w: no seat page is open", ErrUIContractChanged)
	}
	if open.showtime.ID != showtimeID {
		return fmt.Errorf("%w: the seat page is open for %s, not for %s", ErrUIContractChanged, open.showtime.ID, showtimeID)
	}
	deadline := time.Now().Add(seatPageReadyTimeout)
	for {
		err := adapter.verifySeatPageShowtime(open.showtime)
		if err == nil {
			break
		}
		if !errors.Is(err, ErrUIContractChanged) || !time.Now().Before(deadline) {
			return err
		}
		if err := adapter.wait(seatPagePollInterval); err != nil {
			return err
		}
	}
	if err := adapter.selectPartySize(adapter.partySize); err != nil {
		return err
	}
	return adapter.awaitOfferedSeats(seatLabels, deadline)
}

// awaitOfferedSeats waits until the page offers one of the seats. A page that
// does not is left to the seat choice, which reports what CGV offers.
func (adapter *Adapter) awaitOfferedSeats(seatLabels []string, deadline time.Time) error {
	for {
		state, err := adapter.readSeatChoice()
		if err != nil {
			return err
		}
		offered := slices.ContainsFunc(seatLabels, func(label string) bool {
			label = strings.ToUpper(strings.TrimSpace(label))
			return slices.Contains(state.Enabled, label) || slices.Contains(state.Selected, label)
		})
		if offered || state.Dialog != "" || !time.Now().Before(deadline) {
			return nil
		}
		if err := adapter.wait(seatPagePollInterval); err != nil {
			return err
		}
	}
}

// CheckSeatPage compares the drawn seat map with the seat data once per page.
// Looks read only the data, so without it a changed seat map would first show
// when seats are to be pressed. It runs after a look that found nothing to
// press, where it delays no claim.
func (adapter *Adapter) CheckSeatPage(ctx context.Context) error {
	adapter.mu.Lock()
	defer adapter.mu.Unlock()
	if adapter.seatPage == nil || adapter.seatPage.checked {
		return nil
	}
	if _, err := adapter.validatedSeatNodes(adapter.seatCount); err != nil {
		adapter.recordUIEvidence(ctx, "check_seat_page", err)
		return err
	}
	adapter.logSeatPageControlsOnce(ctx)
	adapter.seatPage.checked = true
	return nil
}
