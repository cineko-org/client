package localserver

import (
	"net/http"
	"net/url"
	"strings"
)

// accessGuard rejects requests a browser sends on behalf of another site. The
// UI has no login, so the Host and Origin checks are what keep a web page the
// user visits from reaching the API or the remote browser view.
type accessGuard struct {
	hosts map[string]struct{}
}

func newAccessGuard(extraHosts []string) accessGuard {
	guard := accessGuard{hosts: map[string]struct{}{"localhost": {}, "127.0.0.1": {}, "::1": {}}}
	for _, host := range extraHosts {
		if host = normalizeHost(host); host != "" {
			guard.hosts[host] = struct{}{}
		}
	}
	return guard
}

func (guard accessGuard) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		// An unknown Host means the name was pointed at this listener from
		// outside (DNS rebinding), so nothing is served for it.
		if _, allowed := guard.hosts[normalizeHost(request.Host)]; !allowed {
			http.Error(writer, "host is not allowed", http.StatusForbidden)
			return
		}
		if !sameOrigin(request) {
			http.Error(writer, "cross-origin request refused", http.StatusForbidden)
			return
		}
		next.ServeHTTP(writer, request)
	})
}

func sameOrigin(request *http.Request) bool {
	if origin := request.Header.Get("Origin"); origin != "" {
		parsed, err := url.Parse(origin)
		return err == nil && strings.EqualFold(parsed.Host, request.Host)
	}
	// Browsers always send Origin with a WebSocket handshake, and WebSockets
	// are exempt from the same-origin policy, so a handshake without it is
	// refused rather than trusted.
	if isWebSocketUpgrade(request) {
		return false
	}
	if !protectedPath(request.URL.Path) {
		return true
	}
	switch request.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
		return true
	default:
		return false
	}
}

func protectedPath(path string) bool {
	return strings.HasPrefix(path, "/api/") || path == browserViewPrefix || strings.HasPrefix(path, browserViewPrefix+"/")
}

func isWebSocketUpgrade(request *http.Request) bool {
	return strings.EqualFold(request.Header.Get("Upgrade"), "websocket")
}
