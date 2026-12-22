package cgv

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cineko-org/client/internal/domain"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	"google.golang.org/protobuf/proto"
)

type scheduleEntry struct {
	Showtime       domain.Showtime
	AuditoriumName string
	ScreenTypes    []string
	SiteNo         string
	ScreenNo       string
}

func (adapter *Adapter) ResolveTheater(
	ctx context.Context,
	ref *catalogpb.Theater,
) (*catalogpb.Theater, error) {
	adapter.mu.Lock()
	defer adapter.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ref == nil {
		return nil, errors.New("theater is required")
	}
	if err := adapter.selectCinemaTheater(ctx, ref.GetRegion(), ref.GetName()); err != nil {
		return nil, err
	}
	return proto.CloneOf(ref), nil
}

func (adapter *Adapter) DiscoverAuditoriums(
	ctx context.Context,
	theater *catalogpb.Theater,
	targetDates []string,
) ([]*catalogpb.Auditorium, error) {
	adapter.mu.Lock()
	defer adapter.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if theater == nil {
		return nil, errors.New("theater is required")
	}
	if err := adapter.selectCinemaTheater(ctx, theater.GetRegion(), theater.GetName()); err != nil {
		return nil, err
	}

	byName := make(map[string]*catalogpb.Auditorium)
	for _, targetDate := range targetDates {
		if err := adapter.selectDate(targetDate); err != nil {
			continue
		}
		entries, err := adapter.extractSchedules(targetDate, theaterDomainFromProto(theater))
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			observation := byName[entry.AuditoriumName]
			if observation == nil {
				id := entry.Showtime.AuditoriumID
				theaterID := theater.GetId()
				name := entry.AuditoriumName
				capacity := boundedInt32(entry.Showtime.Capacity)
				siteNo := entry.SiteNo
				screenNo := entry.ScreenNo
				observation = catalogpb.Auditorium_builder{
					Id: &id, TheaterId: &theaterID,
					Identity: catalogpb.AuditoriumIdentity_builder{Cgv: catalogpb.CgvAuditoriumIdentity_builder{
						SiteNo: &siteNo, ScreenNo: &screenNo,
					}.Build()}.Build(),
					Name:        &name,
					ScreenTypes: append([]string(nil), entry.ScreenTypes...), Capacity: &capacity,
				}.Build()
				byName[entry.AuditoriumName] = observation
			}
			if capacity := boundedInt32(entry.Showtime.Capacity); capacity > observation.GetCapacity() {
				observation.SetCapacity(capacity)
			}
			observation.SetScreenTypes(mergeStrings(observation.GetScreenTypes(), entry.ScreenTypes))
		}
	}

	observations := make([]*catalogpb.Auditorium, 0, len(byName))
	for _, observation := range byName {
		observations = append(observations, observation)
	}
	sort.Slice(observations, func(i, j int) bool {
		return observations[i].GetName() < observations[j].GetName()
	})
	return observations, nil
}

// CaptureSchedules returns a complete, unfiltered snapshot for every requested
// date. Date-level failures stay attached to that date so an unavailable page
// can never be mistaken for evidence that no showtimes existed.
func (adapter *Adapter) CaptureSchedules(
	ctx context.Context,
	theater domain.Theater,
	targetDates []string,
) ([]domain.ScheduleCapture, error) {
	adapter.mu.Lock()
	defer adapter.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := adapter.selectCinemaTheater(ctx, theater.Region, theater.Name); err != nil {
		return nil, err
	}
	result := make([]domain.ScheduleCapture, 0, len(targetDates))
	for _, targetDate := range targetDates {
		capture := domain.ScheduleCapture{TargetDate: targetDate}
		if err := adapter.selectDate(targetDate); err != nil {
			capture.Error = err.Error()
			result = append(result, capture)
			continue
		}
		entries, err := adapter.extractSchedules(targetDate, theater)
		if err != nil {
			capture.Error = err.Error()
			result = append(result, capture)
			continue
		}
		capture.Complete = true
		capture.Showtimes = make([]domain.Showtime, 0, len(entries))
		for _, entry := range entries {
			capture.Showtimes = append(capture.Showtimes, entry.Showtime)
		}
		sort.Slice(capture.Showtimes, func(i, j int) bool {
			return domain.ShowtimeOccurrenceKey(capture.Showtimes[i]) < domain.ShowtimeOccurrenceKey(capture.Showtimes[j])
		})
		result = append(result, capture)
	}
	return result, nil
}

type siteLoadNoticeKey struct{}

// WithSiteLoadNotice calls loading before the look loads CGV's site, which
// takes more than a hundred requests. An open page is used without it.
func WithSiteLoadNotice(ctx context.Context, loading func()) context.Context {
	return context.WithValue(ctx, siteLoadNoticeKey{}, loading)
}

func (adapter *Adapter) selectCinemaTheater(ctx context.Context, region, theater string) error {
	if loading, ok := ctx.Value(siteLoadNoticeKey{}).(func()); ok {
		loading()
	}
	adapter.resetScheduleResponses()
	if err := adapter.navigate(bookingCinemaURL); err != nil {
		return fmt.Errorf("open CGV cinema booking: %w", err)
	}
	if err := adapter.throughSiteQueue(ctx, func() error {
		return adapter.selectCinemaControls(region, theater)
	}); err != nil {
		return err
	}
	if err := adapter.wait(200 * time.Millisecond); err != nil {
		return err
	}
	if exists, _ := adapter.buttonExists("극장선택"); exists {
		_, _ = adapter.clickButtonExact("극장선택")
	}
	if err := adapter.wait(800 * time.Millisecond); err != nil {
		return err
	}
	if err := adapter.closeTheaterPicker(); err != nil {
		return err
	}
	adapter.selectedTheater = theater
	adapter.selectedRegion = region
	return nil
}

func (adapter *Adapter) selectCinemaControls(region, theater string) error {
	openedFavorites := false
	if err := adapter.waitForCinemaButton("region "+region, func() (bool, error) {
		clicked, err := adapter.clickButtonPrefix(region + "(")
		if clicked || err != nil {
			return clicked, err
		}
		if !openedFavorites {
			openedFavorites, err = adapter.clickButtonExact("자주가는 CGV 목록 수정")
		}
		return false, err
	}); err != nil {
		return err
	}
	return adapter.waitForCinemaButton("theater "+theater, func() (bool, error) {
		return adapter.clickButtonExact(theater)
	})
}

// closeTheaterPicker closes CGV's theater list when it is still open after
// the theater was chosen. The list stays up when the chosen theater was
// already selected, and an open dialog then hides the seat page behind it.
func (adapter *Adapter) closeTheaterPicker() error {
	expression := fmt.Sprintf(`(() => {
		const normalize = value => (value || '').replace(/\s+/g, ' ').trim();
		const queryAll = window.__cinekoQueryAll || ((selector, root = document) => Array.from(root.querySelectorAll(selector)));
		const shown = element => {
			const style = getComputedStyle(element);
			if (style.display === 'none' || style.visibility === 'hidden' || Number(style.opacity) === 0) return false;
			const rect = element.getBoundingClientRect();
			return rect.width > 0 && rect.height > 0;
		};
		const markers = %s;
		const picker = queryAll('[role="dialog"],[aria-modal="true"],dialog').filter(shown).find(dialog => {
			const text = normalize(dialog.innerText || dialog.textContent);
			return markers.every(marker => text.includes(marker));
		});
		if (!picker) return false;
		const close = queryAll('button', picker)
			.find(button => shown(button) && !button.disabled && normalize(button.innerText || button.textContent) === '닫기');
		if (!close) return false;
		close.click();
		return true;
	})()`, jsStringList(theaterPickerMarkers))
	var closed bool
	if err := adapter.evaluate(expression, &closed); err != nil {
		return fmt.Errorf("close CGV theater picker: %w", err)
	}
	if !closed {
		return nil
	}
	return adapter.wait(300 * time.Millisecond)
}

// DOMContentLoaded does not imply that CGV's SPA has rendered its controls.
// Retry only local DOM inspection, not navigation or provider requests.
func (adapter *Adapter) waitForCinemaButton(description string, click func() (bool, error)) error {
	deadline := time.Now().Add(showtimeRenderTimeout)
	for {
		clicked, err := click()
		if err != nil {
			return err
		}
		if clicked {
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("%w: %s button did not become ready", ErrUIContractChanged, description)
		}
		if err := adapter.wait(showtimePollInterval); err != nil {
			return err
		}
	}
}

// dateStripButton is one entry of CGV's date strip: "오늘 19", "내일 20",
// "월 21" or, on the first day of a month, "금 1.1".
type dateStripButton struct {
	// marker is 오늘, 내일 or a weekday.
	marker string
	// month is zero unless the label spells it.
	month int
	day   int
}

var (
	dateStripPattern = regexp.MustCompile(
		`^(?:(오늘|내일|[일월화수목금토])(\d{1,2})(?:\.(\d{1,2}))?|(\d{1,2})(?:\.(\d{1,2}))?(오늘|내일|[일월화수목금토]))$`)
	dateStripWeekdays = []string{"일", "월", "화", "수", "목", "금", "토"}
)

// parseDateStripButton reads a button label as a date-strip entry. Order,
// spacing and punctuation vary, so only digits, Hangul and the month dot are
// compared. Any other text means the button is not a date.
func parseDateStripButton(label string) (dateStripButton, bool) {
	compact := strings.Map(func(character rune) rune {
		if character >= '0' && character <= '9' || character >= '가' && character <= '힣' || character == '.' {
			return character
		}
		return -1
	}, label)
	match := dateStripPattern.FindStringSubmatch(compact)
	if match == nil {
		return dateStripButton{}, false
	}
	marker, first, second := match[1], match[2], match[3]
	if marker == "" {
		marker, first, second = match[6], match[4], match[5]
	}
	button := dateStripButton{marker: marker}
	button.day, _ = strconv.Atoi(first)
	if second != "" {
		button.month = button.day
		button.day, _ = strconv.Atoi(second)
	}
	return button, true
}

// shows reports whether the button stands for the target date. CGV's "오늘"
// is its service day, which runs past midnight: at 01:00 on the 20th the
// strip still reads "오늘 19 · 내일 20". The clock therefore only bounds what
// "오늘" and "내일" may mean, and the day number decides.
func (button dateStripButton) shows(target, now time.Time) bool {
	if button.day != target.Day() || button.month != 0 && button.month != int(target.Month()) {
		return false
	}
	sameDate := func(offset int) bool {
		return now.AddDate(0, 0, offset).Format(time.DateOnly) == target.Format(time.DateOnly)
	}
	switch button.marker {
	case "오늘":
		return sameDate(0) || sameDate(-1)
	case "내일":
		return sameDate(0) || sameDate(1)
	default:
		return button.marker == dateStripWeekdays[target.Weekday()]
	}
}

func (adapter *Adapter) selectDate(isoDate string) error {
	target, err := time.ParseInLocation(time.DateOnly, isoDate, domain.KoreaLocation)
	if err != nil {
		return err
	}
	// The strip is rendered by CGV's SPA after the theater is chosen. A first
	// read can meet it empty, without the date or with the date disabled, so
	// only the deadline decides that the date is not offered.
	deadline := time.Now().Add(showtimeRenderTimeout)
	for {
		state, err := adapter.clickDateStripButton(target, time.Now().In(domain.KoreaLocation))
		if err != nil {
			return err
		}
		if state.clicked {
			return adapter.wait(500 * time.Millisecond)
		}
		if !time.Now().Before(deadline) {
			return state.missingDate(isoDate)
		}
		if err := adapter.wait(showtimePollInterval); err != nil {
			return err
		}
	}
}

type dateStripState struct {
	// dates counts the date buttons the page shows at all.
	dates    int
	clicked  bool
	disabled bool
}

// missingDate says why the date could not be chosen.
func (state dateStripState) missingDate(isoDate string) error {
	switch {
	case state.disabled:
		return fmt.Errorf("%w: CGV lists %s without a bookable schedule", ErrShowtimeClosed, isoDate)
	case state.dates > 0:
		return fmt.Errorf("%w: %s is outside the dates CGV offers", ErrShowtimeClosed, isoDate)
	default:
		return fmt.Errorf("%w: target date %s is not selectable", ErrUIContractChanged, isoDate)
	}
}

func (adapter *Adapter) clickDateStripButton(target, now time.Time) (dateStripState, error) {
	var buttons []struct {
		Label    string `json:"label"`
		Disabled bool   `json:"disabled"`
	}
	if err := adapter.evaluate(`(() => window.__cinekoQueryAll('button')
		.map(button => ({
			label: (button.innerText || button.textContent || '').replace(/\s+/g, ' ').trim(),
			disabled: Boolean(button.disabled)
		}))
		.filter(button => button.label))()`, &buttons); err != nil {
		return dateStripState{}, fmt.Errorf("read CGV date buttons: %w", err)
	}
	var state dateStripState
	for _, candidate := range buttons {
		button, isDate := parseDateStripButton(candidate.Label)
		if !isDate {
			continue
		}
		state.dates++
		if !button.shows(target, now) {
			continue
		}
		if candidate.Disabled {
			state.disabled = true
			continue
		}
		clicked, err := adapter.clickButtonExact(normalize(candidate.Label))
		if err != nil {
			return dateStripState{}, err
		}
		if clicked {
			state.clicked = true
			return state, nil
		}
	}
	return state, nil
}

func (adapter *Adapter) extractSchedules(
	date string,
	theater domain.Theater,
) ([]scheduleEntry, error) {
	raw, err := adapter.awaitScheduleRows(theater.SourceKey, date)
	if err != nil {
		return nil, err
	}
	entries := make([]scheduleEntry, 0, len(raw))
	for _, row := range raw {
		entry, err := scheduleEntryFromProviderRow(row, theater)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func scheduleEntryFromProviderRow(row providerScheduleRow, theater domain.Theater) (scheduleEntry, error) {
	auditoriumName, screenTypes := parseAuditorium("", row.AuditoriumName)
	if auditoriumName == "" {
		return scheduleEntry{}, fmt.Errorf("CGV schedule row %q has no auditorium display name", row.Sequence)
	}
	showtimeSource := showtimeSourceKey(row.SiteNo, row.Date, row.AuditoriumNo, row.Sequence)
	movieSource := strings.TrimSpace(row.MovieNo)
	auditoriumSource := auditoriumSourceKey(row.SiteNo, row.AuditoriumNo)
	startClock := providerClockDisplay(row.StartClock)
	endClock := providerClockDisplay(row.EndClock)
	civilDate := providerCivilDate(row.Date, row.StartClock)
	if startClock == "" || endClock == "" || civilDate == "" {
		return scheduleEntry{}, fmt.Errorf("CGV schedule row %q has invalid clock range", row.Sequence)
	}
	showtime := domain.Showtime{
		ID:         catalogID(providerCGV, "showtime", showtimeSource),
		ProviderID: providerCGV, SourceKey: showtimeSource,
		MovieID: catalogID(providerCGV, "movie", movieSource), Movie: row.MovieTitle,
		TheaterID: theater.ID, TheaterName: theater.Name,
		AuditoriumID:   catalogID(providerCGV, "auditorium", auditoriumSource),
		AuditoriumName: auditoriumName, ScreenTypes: screenTypes,
		Date: row.Date, CivilDate: civilDate, StartsAt: startClock, EndsAt: endClock,
		ProviderStartsAt: providerServiceClockDisplay(row.StartClock), ProviderEndsAt: providerServiceClockDisplay(row.EndClock),
		AvailableSeats: row.Available, Capacity: row.Capacity,
		SoldOut: row.Available == 0, ObservedAt: time.Now(),
		SourceLabel: strings.Join([]string{startClock, endClock, row.MovieTitle, auditoriumName}, " "),
	}
	return scheduleEntry{
		Showtime: showtime, AuditoriumName: auditoriumName, ScreenTypes: screenTypes,
		SiteNo: strings.TrimSpace(row.SiteNo), ScreenNo: strings.TrimSpace(row.AuditoriumNo),
	}, nil
}

func parseAuditorium(group, structuredName string) (string, []string) {
	group = normalize(group)
	structuredName = normalize(structuredName)
	types := detectScreenTypes(group + " " + structuredName)
	if structuredName != "" {
		return structuredName, types
	}
	if group == "" || group == "2D" || group == "3D" {
		return "", types
	}
	name := group
	for _, token := range []string{
		"SCREENX DOLBY ATMOS mix 2D", "IMAX LASER 2D", "ULTRA 4DX 2D",
		"SCREENX 2D", "4DX 2D", "DOLBY ATMOS 2D", "2D", "3D",
	} {
		name = strings.TrimSpace(strings.TrimSuffix(name, token))
	}
	return name, types
}

func detectScreenTypes(value string) []string {
	upper := strings.ToUpper(value)
	var types []string
	for _, screenType := range []string{
		"ULTRA 4DX", "SCREENX", "IMAX", "4DX", "DOLBY ATMOS", "PREMIUM",
		"CINE DE CHEF", "CGV아트하우스", "LASER", "2D", "3D",
	} {
		if strings.Contains(upper, strings.ToUpper(screenType)) {
			types = append(types, screenType)
		}
	}
	return types
}

func normalize(value string) string { return strings.Join(strings.Fields(value), " ") }

func mergeStrings(left, right []string) []string {
	seen := make(map[string]struct{}, len(left)+len(right))
	merged := make([]string, 0, len(left)+len(right))
	for _, values := range [][]string{left, right} {
		for _, value := range values {
			if _, exists := seen[value]; exists {
				continue
			}
			seen[value] = struct{}{}
			merged = append(merged, value)
		}
	}
	return merged
}

func providerClockDisplay(raw string) string {
	hour, minute, err := parseProviderClock(raw)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%02d:%02d", hour%24, minute)
}

func providerServiceClockDisplay(raw string) string {
	hour, minute, err := parseProviderClock(raw)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%02d:%02d", hour, minute)
}

func providerCivilDate(date, rawClock string) string {
	hour, minute, err := parseProviderClock(rawClock)
	if err != nil {
		return ""
	}
	base, err := time.ParseInLocation(time.DateOnly, strings.TrimSpace(date), domain.KoreaLocation)
	if err != nil {
		return ""
	}
	return base.Add(time.Duration(hour*60+minute) * time.Minute).Format(time.DateOnly)
}

func theaterSourceKey(siteNo string) string { return strings.TrimSpace(siteNo) }

func auditoriumSourceKey(siteNo, auditoriumNo string) string {
	return strings.Join([]string{theaterSourceKey(siteNo), strings.TrimSpace(auditoriumNo)}, "/")
}

// showtimeDayPrefix is the part of a showtime source key shared by every
// showtime of one theater on one date.
func showtimeDayPrefix(siteNo, date string) string {
	return theaterSourceKey(siteNo) + "/" + strings.TrimSpace(date) + "/"
}

// showtimeSiteNo returns the theater part of a showtime source key.
func showtimeSiteNo(sourceKey string) string {
	site, _, _ := strings.Cut(strings.TrimSpace(sourceKey), "/")
	return theaterSourceKey(site)
}

func showtimeSourceKey(siteNo, date, auditoriumNo, sequence string) string {
	return strings.Join([]string{
		theaterSourceKey(siteNo), strings.TrimSpace(date), strings.TrimSpace(auditoriumNo), strings.TrimSpace(sequence),
	}, "/")
}
