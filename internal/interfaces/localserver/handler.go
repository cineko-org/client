package localserver

import (
	"context"
	_ "embed"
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
)

// browserViewPage is the entry of the remote view. It shows noVNC, which the
// rest of the prefix proxies, at the size of the device that opened it.
//
//go:embed browser_view.html
var browserViewPage []byte

// favicon answers the request every browser makes on its own. The
// application has no such route and would log each request as a failed one.
//
//go:embed favicon.png
var favicon []byte

// ScannerBridge is the scanner settings surface, which only operators reach.
type ScannerBridge interface {
	GetScannerSettings() (string, error)
	SaveScannerSettings(input string) (string, error)
}

// HookBridge is one person's notification settings.
type HookBridge interface {
	GetHookSettings() (string, error)
	SaveHookSettings(input string) (string, error)
}

// Session is what the server keeps for one signed-in person.
type Session interface {
	// Application serves the UI and the person's API.
	Application() http.Handler
	// Hooks reads and saves the person's notification settings.
	Hooks() HookBridge
	// BrowserView starts the person's virtual display when needed and
	// returns the address of its noVNC bridge and the record of who looks
	// at it. The display stays up until release runs.
	BrowserView(ctx context.Context) (target *url.URL, viewers *Viewers, release func(), err error)
}

// Sessions finds or starts the session of a person.
type Sessions interface {
	Session(ctx context.Context, identity Identity) (Session, error)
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
	// Sessions holds each person's UI, API, settings, and remote view.
	Sessions Sessions
	// Scanner reads and saves the scanner settings.
	Scanner ScannerBridge
	Changes *Changes
	// AllowedHosts are accepted in the Host header besides loopback names.
	AllowedHosts []string
	// BrowserView tells whether people have a remote view of their
	// booking browser under /browser/.
	BrowserView bool
	// Info reports the current runtime state.
	Info func() Info
	// ScannerSettingsSaved runs after the Soxy settings change. Optional.
	ScannerSettingsSaved func(context.Context)
	// DevUser is the person a request without the sign-in proxy's headers
	// is made for. Empty refuses such requests. For local development only.
	DevUser string
	// Operators are the people who may see the logs and change what
	// concerns everyone.
	Operators []string
	// ReservedUserIDs can never sign in, such as the owner of the data of
	// a single-user Cineko.
	ReservedUserIDs []string
}

// NewHandler builds the guarded HTTP surface of the server.
func NewHandler(options Options) (http.Handler, error) {
	if options.Sessions == nil || options.Scanner == nil || options.Changes == nil || options.Info == nil {
		return nil, errors.New("local server dependencies are incomplete")
	}
	sessions := options.Sessions
	api := http.NewServeMux()
	api.HandleFunc("GET /api/server/info", func(writer http.ResponseWriter, _ *http.Request) {
		info := options.Info()
		info.BrowserView = options.BrowserView
		writeJSON(writer, http.StatusOK, info)
	})
	api.HandleFunc("GET /api/server/user", func(writer http.ResponseWriter, request *http.Request) {
		identity, _ := IdentityFrom(request.Context())
		writeJSON(writer, http.StatusOK, struct {
			UserID      string `json:"userId"`
			DisplayName string `json:"displayName"`
			Operator    bool   `json:"operator"`
		}{identity.ID, identity.Name, identity.Operator})
	})
	api.HandleFunc("GET /api/server/settings/scanner", readSettings(func(*http.Request) (string, error) {
		return options.Scanner.GetScannerSettings()
	}))
	api.HandleFunc("PUT /api/server/settings/scanner", saveSettings(func(_ *http.Request, input string) (string, error) {
		return options.Scanner.SaveScannerSettings(input)
	}, options.ScannerSettingsSaved))
	api.HandleFunc("GET /api/server/settings/hooks", readSettings(func(request *http.Request) (string, error) {
		session, err := sessionFor(request, sessions)
		if err != nil {
			return "", err
		}
		return session.Hooks().GetHookSettings()
	}))
	api.HandleFunc("PUT /api/server/settings/hooks", saveSettings(func(request *http.Request, input string) (string, error) {
		session, err := sessionFor(request, sessions)
		if err != nil {
			return "", err
		}
		return session.Hooks().SaveHookSettings(input)
	}, nil))
	api.Handle("GET "+changesRoute, options.Changes)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(writer http.ResponseWriter, _ *http.Request) {
		writeJSON(writer, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /favicon.ico", func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "image/png")
		writer.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = writer.Write(favicon)
	})
	// These routes stay out of the request log, which records the body of a
	// failed request: a rejected save would write the Soxy token or a webhook
	// secret to disk. The bridge methods log their own outcome without it.
	mux.Handle("/api/server/", noStore(api))
	view := http.NotFoundHandler()
	if options.BrowserView {
		view = browserView(sessions)
	}
	mux.Handle(browserViewPrefix+"/", view)
	mux.Handle(browserViewPrefix, view)
	mux.Handle("/", http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		session, err := sessionFor(request, sessions)
		if err != nil {
			writeError(writer, http.StatusServiceUnavailable, err)
			return
		}
		session.Application().ServeHTTP(writer, request)
	}))
	resolver := newIdentityResolver(options.DevUser, options.Operators, options.ReservedUserIDs)
	return newAccessGuard(options.AllowedHosts).wrap(resolver.requireIdentity(mux)), nil
}

func sessionFor(request *http.Request, sessions Sessions) (Session, error) {
	identity, ok := IdentityFrom(request.Context())
	if !ok {
		return nil, errors.New("signed-in person is unknown")
	}
	return sessions.Session(request.Context(), identity)
}

func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Cache-Control", "no-store")
		writer.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(writer, request)
	})
}

func readSettings(read func(*http.Request) (string, error)) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		payload, err := read(request)
		if err != nil {
			writeError(writer, http.StatusInternalServerError, err)
			return
		}
		writePayload(writer, payload)
	}
}

func saveSettings(save func(*http.Request, string) (string, error), saved func(context.Context)) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, maximumSettingsBytes))
		if err != nil {
			writeError(writer, http.StatusRequestEntityTooLarge, errors.New("settings payload is too large"))
			return
		}
		payload, err := save(request, string(body))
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

// browserView proxies the noVNC of the requesting person's own display,
// including its WebSocket, so the booking browser is reached through the
// same guarded origin as the UI and nobody reaches another person's screen.
func browserView(sessions Sessions) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case browserViewPrefix:
			// The page names noVNC's files relative to the prefix.
			http.Redirect(writer, request, browserViewPrefix+"/", http.StatusFound)
			return
		case browserViewPrefix + "/":
			writer.Header().Set("Content-Type", "text/html; charset=utf-8")
			writer.Header().Set("Cache-Control", "no-cache")
			_, _ = writer.Write(browserViewPage)
			return
		}
		session, err := sessionFor(request, sessions)
		if err != nil {
			http.Error(writer, "remote browser view is unavailable", http.StatusServiceUnavailable)
			return
		}
		target, viewers, release, err := session.BrowserView(request.Context())
		if err != nil || target == nil {
			http.Error(writer, "remote browser view is unavailable", http.StatusBadGateway)
			return
		}
		defer release()
		proxy := &httputil.ReverseProxy{
			Rewrite: func(proxied *httputil.ProxyRequest) {
				proxied.SetURL(target)
				// The bridge must not learn who is looking.
				for _, header := range []string{forwardedUserHeader, forwardedEmailHeader, forwardedUsernameHeader} {
					proxied.Out.Header.Del(header)
				}
			},
			ErrorHandler: func(writer http.ResponseWriter, _ *http.Request, _ error) {
				http.Error(writer, "remote browser view is unavailable", http.StatusBadGateway)
			},
		}
		// The proxy returns from a WebSocket request only when the viewer
		// disconnects, so the request spans the time the view is on screen.
		if viewers != nil && isBrowserViewSocket(request.URL.Path) {
			fits := request.URL.Query().Has(fittingViewerQuery)
			viewers.enter(fits)
			defer viewers.leave(fits)
		}
		http.StripPrefix(browserViewPrefix, proxy).ServeHTTP(writer, request)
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

// writeError keeps the bridge's own message, which the UI maps to user copy.
func writeError(writer http.ResponseWriter, status int, err error) {
	writeJSON(writer, status, map[string]map[string]string{"error": {"message": err.Error()}})
}
