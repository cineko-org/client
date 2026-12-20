// Package localserver serves the Cineko UI and its settings bridge over an
// HTTP listener.
package localserver

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

const (
	listenVariable          = "CINEKO_SERVER_LISTEN"
	allowedHostsVariable    = "CINEKO_SERVER_ALLOWED_HOSTS"
	virtualDisplaysVariable = "CINEKO_VIRTUAL_DISPLAYS"
	publicURLVariable       = "CINEKO_SERVER_PUBLIC_URL"
	screenSizeVariable      = "CINEKO_SCREEN_GEOMETRY"
	devUserVariable         = "CINEKO_SERVER_DEV_USER"
	defaultListenAddress    = "127.0.0.1:8787"
	defaultScreenSize       = "1920x1200"
)

var screenSizePattern = regexp.MustCompile(`^[1-9][0-9]{2,4}x[1-9][0-9]{2,4}$`)

// Config is the listener and access configuration of the server.
type Config struct {
	// Listen is the TCP address the UI listens on.
	Listen string
	// AllowedHosts are the extra Host header names accepted besides loopback.
	AllowedHosts []string
	// BrowserView tells whether each person's booking browser opens on a
	// virtual display of their own that /browser/ shows. False leaves the
	// browsers on the screen of the process and serves no remote view.
	BrowserView bool
	// PublicURL is the address people open the UI at from other devices. It
	// only goes into notification messages. Nil means messages carry no link.
	PublicURL *url.URL
	// ScreenSize is the size the booking browser's display starts with, as
	// "1920x1200". The remote view changes the size to fit the device that
	// looks at it, and this is what it goes back to. xrandr only takes the
	// sizes Xtigervnc offers by itself; 1920x1200 is one of them and is
	// larger than the 1440x1100 booking window.
	ScreenSize string
	// DevUser is the person requests without the sign-in proxy's headers
	// are made for, as an operator. Empty refuses them. For local
	// development only: it needs a loopback Listen and no PublicURL.
	DevUser string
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
	if config.PublicURL == nil || !config.BrowserView {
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
	switch strings.ToLower(lookupTrimmed(lookup, virtualDisplaysVariable)) {
	case "", "0", "false", "no", "off":
	case "1", "true", "yes", "on":
		config.BrowserView = true
	default:
		return Config{}, fmt.Errorf("%s must be on or off", virtualDisplaysVariable)
	}
	if value := lookupTrimmed(lookup, publicURLVariable); value != "" {
		target, err := parsePublicURL(value)
		if err != nil {
			return Config{}, err
		}
		config.PublicURL = target
	}
	config.ScreenSize = defaultScreenSize
	if value := lookupTrimmed(lookup, screenSizeVariable); value != "" {
		if !screenSizePattern.MatchString(value) {
			return Config{}, fmt.Errorf("%s must be a size such as 1920x1200", screenSizeVariable)
		}
		config.ScreenSize = value
	}
	if err := readIdentityConfig(lookup, &config); err != nil {
		return Config{}, err
	}
	return config, nil
}

// readIdentityConfig reads who requests without the proxy are made for.
// That person signs in anyone who reaches the listener, so the server
// refuses to start with one where other devices can reach it.
func readIdentityConfig(lookup func(string) (string, bool), config *Config) error {
	config.DevUser = lookupTrimmed(lookup, devUserVariable)
	if config.DevUser == "" {
		return nil
	}
	if len(config.DevUser) > maximumUserIDLength || strings.IndexFunc(config.DevUser, unicode.IsControl) >= 0 {
		return fmt.Errorf("%s must be a short user id", devUserVariable)
	}
	if config.PublicURL != nil {
		return fmt.Errorf("%s is for local development only and cannot be set together with %s: "+
			"unset %s behind the sign-in proxy", devUserVariable, publicURLVariable, devUserVariable)
	}
	if !loopbackAddress(config.Listen) {
		return fmt.Errorf("%s is for local development only and needs %s on a loopback address such as 127.0.0.1:8787, not %q: "+
			"unset %s behind the sign-in proxy", devUserVariable, listenVariable, config.Listen, devUserVariable)
	}
	return nil
}

// loopbackAddress reports whether the host:port address listens on this
// machine only. An empty host listens on every interface.
func loopbackAddress(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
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
