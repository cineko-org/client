// Package localserver serves the Cineko UI and its settings bridge over an
// HTTP listener. The server build uses it in place of the Wails window.
package localserver

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

const (
	listenVariable       = "CINEKO_SERVER_LISTEN"
	allowedHostsVariable = "CINEKO_SERVER_ALLOWED_HOSTS"
	browserViewVariable  = "CINEKO_BROWSER_VIEW_URL"
	defaultListenAddress = "127.0.0.1:8787"
)

// Config is the listener and access configuration of the server build.
type Config struct {
	// Listen is the TCP address the UI listens on.
	Listen string
	// AllowedHosts are the extra Host header names accepted besides loopback.
	AllowedHosts []string
	// BrowserView is the noVNC origin that shows the booking browser. Nil
	// means the remote browser view is not available.
	BrowserView *url.URL
}

// ConfigFromEnvironment reads the server configuration. Unset variables keep
// the loopback-only defaults.
func ConfigFromEnvironment(lookup func(string) (string, bool)) (Config, error) {
	config := Config{Listen: defaultListenAddress}
	if value := lookupTrimmed(lookup, listenVariable); value != "" {
		if _, _, err := net.SplitHostPort(value); err != nil {
			return Config{}, fmt.Errorf("%s must be a host:port address: %w", listenVariable, err)
		}
		config.Listen = value
	}
	for _, host := range strings.Split(lookupTrimmed(lookup, allowedHostsVariable), ",") {
		host = normalizeHost(host)
		if host == "" {
			continue
		}
		if strings.ContainsAny(host, "/*@ ") {
			return Config{}, fmt.Errorf("%s accepts host names or IP addresses only", allowedHostsVariable)
		}
		config.AllowedHosts = append(config.AllowedHosts, host)
	}
	if value := lookupTrimmed(lookup, browserViewVariable); value != "" {
		target, err := parseBrowserView(value)
		if err != nil {
			return Config{}, err
		}
		config.BrowserView = target
	}
	return config, nil
}

func parseBrowserView(value string) (*url.URL, error) {
	target, err := url.Parse(value)
	if err != nil || target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") {
		return nil, fmt.Errorf("%s must be an http or https origin", browserViewVariable)
	}
	if target.User != nil || target.RawQuery != "" || target.Fragment != "" || strings.Trim(target.Path, "/") != "" {
		return nil, errors.New(browserViewVariable + " must not contain credentials, a path, or a query")
	}
	target.Path = ""
	return target, nil
}

func lookupTrimmed(lookup func(string) (string, bool), name string) string {
	value, _ := lookup(name)
	return strings.TrimSpace(value)
}

// normalizeHost reduces a Host header or a configured name to a comparable
// host: lower case, without port, brackets, or a trailing dot.
func normalizeHost(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}
	value = strings.TrimSuffix(strings.TrimPrefix(value, "["), "]")
	return strings.TrimSuffix(value, ".")
}
