package localserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
)

const (
	maximumSettingsBytes = 1 << 20
	browserViewPrefix    = "/browser"
	// browserViewPage opens noVNC connected to the WebSocket this server
	// proxies under the same prefix.
	browserViewPage = browserViewPrefix + "/vnc.html?autoconnect=1&reconnect=1&resize=scale&path=browser/websockify"
)

// Bridge is the settings surface the desktop build binds into its window.
// The server build reaches the same methods over HTTP.
type Bridge interface {
	GetUserID() (string, error)
	GetScannerSettings() (string, error)
	SaveScannerSettings(input string) (string, error)
	GetHookSettings() (string, error)
	SaveHookSettings(input string) (string, error)
}

// Info describes the running server to the UI.
type Info struct {
	Version string `json:"version"`
	// BookingEgress is how the booking browser reaches CGV: "soxy", "direct",
	// or "blocked" while Soxy is required but not configured.
	BookingEgress string `json:"bookingEgress"`
	// BrowserView reports whether /browser/ shows the booking browser.
	BrowserView bool `json:"browserView"`
}

// Options are the collaborators of the server handler.
type Options struct {
	// Application serves the UI assets and the shared API.
	Application http.Handler
	Bridge      Bridge
	Changes     *Changes
	// AllowedHosts are accepted in the Host header besides loopback names.
	AllowedHosts []string
	// BrowserView is the noVNC origin proxied under /browser/. Optional.
	BrowserView *url.URL
	// Info reports the current runtime state.
	Info func() Info
	// ScannerSettingsSaved runs after the Soxy settings change. Optional.
	ScannerSettingsSaved func(context.Context)
}

// NewHandler builds the guarded HTTP surface of the server build.
func NewHandler(options Options) (http.Handler, error) {
	if options.Application == nil || options.Bridge == nil || options.Changes == nil || options.Info == nil {
		return nil, errors.New("local server dependencies are incomplete")
	}
	bridge := options.Bridge
	api := http.NewServeMux()
	api.HandleFunc("GET /api/server/info", func(writer http.ResponseWriter, _ *http.Request) {
		info := options.Info()
		info.BrowserView = options.BrowserView != nil
		writeJSON(writer, http.StatusOK, info)
	})
	api.HandleFunc("GET /api/server/user", func(writer http.ResponseWriter, _ *http.Request) {
		userID, err := bridge.GetUserID()
		if err != nil {
			writeError(writer, http.StatusServiceUnavailable, err)
			return
		}
		writeJSON(writer, http.StatusOK, map[string]string{"userId": userID})
	})
	api.HandleFunc("GET /api/server/settings/scanner", readSettings(bridge.GetScannerSettings))
	api.HandleFunc("PUT /api/server/settings/scanner", saveSettings(bridge.SaveScannerSettings, options.ScannerSettingsSaved))
	api.HandleFunc("GET /api/server/settings/hooks", readSettings(bridge.GetHookSettings))
	api.HandleFunc("PUT /api/server/settings/hooks", saveSettings(bridge.SaveHookSettings, nil))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(writer http.ResponseWriter, _ *http.Request) {
		writeJSON(writer, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.Handle("GET "+changesRoute, options.Changes)
	// These routes stay out of the request log, which records the body of a
	// failed request: a rejected save would write the Soxy token or a webhook
	// secret to disk. The bridge methods log their own outcome without it.
	mux.Handle("/api/server/", noStore(api))
	mux.Handle(browserViewPrefix+"/", browserView(options.BrowserView))
	mux.Handle(browserViewPrefix, browserView(options.BrowserView))
	mux.Handle("/", options.Application)
	return newAccessGuard(options.AllowedHosts).wrap(mux), nil
}

func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Cache-Control", "no-store")
		writer.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(writer, request)
	})
}

func readSettings(read func() (string, error)) http.HandlerFunc {
	return func(writer http.ResponseWriter, _ *http.Request) {
		payload, err := read()
		if err != nil {
			writeError(writer, http.StatusInternalServerError, err)
			return
		}
		writePayload(writer, payload)
	}
}

func saveSettings(save func(string) (string, error), saved func(context.Context)) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, maximumSettingsBytes))
		if err != nil {
			writeError(writer, http.StatusRequestEntityTooLarge, errors.New("settings payload is too large"))
			return
		}
		payload, err := save(string(body))
		if err != nil {
			writeError(writer, http.StatusUnprocessableEntity, err)
			return
		}
		if saved != nil {
			saved(request.Context())
		}
		writePayload(writer, payload)
	}
}

// browserView proxies noVNC, including its WebSocket, so the booking browser
// is reached through the same guarded origin as the UI.
func browserView(target *url.URL) http.Handler {
	if target == nil {
		return http.NotFoundHandler()
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) { request.SetURL(target) },
		ErrorHandler: func(writer http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(writer, "remote browser view is unavailable", http.StatusBadGateway)
		},
	}
	stripped := http.StripPrefix(browserViewPrefix, proxy)
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == browserViewPrefix || request.URL.Path == browserViewPrefix+"/" {
			http.Redirect(writer, request, browserViewPage, http.StatusFound)
			return
		}
		stripped.ServeHTTP(writer, request)
	})
}

// writePayload relays a JSON document the bridge has already encoded.
func writePayload(writer http.ResponseWriter, payload string) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(writer, payload)
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}

// writeError keeps the bridge's own message, which the UI maps to user copy
// the same way it does for a rejected Wails binding call.
func writeError(writer http.ResponseWriter, status int, err error) {
	writeJSON(writer, status, map[string]map[string]string{"error": {"message": err.Error()}})
}
