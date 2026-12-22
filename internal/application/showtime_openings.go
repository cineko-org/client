package application

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	commonpb "github.com/cineko-org/contracts/v3/gen/go/cineko/common"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"

	"github.com/cineko-org/client/internal/domain"
)

const (
	// openingPrecision is the widest window between the last read that did
	// not list a showtime and the first that did, for the opening to count in
	// the statistics. Monitored dates are read every 15 to 30 seconds and
	// surveyed theaters' dates every few minutes, so a wider window means the
	// scanner was stopped.
	openingPrecision = 15 * time.Minute
	// openingRetention keeps an opening this long after it was seen.
	openingRetention = 365 * 24 * time.Hour
	// recentOpeningsShown bounds the openings listed for one auditorium.
	recentOpeningsShown = 20
	// openingBaselineInterval is the longest a run goes without writing its
	// baseline while it reads schedules. A crash loses at most this much of
	// it, which only widens the windows of showtimes listed across the crash.
	openingBaselineInterval = time.Minute
	// MaxSurveyTheaters bounds the theaters read in full for the statistics.
	// Each adds about six schedule requests to a scan every 30 to 60 seconds.
	MaxSurveyTheaters = 4
)

// ErrInvalidSurvey reports a survey theater list that cannot be kept.
var ErrInvalidSurvey = errors.New("invalid survey theaters")

// Opening is a set of one auditorium's showtimes that CGV opened together:
// after NotBefore and no later than FirstSeen.
type Opening struct {
	TheaterID      string    `json:"theaterId"`
	TheaterName    string    `json:"theaterName,omitempty"`
	AuditoriumID   string    `json:"auditoriumId"`
	AuditoriumName string    `json:"auditoriumName,omitempty"`
	NotBefore      time.Time `json:"notBefore"`
	FirstSeen      time.Time `json:"firstSeen"`
	Dates          []string  `json:"dates"`
	Movies         []string  `json:"movies,omitempty"`
	Showtimes      int       `json:"showtimes"`
}

// openedAt is the middle of the window the opening lies in.
func (opening Opening) openedAt() time.Time {
	return opening.NotBefore.Add(opening.FirstSeen.Sub(opening.NotBefore) / 2)
}

// OpeningHistory is what the opening statistics keep across restarts.
type OpeningHistory struct {
	// TrackingSince is when the scanner first read a schedule for the
	// statistics; no opening before it was watched.
	TrackingSince time.Time `json:"trackingSince,omitzero"`
	// SurveyTheaterIDs are the theaters read in full on every scan cycle.
	// Nil means the list was never chosen.
	SurveyTheaterIDs []string  `json:"surveyTheaterIds"`
	Openings         []Opening `json:"openings"`
}

// OpeningJournal keeps the opening history and baseline across restarts.
type OpeningJournal interface {
	LoadOpeningHistory(context.Context) (OpeningHistory, error)
	PutOpeningHistory(context.Context, OpeningHistory) error
	// LoadOpeningBaseline returns the zero baseline when none was written.
	LoadOpeningBaseline(context.Context) (OpeningBaseline, error)
	PutOpeningBaseline(context.Context, OpeningBaseline) error
}

// ScheduleScan describes one pass of the schedule scanner over a theater: it
// lists the dates on which MovieNo plays, or on which anything plays when
// MovieNo is empty, keeps those on Weekdays (all when empty), and reads some
// or all of them in full.
type ScheduleScan struct {
	TheaterID   string
	TheaterName string
	StartedAt   time.Time
	MovieNo     string
	Weekdays    []int32
	// Listed are the dates the scan listed, before choosing which to read.
	Listed []string
}

func (scan ScheduleScan) key() string { return scan.TheaterID + "\x00" + scan.MovieNo }

// missed reports whether this scan, made like current, would have listed
// date had a showtime of movieNo been on it, and did not list it.
func (scan ScheduleScan) missed(current ScheduleScan, date, movieNo string) bool {
	if scan.MovieNo != current.MovieNo || (scan.MovieNo != "" && scan.MovieNo != movieNo) || slices.Contains(scan.Listed, date) {
		return false
	}
	if len(scan.Weekdays) == 0 {
		return true
	}
	day, err := time.ParseInLocation(time.DateOnly, date, domain.KoreaLocation)
	if err != nil {
		return false
	}
	weekday := int(day.Weekday())
	return slices.ContainsFunc(scan.Weekdays, func(listed int32) bool { return int(listed) == weekday })
}

// missedSince is when this scan, if it ran (ran), last failed to list a
// showtime of movieNo on date that current lists: it would have listed the
// date had the showtime been on CGV then. It is zero when unknown.
func (scan ScheduleScan) missedSince(ran bool, current ScheduleScan, date, movieNo string) time.Time {
	if !ran || !scan.missed(current, date, movieNo) {
		return time.Time{}
	}
	return scan.StartedAt
}

// ShowtimeOpenings records when CGV first lists showtimes and reports when
// auditoriums usually open their schedules.
type ShowtimeOpenings struct {
	journal OpeningJournal
	now     func() time.Time

	mu      sync.Mutex
	loaded  bool
	history OpeningHistory
	// known maps every showtime listed in this run to its date.
	known map[string]string
	// prunedOn is the Korea date known was last pruned on.
	prunedOn string
	// read holds the last full read of each theater date in this run. A
	// zero time marks a date that was listed but could not be read.
	read map[string]time.Time
	// scans holds the last finished scan of each theater and movie in this
	// run.
	scans map[string]ScheduleScan
	// known, read and scans start from the baseline of the run before, and
	// baselineChanged tells whether they changed since it was last written.
	baselineChanged bool
	// baselineWritten is when the baseline was last written or a write
	// failed.
	baselineWritten time.Time
}

// NewShowtimeOpenings returns a recorder that keeps its history in journal.
// It records nothing until Load succeeds.
func NewShowtimeOpenings(journal OpeningJournal, now func() time.Time) *ShowtimeOpenings {
	return &ShowtimeOpenings{
		journal: journal, now: now,
		known: map[string]string{}, read: map[string]time.Time{}, scans: map[string]ScheduleScan{},
	}
}

// Load reads the history and baseline kept by earlier runs. Until it
// succeeds nothing is recorded, so a journal or baseline that cannot be read
// is never overwritten.
func (openings *ShowtimeOpenings) Load(ctx context.Context) error {
	history, err := openings.journal.LoadOpeningHistory(ctx)
	if err != nil {
		return fmt.Errorf("load showtime openings: %w", err)
	}
	baseline, err := openings.journal.LoadOpeningBaseline(ctx)
	if err != nil {
		return fmt.Errorf("load showtime opening baseline: %w", err)
	}
	openings.mu.Lock()
	defer openings.mu.Unlock()
	openings.history = history
	openings.restore(baseline)
	openings.prune(openings.now())
	openings.loaded = true
	return nil
}

// Observe records the showtimes of a read of one theater date that no
// earlier read has listed, in this run or in the baseline of the run before.
func (openings *ShowtimeOpenings) Observe(ctx context.Context, scan ScheduleScan, capture *observationpb.Capture) error {
	if capture == nil || capture.GetTargetDate() == nil {
		return nil
	}
	date := isoLocalDate(capture.GetTargetDate())
	seen := openings.now()
	if observedAt := capture.GetObservedAt(); observedAt != nil && observedAt.IsValid() {
		seen = observedAt.AsTime()
	}
	key := scan.TheaterID + "\x00" + date
	openings.mu.Lock()
	defer openings.mu.Unlock()
	if !openings.loaded {
		return nil
	}
	if !capture.GetComplete() {
		openings.markUnread(key)
		return openings.writeBaselineWhenDue(ctx)
	}
	previousRead, readBefore := openings.read[key]
	previousScan, scannedBefore := openings.scans[scan.key()]
	openings.read[key] = seen
	openings.baselineChanged = true
	openings.prune(seen)
	changed := false
	if openings.history.TrackingSince.IsZero() {
		openings.history.TrackingSince = seen
		changed = true
	}
	for _, showtime := range capture.GetShowtimes() {
		id := showtime.GetId()
		if id == "" {
			continue
		}
		if _, known := openings.known[id]; known {
			continue
		}
		openings.known[id] = date
		var notBefore time.Time
		if readBefore {
			notBefore = previousRead
		} else {
			notBefore = previousScan.missedSince(scannedBefore, scan, date, showtime.GetMovie().GetIdentity().GetCgv().GetMovieNo())
		}
		if notBefore.IsZero() || seen.Sub(notBefore) > openingPrecision {
			continue
		}
		openings.history.add(openingOf(showtime, scan, date, notBefore, seen))
		changed = true
	}
	if !changed {
		return openings.writeBaselineWhenDue(ctx)
	}
	return openings.writeHistory(ctx, seen)
}

// markUnread notes a listed date that could not be read. Whatever the read
// missed may already be listed, so the next full read cannot date it.
func (openings *ShowtimeOpenings) markUnread(key string) {
	if _, readBefore := openings.read[key]; !readBefore {
		openings.read[key] = time.Time{}
		openings.baselineChanged = true
	}
}

// FinishScan marks scan as having listed every date it would read. A later
// scan made like it dates showtimes on dates it did not list.
func (openings *ShowtimeOpenings) FinishScan(scan ScheduleScan) {
	openings.mu.Lock()
	openings.scans[scan.key()] = scan
	openings.baselineChanged = true
	openings.mu.Unlock()
}

// StalestDates picks up to limit of listed that theaterID has not read
// since readSince, those read longest ago first and those never read before
// them, in listed order on ties. Dates another scan keeps reading are left
// out.
func (openings *ShowtimeOpenings) StalestDates(theaterID string, listed []string, limit int, readSince time.Time) []string {
	openings.mu.Lock()
	lastRead := make(map[string]time.Time, len(listed))
	for _, date := range listed {
		lastRead[date] = openings.read[theaterID+"\x00"+date]
	}
	openings.mu.Unlock()
	dates := slices.DeleteFunc(slices.Clone(listed), func(date string) bool { return !lastRead[date].Before(readSince) })
	sort.SliceStable(dates, func(i, j int) bool { return lastRead[dates[i]].Before(lastRead[dates[j]]) })
	return dates[:min(len(dates), max(limit, 0))]
}

// SurveyTheaters returns the theaters read in full for the statistics, nil
// when the list was never chosen.
func (openings *ShowtimeOpenings) SurveyTheaters() []string {
	openings.mu.Lock()
	defer openings.mu.Unlock()
	return slices.Clone(openings.history.SurveyTheaterIDs)
}

// SetSurveyTheaters replaces the theaters read in full for the statistics.
func (openings *ShowtimeOpenings) SetSurveyTheaters(ctx context.Context, theaterIDs []string) error {
	if len(theaterIDs) > MaxSurveyTheaters {
		return fmt.Errorf("%w: at most %d theaters", ErrInvalidSurvey, MaxSurveyTheaters)
	}
	chosen := make([]string, 0, len(theaterIDs))
	for _, id := range theaterIDs {
		if id == "" || slices.Contains(chosen, id) {
			return fmt.Errorf("%w: theater %q is empty or repeated", ErrInvalidSurvey, id)
		}
		chosen = append(chosen, id)
	}
	openings.mu.Lock()
	defer openings.mu.Unlock()
	if !openings.loaded {
		return errors.New("showtime openings are not loaded")
	}
	previous := openings.history.SurveyTheaterIDs
	openings.history.SurveyTheaterIDs = chosen
	if err := openings.writeHistory(ctx, openings.now()); err != nil {
		openings.history.SurveyTheaterIDs = previous
		return err
	}
	return nil
}

// prune forgets showtimes and reads of past dates once a day; CGV no
// longer lists them.
func (openings *ShowtimeOpenings) prune(now time.Time) {
	today := now.In(domain.KoreaLocation).Format(time.DateOnly)
	if openings.prunedOn == today {
		return
	}
	openings.prunedOn = today
	yesterday := now.In(domain.KoreaLocation).AddDate(0, 0, -1).Format(time.DateOnly)
	for id, date := range openings.known {
		if date < yesterday {
			delete(openings.known, id)
		}
	}
	for key := range openings.read {
		if key[strings.LastIndexByte(key, 0)+1:] < yesterday {
			delete(openings.read, key)
		}
	}
	openings.baselineChanged = true
}

// retained drops openings past the retention and returns a copy of the
// history to keep.
func (openings *ShowtimeOpenings) retained(now time.Time) OpeningHistory {
	oldest := now.Add(-openingRetention)
	openings.history.Openings = slices.DeleteFunc(openings.history.Openings, func(opening Opening) bool {
		return opening.FirstSeen.Before(oldest)
	})
	history := openings.history
	history.SurveyTheaterIDs = slices.Clone(history.SurveyTheaterIDs)
	history.Openings = slices.Clone(history.Openings)
	return history
}

// add joins opening to an earlier one of the same auditorium whose window
// overlaps it, narrowing the window to both, or keeps it as a new one.
func (history *OpeningHistory) add(opening Opening) {
	for index := len(history.Openings) - 1; index >= 0; index-- {
		earlier := &history.Openings[index]
		if earlier.FirstSeen.Before(opening.NotBefore.Add(-openingPrecision)) {
			break
		}
		if earlier.TheaterID != opening.TheaterID || earlier.AuditoriumID != opening.AuditoriumID ||
			!earlier.NotBefore.Before(opening.FirstSeen) || !opening.NotBefore.Before(earlier.FirstSeen) {
			continue
		}
		earlier.NotBefore = later(earlier.NotBefore, opening.NotBefore)
		if opening.FirstSeen.Before(earlier.FirstSeen) {
			earlier.FirstSeen = opening.FirstSeen
		}
		earlier.TheaterName = cmp.Or(opening.TheaterName, earlier.TheaterName)
		earlier.AuditoriumName = cmp.Or(opening.AuditoriumName, earlier.AuditoriumName)
		earlier.Showtimes += opening.Showtimes
		earlier.Dates = mergeSorted(earlier.Dates, opening.Dates)
		for _, movie := range opening.Movies {
			if !slices.Contains(earlier.Movies, movie) {
				earlier.Movies = append(earlier.Movies, movie)
			}
		}
		return
	}
	history.Openings = append(history.Openings, opening)
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func mergeSorted(values, more []string) []string {
	for _, value := range more {
		if !slices.Contains(values, value) {
			values = append(values, value)
		}
	}
	slices.Sort(values)
	return values
}

func openingOf(showtime *catalogpb.Showtime, scan ScheduleScan, date string, notBefore, seen time.Time) Opening {
	opening := Opening{
		TheaterID: cmp.Or(showtime.GetTheaterId(), scan.TheaterID), TheaterName: scan.TheaterName,
		AuditoriumID: showtime.GetAuditorium().GetId(), AuditoriumName: showtime.GetAuditorium().GetName(),
		NotBefore: notBefore, FirstSeen: seen, Dates: []string{date}, Showtimes: 1,
	}
	if title := showtime.GetMovie().GetTitle(); title != "" {
		opening.Movies = []string{title}
	}
	return opening
}

func isoLocalDate(date *commonpb.LocalDate) string {
	return fmt.Sprintf("%04d-%02d-%02d", date.GetYear(), date.GetMonth(), date.GetDay())
}

// OpeningReport tells when each theater's auditoriums have opened
// showtimes.
type OpeningReport struct {
	// TrackingSince is when the scanner first read a schedule for the
	// statistics; nothing before it was watched.
	TrackingSince    time.Time         `json:"trackingSince,omitzero"`
	SurveyTheaterIDs []string          `json:"surveyTheaterIds"`
	Theaters         []TheaterOpenings `json:"theaters"`
}

// TheaterOpenings is the opening history of one theater's auditoriums.
type TheaterOpenings struct {
	TheaterID    string               `json:"theaterId"`
	TheaterName  string               `json:"theaterName"`
	OpeningCount int                  `json:"openingCount"`
	Auditoriums  []AuditoriumOpenings `json:"auditoriums"`
}

// AuditoriumOpenings is the opening history of one auditorium. Hours and
// Weekdays count openings by the Korea-time hour and weekday (0 is Sunday)
// in the middle of their windows.
type AuditoriumOpenings struct {
	AuditoriumID   string         `json:"auditoriumId"`
	AuditoriumName string         `json:"auditoriumName"`
	OpeningCount   int            `json:"openingCount"`
	Hours          [24]int        `json:"hours"`
	Weekdays       [7]int         `json:"weekdays"`
	Recent         []OpeningBatch `json:"recent"`
}

// OpeningBatch is one opening as the report lists it.
type OpeningBatch struct {
	NotBefore time.Time `json:"notBefore"`
	FirstSeen time.Time `json:"firstSeen"`
	Dates     []string  `json:"dates"`
	Movies    []string  `json:"movies"`
	Showtimes int       `json:"showtimes"`
	// LeadDays counts the days from the opening to the earliest listed date.
	LeadDays int `json:"leadDays"`
}

// Report groups the openings by theater and auditorium, those with the most
// openings first.
func (openings *ShowtimeOpenings) Report() OpeningReport {
	openings.mu.Lock()
	history := OpeningHistory{
		TrackingSince: openings.history.TrackingSince, SurveyTheaterIDs: slices.Clone(openings.history.SurveyTheaterIDs),
		Openings: slices.Clone(openings.history.Openings),
	}
	openings.mu.Unlock()
	slices.SortStableFunc(history.Openings, func(a, b Opening) int { return a.FirstSeen.Compare(b.FirstSeen) })
	report := OpeningReport{TrackingSince: history.TrackingSince, SurveyTheaterIDs: history.SurveyTheaterIDs, Theaters: []TheaterOpenings{}}
	if report.SurveyTheaterIDs == nil {
		report.SurveyTheaterIDs = []string{}
	}
	theaters := map[string]*TheaterOpenings{}
	auditoriums := map[string]*AuditoriumOpenings{}
	var theaterOrder []*TheaterOpenings
	auditoriumOrder := map[string][]*AuditoriumOpenings{}
	for _, opening := range history.Openings {
		theater := theaters[opening.TheaterID]
		if theater == nil {
			theater = &TheaterOpenings{TheaterID: opening.TheaterID}
			theaters[opening.TheaterID] = theater
			theaterOrder = append(theaterOrder, theater)
		}
		theater.TheaterName = cmp.Or(opening.TheaterName, theater.TheaterName)
		theater.OpeningCount++
		key := opening.TheaterID + "\x00" + opening.AuditoriumID
		auditorium := auditoriums[key]
		if auditorium == nil {
			auditorium = &AuditoriumOpenings{AuditoriumID: opening.AuditoriumID}
			auditoriums[key] = auditorium
			auditoriumOrder[opening.TheaterID] = append(auditoriumOrder[opening.TheaterID], auditorium)
		}
		auditorium.AuditoriumName = cmp.Or(opening.AuditoriumName, auditorium.AuditoriumName)
		auditorium.OpeningCount++
		opened := opening.openedAt().In(domain.KoreaLocation)
		auditorium.Hours[opened.Hour()]++
		auditorium.Weekdays[opened.Weekday()]++
		auditorium.Recent = append(auditorium.Recent, OpeningBatch{
			NotBefore: opening.NotBefore, FirstSeen: opening.FirstSeen, Dates: opening.Dates,
			Movies: append([]string{}, opening.Movies...), Showtimes: opening.Showtimes, LeadDays: leadDays(opened, opening.Dates[0]),
		})
	}
	for _, theater := range theaterOrder {
		for _, auditorium := range auditoriumOrder[theater.TheaterID] {
			slices.Reverse(auditorium.Recent)
			auditorium.Recent = auditorium.Recent[:min(len(auditorium.Recent), recentOpeningsShown)]
			theater.Auditoriums = append(theater.Auditoriums, *auditorium)
		}
		slices.SortStableFunc(theater.Auditoriums, func(a, b AuditoriumOpenings) int { return cmp.Compare(b.OpeningCount, a.OpeningCount) })
		report.Theaters = append(report.Theaters, *theater)
	}
	slices.SortStableFunc(report.Theaters, func(a, b TheaterOpenings) int { return cmp.Compare(b.OpeningCount, a.OpeningCount) })
	return report
}

// leadDays counts Korea calendar days from opened to date.
func leadDays(opened time.Time, date string) int {
	day, err := time.ParseInLocation(time.DateOnly, date, domain.KoreaLocation)
	if err != nil {
		return 0
	}
	local := opened.In(domain.KoreaLocation)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, domain.KoreaLocation)
	return int(day.Sub(start).Hours() / 24)
}
