// Package localserver serves the Cineko UI and its settings bridge over an
// HTTP listener. The server build uses it in place of the Wails window.
package localserver

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
)

const (
	listenVariable       = "CINEKO_SERVER_LISTEN"
	allowedHostsVariable = "CINEKO_SERVER_ALLOWED_HOSTS"
	browserViewVariable  = "CINEKO_BROWSER_VIEW_URL"
	publicURLVariable    = "CINEKO_SERVER_PUBLIC_URL"
	screenSizeVariable   = "CINEKO_SCREEN_GEOMETRY"
	defaultListenAddress = "127.0.0.1:8787"
)

var screenSizePattern = regexp.MustCompile(`^[1-9][0-9]{2,4}x[1-9][0-9]{2,4}$`)

// Config is the listener and access configuration of the server build.
type Config struct {
	// Listen is the TCP address the UI listens on.
	Listen string
	// AllowedHosts are the extra Host header names accepted besides loopback.
	AllowedHosts []string
	// BrowserView is the noVNC origin that shows the booking browser. Nil
	// means the remote browser view is not available.
	BrowserView *url.URL
	// PublicURL is the address people open the UI at from other devices. It
	// only goes into notification messages. Nil means messages carry no link.
	PublicURL *url.URL
	// ScreenSize is the size the booking browser's display starts with, as
	// "1920x1200". The remote view changes the size to fit the device that
	// looks at it, and this is what it goes back to. Empty means unknown.
	ScreenSize string
}

// AppLink is the UI address for notification messages, or "" when unknown.
func (config Config) AppLink() string {
	if config.PublicURL == nil {
		return ""
	}
	return config.PublicURL.String() + "/"
}

// PaymentLink is where a person on another device finds the retained
// payment window: the remote browser view when there is one, else the UI.
func (config Config) PaymentLink() string {
	if config.PublicURL == nil || config.BrowserView == nil {
		return config.AppLink()
	}
	return config.PublicURL.String() + browserViewPrefix + "/"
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
	if value := lookupTrimmed(lookup, publicURLVariable); value != "" {
		target, err := parsePublicURL(value)
		if err != nil {
			return Config{}, err
		}
		config.PublicURL = target
	}
	if value := lookupTrimmed(lookup, screenSizeVariable); value != "" {
		if !screenSizePattern.MatchString(value) {
			return Config{}, fmt.Errorf("%s must be a size such as 1920x1200", screenSizeVariable)
		}
		config.ScreenSize = value
	}
	return config, nil
}

func parsePublicURL(value string) (*url.URL, error) {
	target, err := url.Parse(value)
	if err != nil || target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") {
		return nil, fmt.Errorf("%s must be an http or https address", publicURLVariable)
	}
	if target.User != nil || target.RawQuery != "" || target.Fragment != "" {
		return nil, errors.New(publicURLVariable + " must not contain credentials, a query, or a fragment")
	}
	target.Path = strings.TrimRight(target.Path, "/")
	target.RawPath = ""
	return target, nil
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
