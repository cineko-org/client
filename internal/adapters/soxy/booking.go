package soxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/cineko-org/client/internal/adapters/egress"
)

const (
	bookingEgressVariable = "CINEKO_BOOKING_EGRESS"
	clientNameVariable    = "CINEKO_SOXY_CLIENT"
	defaultBookingClient  = "cineko-booking"
)

// Booking egress states reported by BookingEgress.
const (
	// EgressSoxy means every booking browser leases a Soxy proxy.
	EgressSoxy = "soxy"
	// EgressDirect means the operator opted out and the browser connects directly.
	EgressDirect = "direct"
	// EgressBlocked means Soxy is required but not usable, so the browser
	// cannot open at all.
	EgressBlocked = "blocked"
)

// EgressTarget receives the egress policy. The browser factory implements it.
type EgressTarget interface {
	ConfigureEgress(egress.Config) error
}

// BookingEgress routes the authenticated booking browser through the Soxy
// endpoint the scanner already uses. It never falls back to a direct
// connection: without usable Soxy settings the browser is blocked.
type BookingEgress struct {
	target       EgressTarget
	settingsPath string
	lookup       func(string) (string, bool)
	clientName   string
	direct       bool
	httpClient   *http.Client

	mu            sync.Mutex
	state         string
	staleReleased bool
}

// NewBookingEgress reads the policy switches from the environment.
// CINEKO_BOOKING_EGRESS=direct opts out of Soxy; CINEKO_SOXY_CLIENT renames
// the session label, which must differ between instances that share a Soxy.
func NewBookingEgress(
	target EgressTarget,
	settingsPath string,
	lookup func(string) (string, bool),
) (*BookingEgress, error) {
	if target == nil || settingsPath == "" || lookup == nil {
		return nil, errors.New("booking egress dependencies are incomplete")
	}
	booking := &BookingEgress{target: target, settingsPath: settingsPath, lookup: lookup, clientName: defaultBookingClient}
	mode, _ := lookup(bookingEgressVariable)
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", EgressSoxy:
	case EgressDirect:
		booking.direct = true
	default:
		return nil, fmt.Errorf("%s must be %q or %q", bookingEgressVariable, EgressSoxy, EgressDirect)
	}
	if name, _ := lookup(clientNameVariable); strings.TrimSpace(name) != "" {
		booking.clientName = strings.TrimSpace(name)
	}
	if !clientNamePattern.MatchString(booking.clientName) {
		return nil, fmt.Errorf("%s must be 1-64 letters, digits, '.', '_' or '-'", clientNameVariable)
	}
	return booking, nil
}

// Apply installs the policy for the current settings and returns the state
// now in effect. An empty state means no policy could be installed. A
// non-empty state with an error means the policy is in place but something
// needs attention, such as unreadable settings that left the browser blocked.
func (booking *BookingEgress) Apply(ctx context.Context) (string, error) {
	booking.mu.Lock()
	defer booking.mu.Unlock()
	if booking.direct {
		if err := booking.target.ConfigureEgress(egress.Config{}); err != nil {
			return "", err
		}
		booking.state = EgressDirect
		return booking.state, nil
	}
	client, settingsErr := booking.client()
	config, state := egress.Config{RequireProxy: true}, EgressBlocked
	if client != nil {
		config.Managed, state = client.Lease, EgressSoxy
	}
	if err := booking.target.ConfigureEgress(config); err != nil {
		return "", errors.Join(settingsErr, err)
	}
	booking.state = state
	if client == nil || booking.staleReleased {
		return state, settingsErr
	}
	// Only the first policy of a run clears leftovers: a crashed run can leave
	// its sessions leased, while a later reload must not cut a live booking.
	booking.staleReleased = true
	releaseContext, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()
	if _, err := client.ReleaseStale(releaseContext); err != nil {
		return state, fmt.Errorf("release stale Soxy sessions: %w", err)
	}
	return state, nil
}

func (booking *BookingEgress) client() (*Client, error) {
	settings, err := LoadSettings(booking.settingsPath, booking.lookup)
	if err != nil || !settings.Configured() {
		return nil, err
	}
	return New(Config{URL: settings.URL, Token: settings.Token, Client: booking.clientName, HTTPClient: booking.httpClient})
}

// State reports the policy installed by the last successful Apply.
func (booking *BookingEgress) State() string {
	booking.mu.Lock()
	defer booking.mu.Unlock()
	return booking.state
}
