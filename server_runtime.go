//go:build server

package main

import (
	"context"
	"errors"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/cineko-org/client/internal/adapters/soxy"
	"github.com/cineko-org/client/internal/interfaces/localserver"
	"github.com/cineko-org/client/internal/logging"
)

var errServerStopped = errors.New("client runtime stopped itself")

func runBindingGeneration() error {
	return errors.New("the server build has no Wails bindings to generate")
}

// runClientRuntime serves the UI over HTTP until the process is signalled or
// a supervised component fails.
func runClientRuntime(deps clientRuntime) error {
	config, err := localserver.ConfigFromEnvironment(os.LookupEnv)
	if err != nil {
		return err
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
	changes := localserver.NewChanges()
	handler, err := localserver.NewHandler(localserver.Options{
		Application: deps.server.ServerHandler(), Bridge: deps.app, Changes: changes,
		AllowedHosts: config.AllowedHosts, BrowserView: config.BrowserView,
		Info: func() localserver.Info {
			return localserver.Info{Version: desktopVersion, BookingEgress: bookingEgress.State()}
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
	deps.app.managedEgress = true
	deps.app.startup(ctx, changes.Emit, quit)
	go superviseEmbeddedProbe(ctx, deps.probe, func(error) {
		deps.server.RecordLocalSystemEvent(desktopErrorEvent(deps.store.UserID(), "probe.runtime_failed",
			"일정 스캐너가 중지되었습니다. 앱을 다시 시작하세요."))
		quit()
	})
	logging.Info(ctx, "Client server listening", "event", "client.server.listening",
		"address", listener.Addr().String(), "browser_view", config.BrowserView != nil)
	err = localserver.Serve(ctx, listener, handler)
	if errors.Is(context.Cause(ctx), errServerStopped) {
		err = errors.Join(err, errServerStopped)
	}
	return err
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
