package main

import (
	"context"
	"errors"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/cineko-org/client/internal/adapters/display"
	"github.com/cineko-org/client/internal/adapters/soxy"
	localstore "github.com/cineko-org/client/internal/adapters/storage/local"
	"github.com/cineko-org/client/internal/interfaces/localserver"
	"github.com/cineko-org/client/internal/logging"
)

var errServerStopped = errors.New("client runtime stopped itself")

// displayRestoreTimeout bounds one change of the display size.
const displayRestoreTimeout = 5 * time.Second

// runClientRuntime serves the UI over HTTP until the process is signalled or
// a supervised component fails.
func runClientRuntime(deps clientRuntime) error {
	config, err := localserver.ConfigFromEnvironment(os.LookupEnv)
	if err != nil {
		return err
	}
	if value, set := os.LookupEnv("CINEKO_BROWSER_VIEW_URL"); set && value != "" {
		logging.Warn(context.Background(), "CINEKO_BROWSER_VIEW_URL is no longer read",
			"event", "client.config.ignored", "variable", "CINEKO_BROWSER_VIEW_URL",
			"replacement", "CINEKO_VIRTUAL_DISPLAYS=on starts a display per person")
	}
	bookingEgress, err := soxy.NewBookingEgress(deps.browsers, filepath.Join(deps.dataDir, "scanner", "egress.json"), os.LookupEnv)
	if err != nil {
		return err
	}
	signalContext, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	ctx, cancel := context.WithCancelCause(signalContext)
	defer cancel(nil)
	quit := func() { cancel(errServerStopped) }

	// The policy goes in before startup opens the first booking browser, so
	// no session can leave through the factory's direct default.
	state, err := bookingEgress.Apply(ctx)
	if state == "" {
		return err
	}
	logBookingEgress(ctx, state, err)
	shared := deps.shared
	shared.config = config
	shared.changes = localserver.NewChanges()
	if config.BrowserView {
		shared.displays, err = display.New(display.Config{Geometry: config.ScreenSize, NoVNCDir: noVNCDirectory})
		if err != nil {
			return err
		}
		defer shared.displays.Close()
	}
	runtimes := newUserRuntimes(ctx, shared)
	defer runtimes.Close()
	go runtimes.forwardScheduleChanges(deps.scheduleChanged)
	handler, err := localserver.NewHandler(localserver.Options{
		Sessions: runtimes, Scanner: deps.scanner, Changes: shared.changes,
		AllowedHosts: config.AllowedHosts, BrowserView: config.BrowserView,
		DevUser: config.DevUser, Operators: config.Operators,
		ReservedUserIDs: []string{localstore.LegacyUserID},
		Info: func() localserver.Info {
			return localserver.Info{Version: clientVersion, BookingEgress: bookingEgress.State()}
		},
		ScannerSettingsSaved: func(requestContext context.Context) {
			state, err := bookingEgress.Apply(requestContext)
			logBookingEgress(requestContext, state, err)
		},
	})
	if err != nil {
		return err
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", config.Listen)
	if err != nil {
		return err
	}
	deps.scanner.startup(ctx, func(string, ...any) {}, quit)
	runtimes.startActive(ctx)
	go superviseEmbeddedProbe(ctx, deps.probe, func(error) {
		runtimes.recordForEveryone("probe.runtime_failed", "일정 스캐너가 중지되었습니다. 앱을 다시 시작하세요.")
		quit()
	})
	logging.Info(ctx, "Client server listening", "event", "client.server.listening",
		"address", listener.Addr().String(), "browser_view", config.BrowserView,
		"operators", len(config.Operators), "development_user", config.DevUser != "")
	err = localserver.Serve(ctx, listener, handler)
	if errors.Is(context.Cause(ctx), errServerStopped) {
		err = errors.Join(err, errServerStopped)
	}
	return err
}

// noVNCDirectory is where the image installs the noVNC page.
const noVNCDirectory = "/usr/share/novnc"

// restoreDisplaySize undoes the size the last viewer gave a person's
// display. The booking windows are 1440 wide, and a screen left at a phone's
// size would be narrower than the windows on it, which no real desktop is.
func restoreDisplaySize(ctx context.Context, displayName, size string) {
	if displayName == "" {
		return
	}
	restoreContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), displayRestoreTimeout)
	defer cancel()
	if err := localserver.SetDisplaySize(restoreContext, displayName, size); err != nil {
		logging.Warn(ctx, "Booking display kept the viewer's size", "event", "client.display.size_restored",
			"outcome", "failed", "size", size, "display", displayName, "error", err.Error())
		return
	}
	logging.Info(ctx, "Booking display size restored", "event", "client.display.size_restored",
		"outcome", "succeeded", "size", size, "display", displayName)
}

func logBookingEgress(ctx context.Context, state string, err error) {
	if err != nil {
		logging.Warn(ctx, "Booking egress needs attention", "event", "client.booking_egress.configured",
			"outcome", "degraded", "state", state, "error", err.Error())
		return
	}
	logging.Info(ctx, "Booking egress configured", "event", "client.booking_egress.configured",
		"outcome", "succeeded", "state", state)
}
