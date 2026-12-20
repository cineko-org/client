package main

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/cineko-org/client/internal/application"
	"github.com/cineko-org/client/internal/interfaces/webui"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
)

type desktopSettingsRepository interface {
	GetSettings(context.Context, *clientpb.Settings) (int64, error)
	PutSettings(context.Context, *clientpb.Settings, int64) error
}

// DesktopApp holds the local settings, hook, and monitor wiring that the HTTP
// server runtime exposes to the UI.
type DesktopApp struct {
	scanner  scannerSettingsService
	server   *webui.Server
	settings desktopSettingsRepository
	hooks    hookConfigurator
	userID   string
	monitor  *desktopMonitorWorker

	contextMu  sync.RWMutex
	ctx        context.Context
	emitEvent  func(string, ...any)
	settingsMu sync.Mutex
}

func newDesktopApp(
	server *webui.Server,
	settings desktopSettingsRepository,
	hookConfig ...hookConfigurator,
) *DesktopApp {
	app := &DesktopApp{server: server, settings: settings}
	if len(hookConfig) > 0 {
		app.hooks = hookConfig[0]
	}
	return app
}

// startup binds the application lifetime to the HTTP server runtime. emit
// delivers UI events over the change stream and quit ends the process.
func (app *DesktopApp) startup(ctx context.Context, emit func(string, ...any), quit func()) {
	app.contextMu.Lock()
	app.ctx = ctx
	app.emitEvent = emit
	app.contextMu.Unlock()
	if changes, ok := app.settings.(interface{ ResourceChanged() <-chan struct{} }); ok {
		go func() {
			for {
				select {
				case <-changes.ResourceChanged():
					app.emit("data:changed")
					if app.server != nil {
						app.server.NotifyExecutionEvent()
					}
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	if err := app.applySavedHookSettings(); err != nil {
		app.server.RecordLocalSystemEvent(desktopErrorEvent(app.activeUserID(), "hook.invalid", "저장된 외부 알림 설정을 적용하지 못했습니다. 설정을 확인하세요."))
	}
	app.server.Start(ctx)
	if app.monitor != nil {
		app.server.SetMonitoringRunning(true)
		go func() {
			defer app.server.SetMonitoringRunning(false)
			if err := app.monitor.Run(ctx); err != nil {
				app.server.RecordLocalSystemEvent(desktopErrorEvent(
					app.activeUserID(), "monitor.supervisor_failed", "로컬 예매 모니터가 중지되었습니다. 앱을 다시 시작하세요.",
				))
				quit()
			}
		}()
	}
}

func (app *DesktopApp) GetUserID() (string, error) {
	if app.userID == "" {
		return "", errors.New("local user is unavailable")
	}
	return app.userID, nil
}

func (app *DesktopApp) setUserID(userID string) {
	app.userID = strings.TrimSpace(userID)
}

func (app *DesktopApp) activeUserID() string {
	return app.userID
}

func (app *DesktopApp) readSettings() (*clientpb.Settings, error) {
	app.settingsMu.Lock()
	defer app.settingsMu.Unlock()
	return app.readSettingsRemote()
}

func (app *DesktopApp) readSettingsRemote() (*clientpb.Settings, error) {
	if app.settings == nil {
		return nil, errors.New("local settings are unavailable")
	}
	settings := &clientpb.Settings{}
	if _, err := app.settings.GetSettings(app.contextOrBackground(), settings); err != nil {
		return nil, err
	}
	return settings, nil
}

func (app *DesktopApp) updateSettings(
	update func(*clientpb.Settings) error,
) error {
	app.settingsMu.Lock()
	defer app.settingsMu.Unlock()
	if app.settings == nil {
		return errors.New("local settings are unavailable")
	}
	for range 3 {
		settings := &clientpb.Settings{}
		revision, err := app.settings.GetSettings(app.contextOrBackground(), settings)
		if errors.Is(err, application.ErrNotFound) {
			settings = &clientpb.Settings{}
			revision = 0
		} else if err != nil {
			return err
		}
		if err := update(settings); err != nil {
			return err
		}
		if err := app.settings.PutSettings(app.contextOrBackground(), settings, revision); err == nil {
			return nil
		} else if !errors.Is(err, application.ErrConflict) {
			return err
		}
	}
	return application.ErrConflict
}

func (app *DesktopApp) context() context.Context {
	app.contextMu.RLock()
	defer app.contextMu.RUnlock()
	return app.ctx
}

func (app *DesktopApp) contextOrBackground() context.Context {
	if ctx := app.context(); ctx != nil {
		return ctx
	}
	return context.Background()
}

func (app *DesktopApp) emit(name string, args ...any) {
	app.contextMu.RLock()
	emitter := app.emitEvent
	app.contextMu.RUnlock()
	if emitter != nil {
		emitter(name, args...)
	}
}
