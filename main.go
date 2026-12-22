package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/cineko-org/client/internal/adapters/browserfactory"
	"github.com/cineko-org/client/internal/adapters/cgv"
	"github.com/cineko-org/client/internal/adapters/egress"
	localstore "github.com/cineko-org/client/internal/adapters/storage/local"
	"github.com/cineko-org/client/internal/booking"
	"github.com/cineko-org/client/internal/interfaces/webui"
	"github.com/cineko-org/client/internal/logging"
	"github.com/cineko-org/probe/v2/networkcapture"
)

// clientVersion is set at build time with -ldflags "-X main.clientVersion=...".
var clientVersion = "dev"

// clientRuntime carries the wired dependencies into the HTTP server runtime.
type clientRuntime struct {
	shared   sharedRuntime
	scanner  *DesktopApp
	store    *localstore.Store
	probe    *embeddedProbe
	browsers *browserfactory.Factory
	dataDir  string
	// scheduleChanged carries the scanner's news to the monitor workers.
	scheduleChanged <-chan struct{}
}

func main() {
	if err := runClient(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "cineko: %v\n", err)
		os.Exit(1)
	}
}

func runClient() (runErr error) {
	dataDir, err := desktopDataDir()
	if err != nil {
		return err
	}
	if err := configureDesktopRuntimePaths(dataDir); err != nil {
		return err
	}
	debugMode := desktopDebugMode()
	restoreDebug := logging.SetDebug(debugMode)
	defer restoreDebug()
	logJournal, closeLog, err := logging.OpenPersistentJournal(dataDir)
	if err != nil {
		return err
	}
	defer finishDesktopRun(&runErr, closeLog)
	logging.Info(context.Background(), "Client startup", "event", "client.startup", "data_dir", dataDir, "version", clientVersion, "debug", debugMode)
	networkCapture, err := networkcapture.NewStore(filepath.Join(dataDir, "artifacts", "network"), logging.Logger(), networkcapture.WithDebug(debugMode))
	if err != nil {
		return err
	}
	stopNetworkSummary := logging.StartNetworkSummary(networkCapture, 5*time.Minute)
	defer stopNetworkSummary()
	restoreNetworkCapture := logging.SetNetworkCapture(networkCapture)
	defer restoreNetworkCapture()
	store, err := localstore.Open(dataDir)
	if err != nil {
		return err
	}
	defer func() { runErr = errors.Join(runErr, store.Close()) }()
	browsers, err := browserfactory.NewFromEnvironment(dataDir, networkCapture)
	if err != nil {
		return err
	}
	defer browsers.Close()
	seatHistory := openSeatHistory(context.Background())
	// Deferred before the probe closes, so it runs after the last read.
	defer seatHistory.Close()
	browsers.ObserveSeats(seatRecorder(seatHistory))
	scheduleChanged := make(chan struct{}, 1)
	monitoringSummary := newMonitoringSummary(time.Now())
	stopMonitoringSummary := monitoringSummary.start(5 * time.Minute)
	defer stopMonitoringSummary()
	openings := loadShowtimeOpenings(context.Background(), store)
	// Deferred before the probe closes, so it runs after the last read.
	defer saveOpeningBaseline(context.Background(), openings)
	embeddedProbe, err := startEmbeddedProbe(context.Background(), store, dataDir, scheduleChanged, networkCapture, monitoringSummary, openings, seatHistory)
	if err != nil {
		return err
	}
	defer func() { runErr = errors.Join(runErr, embeddedProbe.Close()) }()
	scannerApp := newDesktopApp(nil, nil)
	scannerApp.scanner = embeddedProbe.scanner
	return runClientRuntime(clientRuntime{
		shared: sharedRuntime{
			store: store, browsers: browsers, probe: embeddedProbe, summary: monitoringSummary,
			tabs: newBookingTabBudget(bookingTabLimit()), tabsPerUser: bookingTabsPerUser(), loads: &siteLoadBudget{},
			dataDir: dataDir, networkCapture: networkCapture, logJournal: logJournal, openings: openings,
		},
		scanner: scannerApp, store: store, probe: embeddedProbe, browsers: browsers, dataDir: dataDir,
		scheduleChanged: scheduleChanged,
	})
}

func providerMonitoringBlockReason(capture *networkcapture.Store) string {
	if blocked, decision := capture.RateLimit().Blocked("cgv.co.kr"); blocked {
		if time.Until(decision.BlockedUntil) > 0 {
			return fmt.Sprintf("CGV 요청 제한(429)으로 조회를 쉬고 있습니다. 재시도 가능 시각: %s", decision.BlockedUntil.Local().Format("01/02 15:04:05"))
		}
		return "CGV 요청 제한(429) 복구를 확인하고 있습니다. 추가 조회는 대기합니다."
	}
	return ""
}

func finishDesktopRun(runErr *error, closeLog func() error) {
	panicked := recover()
	if panicked != nil {
		*runErr = errors.Join(*runErr, fmt.Errorf("client panic: %v\n%s", panicked, debug.Stack()))
	}
	*runErr = logging.FinishPersistentRun(context.Background(), *runErr, closeLog)
	if panicked != nil {
		panic(panicked)
	}
}

func desktopDebugMode() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CINEKO_DEBUG"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func browserTaskForUser(userID string, background bool, purpose webui.AutomationPurpose, screen browserfactory.Display) browserfactory.Task {
	task := browserfactory.Task{Purpose: egress.PurposeSession, SessionKey: userID, Headless: background, Display: screen}
	if purpose == webui.AutomationScan {
		task.Purpose = egress.PurposeScan
		task.SessionKey = ""
		task.Display = nil
	}
	return task
}

func newWarmBookingPool(
	ctx context.Context,
	factory *browserfactory.Factory,
	userID string,
	screen browserfactory.Display,
) (*booking.Pool, error) {
	if factory == nil || userID == "" {
		return nil, errors.New("warm booking pool dependencies are incomplete")
	}
	return factory.NewWarmBookingPool(
		ctx,
		browserfactory.Task{Purpose: egress.PurposeSession, SessionKey: userID, Display: screen},
		func(ctx context.Context, adapter *cgv.Adapter) error {
			return verifyBookingLogin(ctx, adapter.IsAuthenticated, loginRecheckDelay)
		},
	)
}

// loginRecheckDelay is the pause before a login check that got no answer is
// repeated.
const loginRecheckDelay = 30 * time.Second

// verifyBookingLogin accepts a booking browser whose CGV login is confirmed.
// A check without an answer is often one slow page, so it is repeated once
// before the pool stops until the login or the demand changes.
func verifyBookingLogin(ctx context.Context, check func(context.Context) (bool, error), recheckDelay time.Duration) error {
	authenticated, err := check(ctx)
	if errors.Is(err, cgv.ErrAuthenticationUnverified) {
		timer := time.NewTimer(recheckDelay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
		authenticated, err = check(ctx)
	}
	switch {
	case errors.Is(err, cgv.ErrAuthenticationUnverified):
		return errors.Join(booking.ErrPermanent, err)
	case err != nil:
		return err
	case !authenticated:
		return errors.Join(booking.ErrPermanent, cgv.ErrAuthenticationRequired)
	}
	return nil
}

func newAutomationFactory(
	factory *browserfactory.Factory,
	bookingHost *bookingAutomationHost,
	probe *embeddedProbe,
	userID string,
	screen browserfactory.Display,
) webui.AutomationFactory {
	return func(ctx context.Context, background bool, purpose webui.AutomationPurpose, sessionKey string) (webui.Automation, error) {
		open := func() (webui.Automation, error) {
			return factory.Open(ctx, browserTaskForUser(userID, background, purpose, screen))
		}
		if purpose == webui.AutomationCancellation {
			return probe.OpenBooking(open)
		}
		if purpose != webui.AutomationSession || sessionKey == "account" {
			return open()
		}
		return bookingHost.Open(ctx)
	}
}

func desktopDataDir() (string, error) {
	return resolveDesktopDataDir(os.Getenv("CINEKO_DATA_DIR"), os.UserHomeDir)
}

func resolveDesktopDataDir(configured string, homeDir func() (string, error)) (string, error) {
	if value := strings.TrimSpace(configured); value != "" {
		if !filepath.IsAbs(value) {
			return "", errors.New("CINEKO_DATA_DIR must be an absolute path")
		}
		return filepath.Clean(value), nil
	}
	root, err := homeDir()
	if err != nil {
		return "", fmt.Errorf("find Cineko home directory: %w", err)
	}
	return filepath.Join(root, "cineko"), nil
}

func configureDesktopRuntimePaths(dataDir string) error {
	paths := []string{
		filepath.Join(dataDir, "runtime", "playwright", "driver"),
		filepath.Join(dataDir, "runtime", "playwright", "browsers"),
		filepath.Join(dataDir, "tmp"),
	}
	for _, path := range paths {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return fmt.Errorf("create Cineko runtime directory %s: %w", path, err)
		}
	}
	if strings.TrimSpace(os.Getenv("CINEKO_PLAYWRIGHT_DRIVER_PATH")) == "" &&
		strings.TrimSpace(os.Getenv("PLAYWRIGHT_DRIVER_PATH")) == "" {
		if err := os.Setenv("PLAYWRIGHT_DRIVER_PATH", paths[0]); err != nil {
			return fmt.Errorf("configure Playwright driver directory: %w", err)
		}
	}
	if strings.TrimSpace(os.Getenv("PLAYWRIGHT_BROWSERS_PATH")) == "" {
		if err := os.Setenv("PLAYWRIGHT_BROWSERS_PATH", paths[1]); err != nil {
			return fmt.Errorf("configure Playwright browser directory: %w", err)
		}
	}
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		if err := os.Setenv(name, paths[2]); err != nil {
			return fmt.Errorf("configure Cineko temporary directory: %w", err)
		}
	}
	return nil
}
