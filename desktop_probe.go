package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cineko-org/client/internal/adapters/history"
	"github.com/cineko-org/client/internal/application"
	"github.com/cineko-org/client/internal/interfaces/webui"
	"github.com/cineko-org/client/internal/logging"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"
	seatmappb "github.com/cineko-org/contracts/v3/gen/go/cineko/seatmap"
	"github.com/cineko-org/probe/v2/networkcapture"
	"github.com/cineko-org/probe/v2/probe"
)

const (
	localCatalogInterval = 6 * time.Hour
	// The schedule scan is the first to see an opening or a freed seat: one
	// request a date tells the free seats of all its showtimes. It is not to
	// be amplified further by the booking tabs, which have a loop of their own.
	localScheduleInterval = 15 * time.Second
	// scannerRefusedPause stops every scan after CGV refused or throttled the
	// scanner. It doubles up to scannerLongestPause while the refusals go on.
	scannerRefusedPause = 15 * time.Minute
	scannerLongestPause = time.Hour
	// surveyEvery is the number of cycles from one survey to the next.
	surveyEvery = 2
	// localScheduleRest separates a late cycle from the next one; it is
	// about the spacing between two requests inside a cycle.
	localScheduleRest = 2 * time.Second
	// The second late cycle in a row cannot be blamed on opening the page.
	lateScheduleCyclesBeforeWarning = 2
	localScannerRetry               = 30 * time.Second
	catalogRefreshMarker            = "catalog-refresh"
	// surveyDatesPerCycle bounds the dates of a surveyed theater read in one
	// cycle, beside its date list. A theater with 20 listed dates is read in
	// full every four visits.
	surveyDatesPerCycle = 5
	// surveyFreshness leaves out of the survey the dates a monitor read in
	// the last minute; the monitor keeps reading them.
	surveyFreshness = time.Minute
)

type localScannerStore interface {
	GetCatalog(context.Context) (*catalogpb.CatalogIndex, error)
	PutCatalogSnapshot(context.Context, *catalogpb.CatalogSnapshot) error
	PutScheduleCaptures(context.Context, *catalogpb.Theater, []*observationpb.Capture) error
	CachedPosterMovieIDs() []string
	// ListAllMonitors lists everyone's monitors: the scanner reads the
	// theaters any of them watches.
	ListAllMonitors(context.Context) ([]*clientpb.Resource, error)
	GetPreset(context.Context, string) (*clientpb.Resource, error)
	GetTheater(context.Context, string) (*catalogpb.Theater, error)
	GetAuditorium(context.Context, string) (*catalogpb.Auditorium, error)
	PutSeatMap(context.Context, *seatmappb.Snapshot) error
	SeatMapRequests() <-chan string
	ScheduleRequests() <-chan string
}

// embeddedProbe is an in-process anonymous scanner. It has no remote identity,
// registration, assignment polling, lease, or result transport.
type embeddedProbe struct {
	summary         *monitoringSummary
	scanner         *probe.LocalScanner
	store           localScannerStore
	scheduleChanged chan<- struct{}
	// lateScheduleCycles counts schedule cycles in a row that ran past the
	// interval. Only the scanner loop touches it.
	lateScheduleCycles int

	cancel  context.CancelFunc
	done    chan struct{}
	failure chan error

	activityMu         sync.Mutex
	scanStatus         string
	closing            bool
	scanCancel         context.CancelFunc
	shutdownOnce       sync.Once
	shutdownErr        error
	catalogRefreshPath string
	clock              func() time.Time
	monitorScanMu      sync.Mutex
	monitorScanCancel  context.CancelFunc
	// openings records when each showtime is first listed. Nil records nothing.
	openings *application.ShowtimeOpenings
	// seatHistory keeps every schedule read. Nil records nothing.
	seatHistory *history.Recorder
	// surveyTurn picks the surveyed theater of the next cycle that has one,
	// and scheduleCycles counts the cycles. Only the scanner loop touches them.
	surveyTurn     int
	scheduleCycles int
	// pausedUntil ends the pause after a refusal, and refusals counts those
	// since the last scan CGV answered. Only the scanner loop touches them.
	pausedUntil time.Time
	refusals    int
	// listedDates keeps the dates each schedule scan was offered last, to
	// read new ones first. Only the scanner loop touches it.
	listedDates map[string][]string
}

func startEmbeddedProbe(
	parent context.Context,
	store localScannerStore,
	dataDir string,
	scheduleChanged chan<- struct{},
	networkCapture *networkcapture.Store,
	summary *monitoringSummary,
	openings *application.ShowtimeOpenings,
	seatHistory *history.Recorder,
) (*embeddedProbe, error) {
	if parent == nil || store == nil {
		return nil, errors.New("embedded scanner dependencies are incomplete")
	}
	scanner, err := probe.NewLocalScanner(probe.LocalScannerConfig{
		EgressConfigPath: filepath.Join(dataDir, "scanner", "egress.json"),
		DataDir:          filepath.Join(dataDir, "scanner"),
		Logger:           logging.Logger(),
		NetworkCapture:   networkCapture,
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	scannerSettings, settingsErr := scanner.GetSoxySettings()
	embedded := &embeddedProbe{
		scanStatus: initialScannerStatus(scannerSettings, settingsErr),
		summary:    summary,
		scanner:    scanner, store: store, scheduleChanged: scheduleChanged, cancel: cancel,
		done: make(chan struct{}), failure: make(chan error, 1),
		catalogRefreshPath: filepath.Join(dataDir, "scanner", catalogRefreshMarker),
		clock:              time.Now,
		openings:           openings,
		seatHistory:        seatHistory,
	}
	go embedded.run(ctx)
	return embedded, nil
}

func initialScannerStatus(settings probe.ScannerSettings, err error) string {
	if err != nil {
		return "failed"
	}
	if settings.URL != "" && settings.HasToken {
		return "checking"
	}
	return "off"
}

func (embedded *embeddedProbe) run(ctx context.Context) {
	defer close(embedded.done)
	defer func() {
		if recovered := recover(); recovered != nil {
			err := fmt.Errorf("embedded scanner panic: %v", recovered)
			select {
			case embedded.failure <- err:
			default:
			}
		}
	}()
	catalogTimer := time.NewTimer(embedded.initialCatalogDelay(ctx))
	defer catalogTimer.Stop()
	scheduleTimer := time.NewTimer(localScheduleInterval)
	defer scheduleTimer.Stop()
	for {
		// Requests stay queued during a pause. The schedule timer ends it.
		scheduleRequests, seatMapRequests := embedded.store.ScheduleRequests(), embedded.store.SeatMapRequests()
		if embedded.pauseLeft() > 0 {
			scheduleRequests, seatMapRequests = nil, nil
		}
		select {
		case <-ctx.Done():
			return
		case <-catalogTimer.C:
			resetTimer(catalogTimer, embedded.refreshCatalog(ctx))
		case <-scheduleTimer.C:
			started := time.Now()
			if embedded.pauseLeft() == 0 {
				embedded.captureActiveSchedules(ctx)
			}
			resetTimer(scheduleTimer, max(nextScheduleCycleDelay(time.Since(started)), embedded.pauseLeft()))
		case theaterID := <-scheduleRequests:
			embedded.captureTheaterSchedules(ctx, theaterID)
		case auditoriumID := <-seatMapRequests:
			embedded.captureSeatMap(ctx, auditoriumID)
		}
	}
}

// refreshCatalog captures the catalog unless the scanner is paused, and
// returns when to come back.
func (embedded *embeddedProbe) refreshCatalog(ctx context.Context) time.Duration {
	if left := embedded.pauseLeft(); left > 0 {
		return left
	}
	bootstrapSchedule := embedded.needsYongsanScheduleBootstrap(ctx)
	if err := embedded.captureCatalog(ctx); err != nil {
		embedded.logFailure(ctx, "catalog", err)
		return max(localScannerRetry, embedded.pauseLeft())
	}
	if err := embedded.recordCatalogRefresh(); err != nil {
		logging.WarnUnexpected(ctx, "scanner.catalog.refresh_marker.failed", "catalog_collection", "record_catalog_refresh",
			"durable catalog refresh timestamp", "timestamp could not be written", "error", err.Error())
	}
	if bootstrapSchedule {
		embedded.bootstrapYongsan(ctx)
	}
	return localCatalogInterval
}

// pauseLeft returns how much of the pause after a refusal is left.
func (embedded *embeddedProbe) pauseLeft() time.Duration {
	return max(time.Until(embedded.pausedUntil), 0)
}

// noteRefusal stops the scanner once CGV refuses or throttles it, and forgets
// earlier refusals when a scan went through.
func (embedded *embeddedProbe) noteRefusal(ctx context.Context, err error) {
	if err == nil {
		embedded.refusals = 0
		return
	}
	if !errors.Is(err, probe.ErrProviderAccessBlocked) && !errors.Is(err, probe.ErrProviderThrottled) {
		return
	}
	pause := min(scannerRefusedPause<<min(embedded.refusals, 5), scannerLongestPause)
	embedded.refusals++
	embedded.pausedUntil = time.Now().Add(pause)
	logging.WarnUnexpected(ctx, "scanner.paused", "schedule_collection", "scan_provider",
		"CGV answers the scanner", "every scan stops for a while",
		"until", embedded.pausedUntil, "refusals", embedded.refusals, "error", err.Error())
}

// Keep the start-to-start target without replaying missed cycles after slow
// responses, catalog work, machine sleep, or a provider cooldown. A cycle
// that ran long is followed by one cycle after a short rest, not by a full
// interval, so running two seconds late does not leave the dates unchecked
// for a minute.
func nextScheduleCycleDelay(elapsed time.Duration) time.Duration {
	if elapsed < 0 {
		return localScheduleInterval
	}
	return max(localScheduleInterval-elapsed, localScheduleRest)
}

func (embedded *embeddedProbe) initialCatalogDelay(ctx context.Context) time.Duration {
	now := embedded.clock()
	catalog, err := embedded.store.GetCatalog(ctx)
	if err != nil || catalog.GetGeneration() == 0 || len(catalog.GetMovies()) == 0 || len(catalog.GetTheaters()) == 0 {
		return 0
	}
	contents, err := os.ReadFile(filepath.Clean(embedded.catalogRefreshPath)) // #nosec G304 -- application-owned scanner metadata path.
	if errors.Is(err, os.ErrNotExist) {
		if markerErr := embedded.recordCatalogRefresh(); markerErr != nil {
			logging.WarnUnexpected(ctx, "scanner.catalog.refresh_marker.bootstrap.failed", "catalog_collection", "bootstrap_catalog_refresh_marker",
				"durable catalog refresh timestamp", "timestamp could not be written", "error", markerErr.Error())
		}
		return localCatalogInterval
	}
	if err != nil {
		logging.WarnUnexpected(ctx, "scanner.catalog.refresh_marker.read.failed", "catalog_collection", "read_catalog_refresh_marker",
			"readable catalog refresh timestamp", "timestamp could not be read", "error", err.Error())
		return 0
	}
	lastRefresh, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(contents)))
	if err != nil {
		logging.WarnUnexpected(ctx, "scanner.catalog.refresh_marker.invalid", "catalog_collection", "parse_catalog_refresh_marker",
			"RFC3339 catalog refresh timestamp", "timestamp was invalid", "error", err.Error())
		return 0
	}
	remaining := lastRefresh.Add(localCatalogInterval).Sub(now)
	if remaining < 0 {
		return 0
	}
	return remaining
}

func (embedded *embeddedProbe) recordCatalogRefresh() error {
	if err := os.MkdirAll(filepath.Dir(embedded.catalogRefreshPath), 0o700); err != nil {
		return fmt.Errorf("create catalog refresh directory: %w", err)
	}
	if err := os.WriteFile(filepath.Clean(embedded.catalogRefreshPath), []byte(embedded.clock().Format(time.RFC3339Nano)+"\n"), 0o600); err != nil {
		return fmt.Errorf("write catalog refresh marker: %w", err)
	}
	return nil
}

func (embedded *embeddedProbe) needsYongsanScheduleBootstrap(ctx context.Context) bool {
	catalog, err := embedded.store.GetCatalog(ctx)
	if err != nil {
		return true
	}
	yongsanID := ""
	for _, theater := range catalog.GetTheaters() {
		if theater.GetRegion() == "서울" && theater.GetName() == "용산아이파크몰" {
			yongsanID = theater.GetId()
			break
		}
	}
	if yongsanID == "" {
		return true
	}
	for _, showtime := range catalog.GetShowtimes() {
		if showtime.GetTheaterId() == yongsanID {
			return false
		}
	}
	return true
}

func (embedded *embeddedProbe) captureCatalog(ctx context.Context) error {
	return embedded.withScan(ctx, func(scanContext context.Context) error {
		cachedPosterMovieIDs := embedded.store.CachedPosterMovieIDs()
		snapshot, err := embedded.scanner.CaptureCatalog(scanContext, cachedPosterMovieIDs)
		if err != nil {
			return err
		}
		if snapshot == nil || len(snapshot.GetMovies()) == 0 || len(snapshot.GetTheaters()) == 0 {
			return errors.New("catalog capture did not contain movies and theaters")
		}
		expectedPosters, observedPosters := catalogPosterCoverage(snapshot, cachedPosterMovieIDs)
		if observedPosters < expectedPosters {
			logging.WarnUnexpected(scanContext, "scanner.catalog.poster_coverage.unexpected", "poster_collection", "capture_catalog",
				fmt.Sprintf("%d current movies cached or captured", expectedPosters),
				fmt.Sprintf("%d current movie posters available", observedPosters),
				"movie_count", len(snapshot.GetMovies()),
				"captured_poster_count", len(snapshot.GetPosters()),
				"missing_poster_count", expectedPosters-observedPosters,
			)
		}
		if err := embedded.store.PutCatalogSnapshot(scanContext, snapshot); err != nil {
			return err
		}
		logging.Info(scanContext, "scanner.catalog.capture.completed",
			"event", "scanner.catalog.capture.completed",
			"scenario", "catalog_collection",
			"operation", "capture_catalog",
			"outcome", "succeeded",
			"movie_count", len(snapshot.GetMovies()),
			"theater_count", len(snapshot.GetTheaters()),
			"captured_poster_count", len(snapshot.GetPosters()),
		)
		return nil
	})
}

func catalogPosterCoverage(snapshot *catalogpb.CatalogSnapshot, cachedPosterMovieIDs []string) (int, int) {
	if snapshot == nil {
		return 0, 0
	}
	current := make(map[string]struct{}, len(snapshot.GetMovies()))
	for _, movie := range snapshot.GetMovies() {
		if movie != nil && strings.TrimSpace(movie.GetId()) != "" {
			current[movie.GetId()] = struct{}{}
		}
	}
	covered := make(map[string]struct{}, len(current))
	for _, movieID := range cachedPosterMovieIDs {
		if _, exists := current[movieID]; exists {
			covered[movieID] = struct{}{}
		}
	}
	for _, poster := range snapshot.GetPosters() {
		if poster != nil {
			if _, exists := current[poster.GetMovieId()]; exists {
				covered[poster.GetMovieId()] = struct{}{}
			}
		}
	}
	return len(current), len(covered)
}

func (embedded *embeddedProbe) bootstrapYongsan(ctx context.Context) {
	catalog, err := embedded.store.GetCatalog(ctx)
	if err != nil {
		embedded.logFailure(ctx, "bootstrap-yongsan-catalog", err)
		return
	}
	for _, theater := range catalog.GetTheaters() {
		if theater.GetRegion() == "서울" && theater.GetName() == "용산아이파크몰" {
			embedded.captureTheaterSchedules(ctx, theater.GetId())
			return
		}
	}
	logging.WarnUnexpected(ctx, "scanner.bootstrap.yongsan_missing", "catalog_collection", "bootstrap_yongsan_schedule",
		"서울 용산아이파크몰 theater in catalog", "theater not found")
}

type scheduleScanTarget struct {
	weekdays map[int32]struct{}
	movies   map[string]struct{}
}

func (embedded *embeddedProbe) captureActiveSchedules(ctx context.Context) {
	ctx, finish := embedded.beginMonitorScan(ctx)
	defer finish()
	monitors, err := embedded.store.ListAllMonitors(ctx)
	if err != nil {
		embedded.logFailure(ctx, "list-monitors", err)
		return
	}
	targets := make(map[string]*scheduleScanTarget)
	// Resolve provider movie identities once. Unknown identities retain the
	// broader theater scan; they must never silently exclude an active monitor.
	catalog, err := embedded.store.GetCatalog(ctx)
	if err != nil {
		embedded.logFailure(ctx, "schedule-movie-catalog", err)
		return
	}
	movieNumbers := make(map[string]string)
	for _, movie := range catalog.GetMovies() {
		movieNumbers[movie.GetId()] = movie.GetIdentity().GetCgv().GetMovieNo()
	}
	for _, resource := range monitors {
		monitor := resource.GetMonitor()
		if monitor == nil || monitor.GetState() == nil ||
			(monitor.GetState().GetPending() == nil && monitor.GetState().GetRunning() == nil) {
			continue
		}
		preset, err := embedded.store.GetPreset(ctx, monitor.GetPresetId())
		if err != nil || preset.GetPreset() == nil {
			if err == nil {
				err = errors.New("monitor preset resource is empty")
			}
			logging.ErrorUnexpected(ctx, "scanner.monitor.preset.failed", "booking_monitoring", "resolve_monitor_preset",
				"active monitor references an existing preset", "preset unavailable", err,
				"monitor_id", monitor.GetId(), "preset_id", monitor.GetPresetId())
			continue
		}
		theaterID := preset.GetPreset().GetTheaterId()
		target := targets[theaterID]
		if target == nil {
			target = &scheduleScanTarget{weekdays: make(map[int32]struct{}, 7), movies: make(map[string]struct{})}
			targets[theaterID] = target
		}
		addMonitorProviderWeekdays(target.weekdays, monitor.GetTargetWeekdays())
		target.movies[movieNumbers[monitor.GetMovieId()]] = struct{}{}
	}
	embedded.captureScheduleTargets(ctx, targets, embedded.nextSurveyTheater())
}

// nextSurveyTheater takes the surveyed theaters in turn, one every surveyEvery
// cycles, and returns "" for the cycles between and when none is chosen.
func (embedded *embeddedProbe) nextSurveyTheater() string {
	turn := embedded.scheduleCycles%surveyEvery == 0
	embedded.scheduleCycles++
	if embedded.openings == nil || !turn {
		return ""
	}
	theaters := embedded.openings.SurveyTheaters()
	if len(theaters) == 0 {
		return ""
	}
	embedded.surveyTurn %= len(theaters)
	theaterID := theaters[embedded.surveyTurn]
	embedded.surveyTurn++
	return theaterID
}

// captureScheduleTargets reads the monitored dates of every target theater
// and then, when survey is set, a few of that theater's dates for the
// opening statistics. The survey shares the cycle window but not the
// target of the monitored dates.
func (embedded *embeddedProbe) captureScheduleTargets(ctx context.Context, targets map[string]*scheduleScanTarget, survey string) {
	started := time.Now()
	theaterIDs := make([]string, 0, len(targets))
	for theaterID := range targets {
		theaterIDs = append(theaterIDs, theaterID)
	}
	sort.Strings(theaterIDs)
	jobs := len(targets)
	if survey != "" {
		jobs++
	}
	for _, theaterID := range theaterIDs {
		if ctx.Err() != nil || embedded.pauseLeft() > 0 {
			return
		}
		target := targets[theaterID]
		weekdays := make([]int32, 0, len(target.weekdays))
		for weekday := range target.weekdays {
			weekdays = append(weekdays, weekday)
		}
		sort.Slice(weekdays, func(i, j int) bool { return weekdays[i] < weekdays[j] })
		cycle := &probe.ScheduleCycle{Window: localScheduleInterval / time.Duration(jobs), MovieNo: singleScheduleMovie(target.movies)}
		embedded.captureTheaterSchedulesFor(ctx, theaterID, weekdays, cycle)
	}
	if ctx.Err() != nil || embedded.pauseLeft() > 0 {
		return
	}
	embedded.noteScheduleCycle(ctx, time.Since(started), len(targets))
	if survey == "" {
		return
	}
	embedded.captureTheaterSchedulesFor(ctx, survey, nil, &probe.ScheduleCycle{
		Window: localScheduleInterval / time.Duration(jobs),
		SelectDates: func(listed []string) []string {
			return embedded.openings.StalestDates(survey, listed, surveyDatesPerCycle, time.Now().Add(-surveyFreshness))
		},
	})
}

// newDatesFirst moves the dates that the previous scan was not offered to the
// front. A cycle reads one date a second, so CGV's newest date, the last of the
// list, would otherwise be read some 14 seconds after it was seen.
func newDatesFirst(listed, previous []string) []string {
	if len(previous) == 0 {
		return listed
	}
	fresh, known := make([]string, 0, len(listed)), make([]string, 0, len(listed))
	for _, date := range listed {
		if slices.Contains(previous, date) {
			known = append(known, date)
		} else {
			fresh = append(fresh, date)
		}
	}
	return append(fresh, known...)
}

func (embedded *embeddedProbe) rememberListedDates(listing string, dates []string) {
	if embedded.listedDates == nil {
		embedded.listedDates = make(map[string][]string)
	}
	embedded.listedDates[listing] = dates
}

// noteScheduleCycle reports cycles that take longer than the interval. A cycle
// that has to open the theater page first, as the one after a start does,
// runs a little long and the next one follows without a lost interval, so a
// single late cycle is only recorded. Late cycles in a row mean the target is
// not being met and are reported once until a cycle is on time again.
func (embedded *embeddedProbe) noteScheduleCycle(ctx context.Context, elapsed time.Duration, theaterCount int) {
	if elapsed <= localScheduleInterval {
		if embedded.lateScheduleCycles >= lateScheduleCyclesBeforeWarning {
			logging.Info(ctx, "scanner.schedule.cycle.recovered", "event", "scanner.schedule.cycle.recovered",
				"scenario", "schedule_collection", "operation", "capture_schedule_cycle", "outcome", "on_time",
				"duration_ms", elapsed.Milliseconds(), "late_cycles", embedded.lateScheduleCycles)
		}
		embedded.lateScheduleCycles = 0
		return
	}
	embedded.lateScheduleCycles++
	if embedded.lateScheduleCycles == lateScheduleCyclesBeforeWarning {
		logging.WarnUnexpected(ctx, "scanner.schedule.cycle.overdue", "schedule_collection", "capture_schedule_cycle",
			fmt.Sprintf("all target dates checked within %s", localScheduleInterval), "consecutive cycles exceeded the target duration",
			"duration_ms", elapsed.Milliseconds(), "theater_count", theaterCount, "late_cycles", embedded.lateScheduleCycles)
		return
	}
	logging.Info(ctx, "scanner.schedule.cycle.late", "event", "scanner.schedule.cycle.late",
		"scenario", "schedule_collection", "operation", "capture_schedule_cycle", "outcome", "late",
		"duration_ms", elapsed.Milliseconds(), "theater_count", theaterCount, "late_cycles", embedded.lateScheduleCycles)
}

// One movie calendar replaces (not supplements) the theater calendar. Multiple
// movies share the broad calendar instead of creating per-monitor request fans.
func singleScheduleMovie(movies map[string]struct{}) string {
	if len(movies) == 1 {
		for movie := range movies {
			for _, digit := range movie {
				if digit < '0' || digit > '9' {
					return ""
				}
			}
			return movie
		}
	}
	return ""
}

func addMonitorProviderWeekdays(result map[int32]struct{}, targetWeekdays []int32) {
	if len(targetWeekdays) == 0 {
		for weekday := int32(time.Sunday); weekday <= int32(time.Saturday); weekday++ {
			result[weekday] = struct{}{}
		}
		return
	}
	for _, weekday := range targetWeekdays {
		result[weekday] = struct{}{}
		// CGV represents after-midnight screenings as 24:xx or later on
		// the preceding provider date, so scan both possible source days.
		result[(weekday+6)%7] = struct{}{}
	}
}

// Cancel only monitor-driven schedule work, not the independent six-hour
// catalog refresh or a user-requested seat-map collection.
func (embedded *embeddedProbe) CancelMonitorScan() {
	embedded.monitorScanMu.Lock()
	defer embedded.monitorScanMu.Unlock()
	if embedded.monitorScanCancel != nil {
		embedded.monitorScanCancel()
	}
}

func (embedded *embeddedProbe) beginMonitorScan(parent context.Context) (context.Context, func()) {
	embedded.monitorScanMu.Lock()
	ctx, cancel := context.WithCancel(parent)
	embedded.monitorScanCancel = cancel
	embedded.monitorScanMu.Unlock()
	return ctx, func() {
		cancel()
		embedded.monitorScanMu.Lock()
		embedded.monitorScanCancel = nil
		embedded.monitorScanMu.Unlock()
	}
}

func (embedded *embeddedProbe) captureTheaterSchedules(ctx context.Context, theaterID string) {
	embedded.captureTheaterSchedulesFor(ctx, theaterID, nil, nil)
}

func (embedded *embeddedProbe) captureTheaterSchedulesFor(ctx context.Context, theaterID string, weekdays []int32, cycle *probe.ScheduleCycle) {
	startedAt := time.Now()
	embedded.summary.scanStarted(theaterID, startedAt)
	var captures []*observationpb.Capture
	theater, err := embedded.store.GetTheater(ctx, theaterID)
	defer func() { embedded.summary.scanFinished(theaterID, startedAt, time.Now(), captures, err, cycle != nil) }()
	if err != nil {
		embedded.logFailure(ctx, "schedule-theater", err)
		return
	}
	scan := application.ScheduleScan{TheaterID: theaterID, TheaterName: theater.GetName(), StartedAt: startedAt, Weekdays: weekdays}
	var (
		listing string
		choose  func([]string) []string
	)
	if cycle != nil {
		scan.MovieNo, choose = cycle.MovieNo, cycle.SelectDates
		listing = fmt.Sprintf("%s %v %s", theaterID, weekdays, cycle.MovieNo)
		cycle.SelectDates = func(listed []string) []string {
			scan.Listed = slices.Clone(listed)
			if choose == nil {
				return newDatesFirst(listed, embedded.listedDates[listing])
			}
			return choose(listed)
		}
	}
	err = embedded.withScan(ctx, func(scanContext context.Context) error {
		if cycle != nil {
			cycle.Publish = func(capture *observationpb.Capture) error {
				return embedded.publishScheduleCaptures(scanContext, theater, scan, []*observationpb.Capture{capture})
			}
			var captureErr error
			captures, captureErr = embedded.scanner.CaptureScheduleWeekdayCycle(scanContext, theater, weekdays, *cycle)
			if captureErr == nil && choose == nil {
				embedded.rememberListedDates(listing, scan.Listed)
			}
			if captureErr == nil && embedded.openings != nil {
				// Only a scan that listed its dates in full tells a later
				// scan which dates are new.
				embedded.openings.FinishScan(scan)
			}
			return captureErr
		}
		var captureErr error
		switch {
		case len(weekdays) > 0:
			captures, captureErr = embedded.scanner.CaptureScheduleWeekdays(scanContext, theater, weekdays)
		default:
			captures, captureErr = embedded.scanner.CaptureSchedules(scanContext, theater)
		}
		if captureErr != nil {
			return captureErr
		}
		return embedded.publishScheduleCaptures(scanContext, theater, scan, captures)
	})
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, probe.ErrProviderThrottled) {
		embedded.logFailure(ctx, "schedule", err)
	}
}

func (embedded *embeddedProbe) publishScheduleCaptures(scanContext context.Context, theater *catalogpb.Theater, scan application.ScheduleScan, captures []*observationpb.Capture) error {
	weekdays, startedAt := scan.Weekdays, scan.StartedAt
	if len(captures) == 0 {
		// Inventory-only rounds are not changed schedule observations.
		return nil
	}
	complete, showtimes, auditoriums := scheduleCaptureCounts(captures)
	dates := make([]string, 0, len(captures))
	for _, capture := range captures {
		if date := capture.GetTargetDate(); date != nil {
			dates = append(dates, fmt.Sprintf("%04d-%02d-%02d", date.GetYear(), date.GetMonth(), date.GetDay()))
		}
	}
	logScheduleCaptureHealth(scanContext, theater.GetId(), len(captures), complete, showtimes, auditoriums, weekdays, dates...)
	if err := embedded.store.PutScheduleCaptures(scanContext, theater, captures); err != nil {
		return err
	}
	embedded.notifyScheduleChanged()
	recordSchedule(embedded.seatHistory, theater, captures)
	embedded.recordOpenings(scanContext, scan, captures)
	logging.Debug(scanContext, "scanner.schedule.capture.completed",
		"event", "scanner.schedule.capture.completed", "scenario", "schedule_collection",
		"operation", "capture_theater_schedule", "outcome", "succeeded",
		"theater_id", theater.GetId(), "capture_count", len(captures),
		"complete_count", complete, "showtime_count", showtimes, "auditorium_count", auditoriums,
		"target_weekdays", weekdays, "target_dates", dates, "duration_ms", time.Since(startedAt).Milliseconds())
	return nil
}

// recordOpenings notes showtimes listed for the first time. A journal that
// cannot be written loses the statistics, not the scan.
func (embedded *embeddedProbe) recordOpenings(ctx context.Context, scan application.ScheduleScan, captures []*observationpb.Capture) {
	if embedded.openings == nil {
		return
	}
	for _, capture := range captures {
		if err := embedded.openings.Observe(ctx, scan, capture); err != nil {
			logging.ErrorUnexpected(ctx, "scanner.openings.record.failed", "schedule_collection", "record_showtime_openings",
				"opening journal written", "journal write failed", err, "theater_id", scan.TheaterID)
			return
		}
	}
}

func logScheduleCaptureHealth(ctx context.Context, theaterID string, count, complete, showtimes, auditoriums int, weekdays []int32, dates ...string) {
	fields := []any{"theater_id", theaterID, "target_weekdays", weekdays,
		"capture_count", count, "complete_count", complete, "target_dates", dates}
	if complete != count {
		logging.WarnUnexpected(ctx, "scanner.schedule.partial", "schedule_collection", "capture_theater_schedule",
			fmt.Sprintf("%d complete dates", count), fmt.Sprintf("%d complete dates", complete), fields...)
	}
	if showtimes > 0 && auditoriums == 0 {
		logging.WarnUnexpected(ctx, "scanner.schedule.auditoriums.missing", "schedule_collection", "capture_theater_schedule",
			"auditoriums for captured showtimes", fmt.Sprintf("%d showtimes without auditoriums", showtimes), fields...)
	}
}

func (embedded *embeddedProbe) notifyScheduleChanged() {
	if embedded == nil {
		return
	}
	select {
	case embedded.scheduleChanged <- struct{}{}:
	default:
	}
}

func scheduleCaptureCounts(captures []*observationpb.Capture) (int, int, int) {
	complete, showtimes := 0, 0
	auditoriums := make(map[string]struct{})
	for _, capture := range captures {
		if capture == nil {
			continue
		}
		if capture.GetComplete() {
			complete++
		}
		for _, showtime := range capture.GetShowtimes() {
			if showtime == nil {
				continue
			}
			showtimes++
			if auditorium := showtime.GetAuditorium(); auditorium != nil && strings.TrimSpace(auditorium.GetId()) != "" {
				auditoriums[auditorium.GetId()] = struct{}{}
			}
		}
	}
	return complete, showtimes, len(auditoriums)
}

func (embedded *embeddedProbe) captureSeatMap(ctx context.Context, auditoriumID string) {
	auditorium, err := embedded.store.GetAuditorium(ctx, auditoriumID)
	if err != nil {
		embedded.logFailure(ctx, "seat-map-auditorium", err)
		return
	}
	theater, err := embedded.store.GetTheater(ctx, auditorium.GetTheaterId())
	if err != nil {
		embedded.logFailure(ctx, "seat-map-theater", err)
		return
	}
	err = embedded.withScan(ctx, func(scanContext context.Context) error {
		snapshot, captureErr := embedded.scanner.CaptureSeatMap(scanContext, theater, auditorium)
		if captureErr != nil {
			return captureErr
		}
		if snapshot == nil || snapshot.GetLayout() == nil || len(snapshot.GetLayout().GetSeats()) == 0 {
			return errors.New("seat-map capture contained no seats")
		}
		if err := embedded.store.PutSeatMap(scanContext, snapshot); err != nil {
			return err
		}
		logging.Info(scanContext, "scanner.seat_map.capture.completed",
			"event", "scanner.seat_map.capture.completed", "scenario", "seat_map_collection",
			"operation", "capture_seat_map", "outcome", "succeeded",
			"auditorium_id", auditorium.GetId(), "seat_count", len(snapshot.GetLayout().GetSeats()))
		return nil
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		embedded.logFailure(ctx, "seat-map", err)
	}
}

func (embedded *embeddedProbe) ScanStatus() string {
	embedded.activityMu.Lock()
	defer embedded.activityMu.Unlock()
	if embedded.closing || embedded.scanStatus == "" {
		return "off"
	}
	return embedded.scanStatus
}

func (embedded *embeddedProbe) withScan(ctx context.Context, scan func(context.Context) error) (err error) {
	embedded.activityMu.Lock()
	if embedded.closing {
		embedded.activityMu.Unlock()
		return context.Canceled
	}
	scanContext, cancel := context.WithCancel(ctx)
	embedded.scanCancel = cancel
	previousStatus := embedded.scanStatus
	if previousStatus != "ready" && previousStatus != "failed" {
		// Scans run nearly all the time, so once one has finished the
		// status shows its outcome instead of the scan in progress.
		embedded.scanStatus = "checking"
	}
	embedded.activityMu.Unlock()
	defer func() {
		cancel()
		embedded.activityMu.Lock()
		embedded.scanCancel = nil
		switch {
		case errors.Is(err, context.Canceled):
			embedded.scanStatus = previousStatus
		case err != nil:
			embedded.scanStatus = "failed"
		default:
			embedded.scanStatus = "ready"
		}
		embedded.activityMu.Unlock()
	}()
	err = scan(scanContext)
	embedded.noteRefusal(ctx, err)
	return err
}

func resetTimer(timer *time.Timer, delay time.Duration) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(delay)
}

func (embedded *embeddedProbe) logFailure(ctx context.Context, operation string, err error) {
	scenario := "catalog_collection"
	switch {
	case strings.Contains(operation, "seat-map"):
		scenario = "seat_map_collection"
	case strings.Contains(operation, "schedule"):
		scenario = "schedule_collection"
	case strings.Contains(operation, "monitor"):
		scenario = "booking_monitoring"
	}
	logging.ErrorUnexpected(ctx, "scanner.operation.failed", scenario, operation,
		"scanner operation completes", "scanner operation failed", err)
}

func (embedded *embeddedProbe) OpenBooking(
	open func() (webui.Automation, error),
) (webui.Automation, error) {
	if open == nil {
		return nil, errors.New("booking browser opener is required")
	}
	embedded.activityMu.Lock()
	closing := embedded.closing
	embedded.activityMu.Unlock()
	if closing {
		return nil, errors.New("embedded scanner is shutting down")
	}
	return open()
}

func (embedded *embeddedProbe) Failure() <-chan error { return embedded.failure }

func (embedded *embeddedProbe) Close() error {
	embedded.shutdownOnce.Do(func() {
		embedded.activityMu.Lock()
		embedded.closing = true
		if embedded.scanCancel != nil {
			embedded.scanCancel()
		}
		embedded.activityMu.Unlock()
		embedded.cancel()
		select {
		case <-embedded.done:
		case <-time.After(10 * time.Second):
			embedded.shutdownErr = errors.New("embedded scanner shutdown timed out")
		}
		embedded.shutdownErr = errors.Join(embedded.shutdownErr, embedded.scanner.Close())
	})
	return embedded.shutdownErr
}

func superviseEmbeddedProbe(ctx context.Context, embedded *embeddedProbe, onFailure func(error)) {
	select {
	case err := <-embedded.Failure():
		if err != nil {
			onFailure(err)
		}
	case <-ctx.Done():
	}
}
