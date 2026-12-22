package cgv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"buf.build/go/protovalidate"
	"github.com/cineko-org/client/internal/domain"
	"github.com/cineko-org/client/internal/logging"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"
	seatmappb "github.com/cineko-org/contracts/v3/gen/go/cineko/seatmap"
)

type rawSeat struct {
	Label    string   `json:"label"`
	Source   string   `json:"source"`
	Classes  []string `json:"classes"`
	X        float64  `json:"x"`
	Y        float64  `json:"y"`
	Disabled bool     `json:"disabled"`
}

const (
	showtimeRenderTimeout = 3 * time.Second
	seatRenderTimeout     = 6 * time.Second
	showtimePollInterval  = 100 * time.Millisecond
)

func (adapter *Adapter) OpenSeatSelection(
	ctx context.Context,
	task *observationpb.SeatAvailabilityTask,
	seatCount int,
) (*seatmappb.LiveSeatObservation, error) {
	if err := adapter.sessionAuthenticationError(); err != nil {
		return nil, err
	}
	showtime, err := seatAvailabilityTaskDomain(task)
	if err != nil {
		return nil, err
	}
	selection, err := adapter.openSeats(ctx, showtime, seatCount)
	if err != nil {
		if errors.Is(err, ErrShowtimeClosed) {
			logging.Info(ctx, "cgv.seat_selection.closed",
				"event", "cgv.seat_selection.closed", "scenario", "seat_selection",
				"operation", "open_seat_selection", "outcome", "unavailable", "reason", err.Error(),
				"showtime_id", showtime.ID, "auditorium_id", showtime.AuditoriumID)
		} else if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			logging.ErrorUnexpected(ctx, "cgv.seat_selection.open.failed", "seat_selection", "open_seat_selection",
				"exact showtime seat page and live layout", "seat selection could not be opened", err,
				"showtime_id", showtime.ID, "auditorium_id", showtime.AuditoriumID, "seat_count", seatCount)
		}
		return nil, err
	}
	snapshot := seatSnapshotProto(selection.snapshot, showtime.AuditoriumID)
	logging.Info(ctx, "cgv.seat_selection.open.completed",
		"event", "cgv.seat_selection.open.completed", "scenario", "seat_selection",
		"operation", "open_seat_selection", "outcome", "succeeded",
		"showtime_id", showtime.ID, "auditorium_id", showtime.AuditoriumID,
		"seat_path", adapter.seatPath,
		"seat_count", len(selection.snapshot.Seats), "available_count", availableLiveSeatCount(selection.live),
		// What the schedule scan said last, to tell what its totals leave out.
		"scheduled_available", task.GetShowtime().GetAvailableSeats())
	return liveSeatObservationProto(snapshot, showtime.ID, selection.live), nil
}

// RefreshSeatSelection reuses the exact seat page opened by
// OpenSeatSelection. It avoids repeating the more expensive cinema, date, and
// showtime navigation while still validating that the page has not drifted.
func (adapter *Adapter) RefreshSeatSelection(
	ctx context.Context,
	task *observationpb.SeatAvailabilityTask,
) (*seatmappb.LiveSeatObservation, error) {
	if err := adapter.sessionAuthenticationError(); err != nil {
		return nil, err
	}
	showtime, err := seatAvailabilityTaskDomain(task)
	if err != nil {
		return nil, err
	}
	adapter.mu.Lock()
	defer adapter.mu.Unlock()
	observation, err := adapter.refreshSeatSelectionLocked(ctx, showtime)
	if err != nil {
		adapter.recordUIEvidence(ctx, "refresh_seat_selection", err)
	}
	return observation, err
}

func (adapter *Adapter) refreshSeatSelectionLocked(
	ctx context.Context,
	showtime domain.Showtime,
) (*seatmappb.LiveSeatObservation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if adapter.selectedRegion != showtime.TheaterRegion || adapter.selectedTheater != showtime.TheaterName {
		return nil, fmt.Errorf("%w: active theater does not match the seat task", ErrUIContractChanged)
	}
	if adapter.seatPage == nil || adapter.seatPage.showtime.SourceKey != showtime.SourceKey {
		return nil, fmt.Errorf("%w: the seat page is not open for the seat task", ErrUIContractChanged)
	}
	if err := adapter.verifySeatPageShowtime(adapter.seatPage.showtime); err != nil {
		return nil, err
	}
	snapshot, err := adapter.refreshSeatSnapshot(ctx, adapter.seatPage.showtime)
	if err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			logging.ErrorUnexpected(ctx, "cgv.seat_selection.refresh.failed", "seat_selection", "refresh_seat_selection",
				"fresh seat availability for the active showtime", "seat refresh failed", err,
				"showtime_id", showtime.ID, "auditorium_id", showtime.AuditoriumID)
		}
		return nil, err
	}
	live, err := adapter.selectableSeats(snapshot)
	if err != nil {
		return nil, err
	}
	protoSnapshot := seatSnapshotProto(snapshot, showtime.AuditoriumID)
	logging.Debug(ctx, "cgv.seat_selection.refresh.completed",
		"event", "cgv.seat_selection.refresh.completed", "scenario", "seat_selection",
		"operation", "refresh_seat_selection", "outcome", "succeeded",
		"showtime_id", showtime.ID, "auditorium_id", showtime.AuditoriumID,
		"seat_count", len(snapshot.Seats), "available_count", availableLiveSeatCount(snapshot.Live))
	return liveSeatObservationProto(protoSnapshot, showtime.ID, live), nil
}

func availableLiveSeatCount(seats []domain.LiveSeat) int {
	count := 0
	for _, seat := range seats {
		if seat.Available {
			count++
		}
	}
	return count
}

func seatAvailabilityTaskDomain(task *observationpb.SeatAvailabilityTask) (domain.Showtime, error) {
	if err := protovalidate.Validate(task); err != nil {
		return domain.Showtime{}, fmt.Errorf("validate seat-availability task: %w", err)
	}
	theater, auditorium, showtimeMessage := task.GetTheater(), task.GetAuditorium(), task.GetShowtime()
	if theater == nil || auditorium == nil || showtimeMessage == nil ||
		auditorium.GetTheaterId() != theater.GetId() || showtimeMessage.GetTheaterId() != theater.GetId() ||
		showtimeMessage.GetAuditorium() == nil || showtimeMessage.GetAuditorium().GetId() != auditorium.GetId() {
		return domain.Showtime{}, fmt.Errorf("%w: seat task identities do not match", ErrUIContractChanged)
	}
	showtime := showtimeDomainFromProto(showtimeMessage)
	showtime.TheaterRegion = theater.GetRegion()
	showtime.TheaterName = theater.GetName()
	if err := validateShowtimeIdentity(showtime); err != nil {
		return domain.Showtime{}, err
	}
	return showtime, nil
}

type seatSelection struct {
	live     []domain.LiveSeat
	snapshot parsedSeatSnapshot
}

func (adapter *Adapter) openSeats(
	ctx context.Context,
	showtime domain.Showtime,
	seatCount int,
) (seatSelection, error) {
	adapter.mu.Lock()
	defer adapter.mu.Unlock()
	selection, err := adapter.openSeatsLocked(ctx, showtime, seatCount)
	if err != nil {
		adapter.recordUIEvidence(ctx, "open_seat_selection", err)
		adapter.seatPage = nil
	}
	return selection, err
}

func (adapter *Adapter) openSeatsLocked(
	ctx context.Context,
	showtime domain.Showtime,
	seatCount int,
) (seatSelection, error) {
	if err := ctx.Err(); err != nil {
		return seatSelection{}, err
	}
	if showtime.TheaterRegion == "" || showtime.TheaterName == "" {
		return seatSelection{}, fmt.Errorf("%w: theater context is unavailable", ErrUIContractChanged)
	}
	adapter.partySize = seatCount
	snapshot, err := adapter.seatsOf(ctx, showtime)
	if err != nil {
		return seatSelection{}, err
	}
	adapter.seatCount = len(snapshot.Seats)
	live, err := adapter.selectableSeats(snapshot)
	if err != nil {
		return seatSelection{}, err
	}
	return seatSelection{live: live, snapshot: snapshot}, nil
}

// Ways a look reached the seats of its showtime, fastest first.
const (
	seatPathSamePage = "same_page"
	seatPathSameSite = "same_site"
	seatPathNewLoad  = "new_load"
)

// seatsOf reads the seats of a showtime by the shortest way the tab allows: a
// press on the open seat page, another date through the cinema page behind it,
// or loading the site. The first two take two to about 25 requests, a load
// more than a hundred, and CGV has refused the site after hours of loads.
func (adapter *Adapter) seatsOf(ctx context.Context, showtime domain.Showtime) (parsedSeatSnapshot, error) {
	open := adapter.seatPage
	if open != nil && open.showtime.TheaterRegion == showtime.TheaterRegion && open.showtime.TheaterName == showtime.TheaterName {
		started := time.Now()
		shown, listed := adapter.listedOnSeatPage(showtime)
		var snapshot parsedSeatSnapshot
		var err error
		if listed {
			adapter.seatPath = seatPathSamePage
			snapshot, err = adapter.changeSeatPage(ctx, shown)
		} else {
			adapter.seatPath = seatPathSameSite
			snapshot, err = adapter.openSeatPage(ctx, showtime, true)
		}
		// The kept site's list of dates is as old as its page. A date CGV
		// opened since then is missing there, so only a fresh list can say
		// that the showtime is closed.
		staleDates := !listed && errors.Is(err, ErrShowtimeClosed)
		if err == nil || !seatPageLost(err) && !staleDates {
			return snapshot, err
		}
		logging.Info(ctx, "cgv.seat_page.reopened",
			"event", "cgv.seat_page.reopened", "scenario", "seat_selection",
			"operation", "reuse_seat_page", "outcome", "site_loaded_again",
			"showtime_id", showtime.ID, "seat_path", adapter.seatPath,
			"page_age_ms", time.Since(open.openedAt).Milliseconds(),
			"duration_ms", browserDurationMs(started), "error", err.Error())
	}
	adapter.seatPath = seatPathNewLoad
	return adapter.openSeatPage(ctx, showtime, false)
}

// openSeatPage opens the showtime's seat page through the cinema page and
// returns its seats. siteLoaded goes back to the cinema page of the site the
// tab already shows instead of loading it.
func (adapter *Adapter) openSeatPage(ctx context.Context, showtime domain.Showtime, siteLoaded bool) (parsedSeatSnapshot, error) {
	var openedAt time.Time
	if siteLoaded {
		// The age is that of the loaded site: its memory grows with use.
		openedAt = adapter.seatPage.openedAt
	}
	adapter.seatPage = nil
	adapter.forgetSeatResponses()
	shown, err := adapter.openShowtime(ctx, showtime, siteLoaded)
	if err != nil {
		return parsedSeatSnapshot{}, err
	}
	shown = displayedShowtime(shown, showtime)
	if openedAt.IsZero() {
		// Not before: a wait in CGV's line does not age the page.
		openedAt = time.Now()
	}
	adapter.seatPage = &seatPage{showtime: shown, openedAt: openedAt}
	// The page asks for its seats while it opens. Only when that answer does
	// not come is it asked for again.
	snapshot, err := adapter.awaitSeatSnapshot(ctx, shown, firstSeatResponseTimeout)
	if errors.Is(err, errSeatResponseMissing) {
		return adapter.refreshSeatSnapshot(ctx, shown)
	}
	return snapshot, err
}

// selectableSeats narrows the seat data to the seats the party can choose.
// From firstPressPartySize on, the page's disabled seats say nothing about
// that, so the data alone decides and the page is not read: the party size is
// chosen only when there are seats to press. Smaller parties need the page.
func (adapter *Adapter) selectableSeats(snapshot parsedSeatSnapshot) ([]domain.LiveSeat, error) {
	if adapter.partySize >= firstPressPartySize {
		return snapshot.Live, nil
	}
	if err := adapter.configureSeatSelection(adapter.seatPage.showtime, adapter.partySize); err != nil {
		return nil, err
	}
	raw, err := adapter.validatedSeatNodes(len(snapshot.Seats))
	if err != nil {
		return nil, err
	}
	return intersectAvailability(snapshot.Live, raw, adapter.partySize), nil
}

// chooseTheater shows the cinema page with the showtime's theater chosen.
func (adapter *Adapter) chooseTheater(ctx context.Context, showtime domain.Showtime, siteLoaded bool) error {
	region := showtime.TheaterRegion
	if region == "" {
		region = adapter.selectedRegion
	}
	if region == "" {
		return fmt.Errorf("%w: theater region is unavailable", ErrUIContractChanged)
	}
	if siteLoaded {
		return adapter.returnToCinema(ctx, showtime.TheaterName)
	}
	return adapter.selectCinemaTheater(ctx, region, showtime.TheaterName)
}

func (adapter *Adapter) openShowtime(ctx context.Context, showtime domain.Showtime, siteLoaded bool) (domain.Showtime, error) {
	if err := adapter.chooseTheater(ctx, showtime, siteLoaded); err != nil {
		return domain.Showtime{}, err
	}
	var rows []providerScheduleRow
	if err := adapter.throughSiteQueue(ctx, func() (err error) {
		if err = adapter.selectDate(showtime.Date); err != nil {
			return err
		}
		if rows, err = adapter.awaitScheduleRows(showtimeSiteNo(showtime.SourceKey), showtime.Date); err != nil {
			return fmt.Errorf("capture commanded CGV showtime: %w", err)
		}
		return nil
	}); err != nil {
		return domain.Showtime{}, err
	}
	providerShowtime, err := commandedShowtime(rows, showtime)
	if err != nil {
		return domain.Showtime{}, err
	}
	clicked, err := adapter.clickExactShowtime(providerShowtime)
	if err != nil {
		return domain.Showtime{}, err
	}
	if !clicked {
		return domain.Showtime{}, fmt.Errorf("%w: exact showtime %s was not found (tuple=%s, service_date=%s, provider_clock=%s-%s)", ErrUIContractChanged, showtime.ID, providerShowtime.SourceKey, providerShowtime.Date, providerShowtime.ProviderStartsAt, providerShowtime.ProviderEndsAt)
	}
	if err := adapter.waitForSeatSelectionPage(ctx); err != nil {
		return domain.Showtime{}, err
	}
	nonMember, err := adapter.clickButtonExact("비회원 예매")
	if err != nil {
		return domain.Showtime{}, err
	}
	if nonMember {
		if err := adapter.wait(500 * time.Millisecond); err != nil {
			return domain.Showtime{}, err
		}
	}
	loginRequired, err := adapter.bodyContains("CGV 회원 로그인이 필요한 서비스")
	if err != nil {
		return domain.Showtime{}, err
	}
	if loginRequired {
		return domain.Showtime{}, ErrAuthenticationRequired
	}
	return providerShowtime, nil
}

// commandedShowtime resolves the command tuple against the fresh provider
// response. The returned display projection is the only identity allowed at
// the DOM boundary; command display text is never trusted for this lookup.
func commandedShowtime(rows []providerScheduleRow, command domain.Showtime) (domain.Showtime, error) {
	if err := validateShowtimeIdentity(command); err != nil {
		return domain.Showtime{}, err
	}
	var matches []providerScheduleRow
	// sameDay is set once the response is known to describe the commanded
	// theater and date. Without it a missing row says nothing about the
	// showtime: the page may be showing another theater or day.
	sameDay := false
	for _, row := range rows {
		if strings.HasPrefix(command.SourceKey, showtimeDayPrefix(row.SiteNo, row.Date)) {
			sameDay = true
		}
		if showtimeSourceKey(row.SiteNo, row.Date, row.AuditoriumNo, row.Sequence) != command.SourceKey {
			continue
		}
		if catalogID(providerCGV, "movie", row.MovieNo) != command.MovieID {
			return domain.Showtime{}, fmt.Errorf("%w: provider tuple movie does not match command", ErrUIContractChanged)
		}
		matches = append(matches, row)
	}
	if len(matches) == 0 {
		if !sameDay {
			return domain.Showtime{}, fmt.Errorf(
				"%w: CGV schedule response does not cover the theater and date of %s", ErrUIContractChanged, command.SourceKey)
		}
		return domain.Showtime{}, fmt.Errorf("%w: %s is no longer in CGV's schedule", ErrShowtimeClosed, command.SourceKey)
	}
	if len(matches) != 1 {
		return domain.Showtime{}, fmt.Errorf("%w: expected one provider row for %s, got %d", ErrUIContractChanged, command.SourceKey, len(matches))
	}
	entry, err := scheduleEntryFromProviderRow(matches[0], domain.Theater{
		ID: command.TheaterID, Name: command.TheaterName,
	})
	if err != nil {
		return domain.Showtime{}, fmt.Errorf("%w: provider showtime display projection is incomplete: %w", ErrUIContractChanged, err)
	}
	if entry.Showtime.Date != command.Date {
		return domain.Showtime{}, fmt.Errorf("%w: provider schedule date does not match command", ErrUIContractChanged)
	}
	return entry.Showtime, nil
}

func (adapter *Adapter) clickExactShowtime(showtime domain.Showtime) (bool, error) {
	if err := validateShowtimeIdentity(showtime); err != nil {
		return false, err
	}
	if showtime.ProviderStartsAt == "" || showtime.ProviderEndsAt == "" {
		return false, fmt.Errorf("%w: provider schedule clocks are missing", ErrUIContractChanged)
	}
	// CGV schedule buttons expose display text only; the authoritative tuple was
	// captured from searchMovScnInfo before this boundary. Never infer identity
	// from DOM attributes or silently choose among duplicate display rows. Seat
	// availability is deliberately excluded because it can change between the
	// provider response and the rendered button.
	expression := fmt.Sprintf(`(() => {
		const expectedRow = [%s, %s];
		const expectedButton = [%s, %s];
		const normalize = value => (value || '').replace(/\s+/g, ' ').trim();
		const scopeText = element => {
			const values = [];
			let current = element;
			for (let depth = 0; current && depth < 6; depth += 1, current = current.parentElement) {
				values.push(normalize(current.innerText || current.textContent));
			}
			return values.join(' ');
		};
		// "4관" inside "14관" is another auditorium's name.
		const namesAuditorium = text => {
			const name = normalize(expectedRow[1]);
			for (let at = text.indexOf(name); at >= 0; at = text.indexOf(name, at + 1)) {
				if (at === 0 || !/[0-9]/.test(text[at - 1])) return true;
			}
			return false;
		};
		// Two auditoriums can show the same film at the same time. The row then
		// names both, so the button whose own group names the auditorium wins.
		const auditoriumDepth = element => {
			let current = element;
			for (let depth = 0; current && depth < 6; depth += 1, current = current.parentElement) {
				if (namesAuditorium(normalize(current.innerText || current.textContent))) return depth;
			}
			return 6;
		};
		let rendered = window.__cinekoQueryAll('button').filter(candidate => {
			const buttonText = normalize(candidate.innerText || candidate.textContent);
			const renderedText = scopeText(candidate);
			return renderedText.includes(normalize(expectedRow[0])) && namesAuditorium(renderedText) &&
				expectedButton.every(value => buttonText.includes(normalize(value)));
		});
		if (rendered.length > 1) {
			const depths = rendered.map(auditoriumDepth);
			const nearest = Math.min(...depths);
			rendered = rendered.filter((_, index) => depths[index] === nearest);
		}
		const matches = rendered.filter(candidate => !candidate.disabled);
		if (matches.length !== 1) {
			return {count: matches.length, clicked: false, closed: matches.length === 0 && rendered.length > 0};
		}
		matches[0].scrollIntoView({block: 'center'});
		matches[0].click();
		return {count: 1, clicked: true, closed: false};
	})()`, jsString(showtime.Movie), jsString(showtime.AuditoriumName), jsString(showtime.ProviderStartsAt), jsString(showtime.ProviderEndsAt))
	type clickResult struct {
		Count   int  `json:"count"`
		Clicked bool `json:"clicked"`
		// Closed means CGV renders the showtime but takes no bookings for
		// it, for example "예매종료" once the screening has started.
		Closed bool `json:"closed"`
	}
	var result clickResult
	deadline := time.Now().Add(showtimeRenderTimeout)
	for {
		result = clickResult{}
		if err := adapter.evaluate(expression, &result); err != nil {
			return false, err
		}
		if result.Count > 1 {
			return false, fmt.Errorf("%w: showtime display is ambiguous for provider tuple %s", ErrUIContractChanged, showtime.SourceKey)
		}
		if result.Closed {
			return false, fmt.Errorf("%w: %s is rendered but not bookable", ErrShowtimeClosed, showtime.SourceKey)
		}
		if result.Clicked || !time.Now().Before(deadline) {
			return result.Clicked, nil
		}
		if err := adapter.wait(showtimePollInterval); err != nil {
			return false, err
		}
	}
}

func (adapter *Adapter) configureSeatSelection(showtime domain.Showtime, seatCount int) error {
	if err := adapter.selectPartySize(seatCount); err != nil {
		return err
	}
	if err := adapter.verifySeatPageShowtime(showtime); err != nil {
		return err
	}
	return adapter.wait(500 * time.Millisecond)
}

// validatedSeatNodes reads the rendered seat buttons once they match the
// provider snapshot. CGV draws several hundred buttons, with or without a
// chosen party size, which takes longer than a fixed pause on a slow or busy host, so
// an incomplete map is read again until seatRenderTimeout.
func (adapter *Adapter) validatedSeatNodes(seatCount int) ([]rawSeat, error) {
	deadline := time.Now().Add(seatRenderTimeout)
	var raw []rawSeat
	for {
		var err error
		if raw, err = adapter.extractSeatNodes(); err != nil {
			return nil, err
		}
		if len(raw) == seatCount && len(raw) > 0 || !time.Now().Before(deadline) {
			break
		}
		if err := adapter.wait(showtimePollInterval); err != nil {
			return nil, err
		}
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("%w: no seat nodes found (%s)", ErrUIContractChanged, adapter.seatNodeDiagnosis())
	}
	if len(raw) != seatCount {
		return nil, fmt.Errorf(
			"%w: DOM has %d seats but refreshed snapshot has %d",
			ErrUIContractChanged, len(raw), seatCount,
		)
	}
	return raw, nil
}

// refreshSeatSnapshot presses the seat page's Refresh button and returns the
// seats CGV sends for the showtime the page shows.
func (adapter *Adapter) refreshSeatSnapshot(ctx context.Context, showtime domain.Showtime) (parsedSeatSnapshot, error) {
	adapter.forgetSeatResponses()
	if err := adapter.refuseCaptcha(); err != nil {
		return parsedSeatSnapshot{}, err
	}
	clicked, err := adapter.clickRefresh()
	if err != nil {
		return parsedSeatSnapshot{}, err
	}
	if !clicked {
		return parsedSeatSnapshot{}, fmt.Errorf("%w: seat Refresh button not found", ErrUIContractChanged)
	}
	snapshot, err := adapter.awaitSeatSnapshot(ctx, showtime, seatResponseTimeout)
	if errors.Is(err, errSeatResponseMissing) {
		if captcha := adapter.refuseCaptcha(); captcha != nil {
			return parsedSeatSnapshot{}, captcha
		}
	}
	return snapshot, err
}

func (adapter *Adapter) clickRefresh() (bool, error) {
	const expression = `(() => {
		const normalize = value => (value || '').replace(/\s+/g, ' ').trim();
		const button = window.__cinekoQueryAll('button').find(item => {
			const label = normalize(item.getAttribute('aria-label') || item.title || item.innerText || item.textContent);
			return !item.disabled && (label === '새로고침' || label === 'Refresh');
		});
		if (!button) return false;
		button.click();
		return true;
	})()`
	var clicked bool
	err := adapter.evaluate(expression, &clicked)
	return clicked, err
}

// verifySeatPageShowtime checks the fields CGV renders after navigation. The
// seat page has no provider tuple in its DOM, so a mismatch is a hard stop.
func (adapter *Adapter) verifySeatPageShowtime(showtime domain.Showtime) error {
	if err := validateShowtimeIdentity(showtime); err != nil {
		return err
	}
	providerDates, err := showtimeDateDisplayVariants(showtime.Date)
	if err != nil {
		return err
	}
	civilDate := showtime.CivilDate
	if civilDate == "" {
		civilDate = showtime.Date
	}
	civilDates, err := showtimeDateDisplayVariants(civilDate)
	if err != nil {
		return err
	}
	type display struct {
		Dates []string `json:"dates"`
		Start string   `json:"start"`
		End   string   `json:"end"`
	}
	// Keep the date and both clocks paired: service-day 25:00 is not
	// interchangeable with 01:00 on the same calendar day.
	variants := []display{{civilDates, showtime.StartsAt, showtime.EndsAt}}
	if showtime.ProviderStartsAt != "" && showtime.ProviderEndsAt != "" {
		variants = append(variants, display{providerDates, showtime.ProviderStartsAt, showtime.ProviderEndsAt})
	}
	encoded, err := json.Marshal(variants)
	if err != nil {
		return err
	}
	expression := fmt.Sprintf(`(() => {
		const text = (document.body && (document.body.innerText || document.body.textContent) || '').replace(/\s+/g, ' ').trim();
		const displays = %s;
		// The seat page lists every showtime of the auditorium, so the clocks
		// are read from the one it marks as chosen when it marks any.
		const chosen = Array.from(document.querySelectorAll('button[aria-pressed="true"]'))
			.map(button => (button.innerText || button.textContent || '').replace(/\s+/g, ' ').trim())
			.filter(label => /\d{1,2}:\d{2}/.test(label));
		const clocks = chosen.length ? chosen : [text];
		return {
			movie: text.includes(%s),
			theater: text.includes(%s),
			auditorium: text.includes(%s),
			schedule: displays.some(value => value.dates.some(date => text.includes(date)) &&
				clocks.some(label => label.includes(value.start) && label.includes(value.end)))
		};
	})()`, encoded, jsString(showtime.Movie), jsString(showtime.TheaterName), jsString(showtime.AuditoriumName))
	var result struct {
		Movie      bool `json:"movie"`
		Theater    bool `json:"theater"`
		Auditorium bool `json:"auditorium"`
		Schedule   bool `json:"schedule"`
	}
	if err := adapter.evaluate(expression, &result); err != nil {
		return err
	}
	if !result.Movie || !result.Theater || !result.Auditorium || !result.Schedule {
		return fmt.Errorf("%w: seat-page showtime display does not match provider tuple %s", ErrUIContractChanged, showtime.SourceKey)
	}
	return nil
}

func validateShowtimeIdentity(showtime domain.Showtime) error {
	parts := strings.Split(strings.TrimSpace(showtime.SourceKey), "/")
	if strings.TrimSpace(showtime.ProviderID) != providerCGV || len(parts) != 4 {
		return fmt.Errorf("%w: provider showtime tuple is incomplete", ErrUIContractChanged)
	}
	for _, part := range parts {
		if strings.TrimSpace(part) == "" {
			return fmt.Errorf("%w: provider showtime tuple is incomplete", ErrUIContractChanged)
		}
	}
	for name, value := range map[string]string{
		"movie": showtime.Movie, "theater": showtime.TheaterName,
		"auditorium": showtime.AuditoriumName, "date": showtime.Date, "start": showtime.StartsAt,
		"end": showtime.EndsAt,
	} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%w: showtime %s display identity is incomplete", ErrUIContractChanged, name)
		}
	}
	return nil
}

func showtimeDateDisplayVariants(isoDate string) ([]string, error) {
	parsed, err := time.ParseInLocation(time.DateOnly, isoDate, domain.KoreaLocation)
	if err != nil {
		return nil, fmt.Errorf("%w: showtime date %q is invalid", ErrUIContractChanged, isoDate)
	}
	return []string{
		parsed.Format(time.DateOnly),
		parsed.Format("2006.01.02"),
		parsed.Format("2006/01/02"),
		fmt.Sprintf("%d년 %d월 %d일", parsed.Year(), parsed.Month(), parsed.Day()),
		fmt.Sprintf("%d월 %d일", parsed.Month(), parsed.Day()),
		parsed.Format("01/02"),
	}, nil
}

func (adapter *Adapter) selectPartySize(count int) error {
	expression := fmt.Sprintf(`(() => {
		const target = %d;
		const normalize = value => (value || '').replace(/\s+/g, ' ').trim();
		const groups = window.__cinekoQueryAll('[role="group"]');
		let group = groups.find(item => normalize(item.getAttribute('aria-label')) === '일반');
		let button = group && window.__cinekoQueryAll('button', group)
			.find(item => !item.disabled && normalize(item.innerText || item.textContent) === String(target));
		if (!button) {
			const sections = window.__cinekoQueryAll('section,div,li')
				.filter(element => /^(일반|성인)(\s|$)/.test(normalize(element.innerText || '')));
			for (const section of sections) {
				button = window.__cinekoQueryAll('button', section)
					.find(item => !item.disabled && normalize(item.innerText || item.textContent) === String(target));
				if (button) break;
			}
		}
		if (!button) return false;
		// Pressing the chosen size again could take it back.
		if (button.getAttribute('aria-pressed') !== 'true') button.click();
		return true;
	})()`, count)
	var selected bool
	if err := adapter.evaluate(expression, &selected); err != nil {
		return err
	}
	if !selected {
		return fmt.Errorf("%w: party size %d control not found", ErrUIContractChanged, count)
	}
	return nil
}

// seatControlsScript declares seatControls(), one control per seat. CGV
// renders every seat twice, in the seat map and in a miniature of it, and
// marks both with data-seatlocno, a numeric position code. The seat name is
// therefore read from whichever text source spells one, and of two controls
// for the same seat the larger one is the seat map's. Visibility cannot tell
// them apart: CGV keeps the seat map hidden until its sheet is opened. A name
// can follow Korean text without a space, as in "연접좌석I5".
const seatControlsScript = `
	const normalize = value => (value || '').replace(/\s+/g, ' ').trim();
	const seatPattern = /(?:^|[^A-Za-z0-9])([A-Z])\s?(\d{1,2})(?![A-Za-z0-9])/i;
	const seatControls = () => {
		const marked = window.__cinekoQueryAll('[data-seatlocno]');
		const elements = marked.length ? marked : window.__cinekoQueryAll('button,[role="button"]');
		const controls = new Map();
		for (const element of elements) {
			let match = null;
			let source = '';
			for (const candidate of [
				element.getAttribute('aria-label'), element.getAttribute('title'),
				element.innerText, element.textContent, element.getAttribute('data-seatlocno')
			]) {
				source = normalize(candidate);
				match = source.match(seatPattern);
				if (match) break;
			}
			if (!match) continue;
			const rect = element.getBoundingClientRect();
			if (rect.width <= 0 || rect.height <= 0) continue;
			const label = match[1].toUpperCase() + Number(match[2]);
			const area = rect.width * rect.height;
			const known = controls.get(label);
			if (known && known.area >= area) continue;
			const classes = String(element.className || '').split(/\s+/).filter(Boolean);
			controls.set(label, {
				element, source, classes, rect, label, area,
				selected: element.getAttribute('title') === '선택됨' ||
					classes.some(value => /(?:^|_)(?:active|selected)(?:_|$)/i.test(value)),
				disabled: !!element.disabled || element.getAttribute('aria-disabled') === 'true' ||
					classes.some(value => /disabled|sold|reserved|unavailable/i.test(value))
			});
		}
		return Array.from(controls.values());
	};
`

func (adapter *Adapter) extractSeatNodes() ([]rawSeat, error) {
	const expression = `(() => {` + seatControlsScript + `
		return seatControls().map(control => ({
			label: control.label,
			source: control.source,
			classes: control.classes,
			x: control.rect.x + control.rect.width / 2,
			y: control.rect.y + control.rect.height / 2,
			disabled: control.disabled
		}));
	})()`
	var raw []rawSeat
	if err := adapter.evaluate(expression, &raw); err != nil {
		return nil, fmt.Errorf("extract seat map: %w", err)
	}
	unique := make(map[string]rawSeat, len(raw))
	for _, seat := range raw {
		unique[seat.Label] = seat
	}
	raw = raw[:0]
	for _, seat := range unique {
		raw = append(raw, seat)
	}
	sort.Slice(raw, func(i, j int) bool { return raw[i].Label < raw[j].Label })
	return raw, nil
}

// seatNodeDiagnosis describes the seat-like elements that extractSeatNodes
// rejected, so a failure names the reason instead of only the empty result.
func (adapter *Adapter) seatNodeDiagnosis() string {
	const expression = `(() => {
		const normalize = value => (value || '').replace(/\s+/g, ' ').trim();
		const queryAll = window.__cinekoQueryAll || ((selector, root = document) => Array.from(root.querySelectorAll(selector)));
		const seatText = /^[A-Z]\s?\d{1,2}$/i;
		const describe = element => {
			const rect = element.getBoundingClientRect();
			const chain = [];
			for (let node = element.parentElement; node && chain.length < 5; node = node.parentElement) {
				const box = node.getBoundingClientRect();
				const style = getComputedStyle(node);
				chain.push(node.tagName.toLowerCase() + '.' + String(node.className || '').slice(0, 40) +
					'[' + Math.round(box.width) + 'x' + Math.round(box.height) + ',' + style.display + ',' + style.visibility + ']');
			}
			return {
				html: element.outerHTML.replace(/\s+/g, ' ').slice(0, 200),
				rect: Math.round(rect.x) + ',' + Math.round(rect.y) + ' ' + rect.width.toFixed(1) + 'x' + rect.height.toFixed(1),
				visibility: getComputedStyle(element).visibility,
				chain: chain.join(' < ')
			};
		};
		const elements = queryAll('button,[role="button"],[data-seatlocno]');
		const byText = elements.filter(element => seatText.test(normalize(element.innerText || element.textContent)));
		const locno = queryAll('[data-seatlocno]');
		const sized = byText.filter(element => {
			const rect = element.getBoundingClientRect();
			return rect.width > 0 && rect.height > 0;
		});
		return JSON.stringify({
			candidates: elements.length, seat_text: byText.length, seat_text_sized: sized.length, seatlocno: locno.length,
			samples: byText.slice(0, 2).concat(byText.slice(-1)).map(describe)
		});
	})()`
	var diagnosis string
	if err := adapter.evaluate(expression, &diagnosis); err != nil {
		return "diagnosis failed: " + err.Error()
	}
	return diagnosis
}

// firstPressPartySize is the party size from which CGV's disabled seats stop
// meaning "cannot be chosen". CGV takes seats two at a time and disables a
// seat when neither pair it could form is allowed. For one or two seats that
// is every seat the request cannot contain. From three seats on it is only
// what the first press cannot take: the middle of five free seats is disabled
// until one end pair is chosen, and then completes that end's group of three.
const firstPressPartySize = 3

// intersectAvailability keeps a seat available when CGV's snapshot offers it
// and the seat map has a control that can still become part of the choice.
func intersectAvailability(live []domain.LiveSeat, raw []rawSeat, partySize int) []domain.LiveSeat {
	usable := make(map[string]bool, len(raw))
	for _, seat := range raw {
		usable[seat.Label] = !seat.Disabled || partySize >= firstPressPartySize
	}
	source := "cgv-seat-snapshot+enabled-button"
	if partySize >= firstPressPartySize {
		source = "cgv-seat-snapshot+seat-button"
	}
	result := append([]domain.LiveSeat(nil), live...)
	for index := range result {
		result[index].Available = result[index].Available && usable[result[index].Label]
		result[index].Source = source
	}
	return result
}

func normalizeAxis(value, minimum, maximum float64) float64 {
	if maximum == minimum {
		return 0.5
	}
	return (value - minimum) / (maximum - minimum)
}

func inferSeatType(source string, classes []string) domain.SeatType {
	haystack := strings.ToLower(source + " " + strings.Join(classes, " "))
	for _, candidate := range []struct {
		keywords []string
		seatType domain.SeatType
	}{
		{[]string{"wheel", "휠체어"}, domain.SeatTypeWheelchair},
		{[]string{"companion", "보호자"}, domain.SeatTypeCompanion},
		{[]string{"couple", "sweetbox", "커플"}, domain.SeatTypeCouple},
		{[]string{"tempur", "bed", "템퍼"}, domain.SeatTypeBed},
		{[]string{"recliner", "stressless", "리클라이너"}, domain.SeatTypeRecliner},
		{[]string{"premium", "primium", "프리미엄"}, domain.SeatTypePremium},
		{[]string{"prime", "프라임"}, domain.SeatTypePrime},
		{[]string{"4dx", "motion", "모션"}, domain.SeatTypeMotion},
	} {
		for _, keyword := range candidate.keywords {
			if strings.Contains(haystack, keyword) {
				return candidate.seatType
			}
		}
	}
	if haystack != "" {
		return domain.SeatTypeStandard
	}
	return domain.SeatTypeUnknown
}
