// Package soxy leases session-scoped egress proxies from a Soxy control plane.
package soxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cineko-org/client/internal/adapters/egress"
)

const (
	defaultSessionTTL       = 10 * time.Minute
	minimumSessionTTL       = 5 * time.Minute
	maximumSessionTTL       = 24 * time.Hour
	defaultMaxRenewFailures = 3
	requestTimeout          = 15 * time.Second
	cleanupTimeout          = 10 * time.Second
)

var (
	// ErrNoCapacity reports that every Soxy slot is leased, rotating, or failed.
	ErrNoCapacity = errors.New("no Soxy proxy slot is currently available")
	// ErrLeaseLost reports that Soxy closed the session or renewal kept failing.
	ErrLeaseLost = errors.New("soxy proxy lease was lost")

	clientNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

// APIError is a non-success response from the Soxy control plane.
type APIError struct {
	Status int
	Code   string
}

func (err *APIError) Error() string {
	if err.Code != "" {
		return fmt.Sprintf("Soxy returned HTTP %d (%s)", err.Status, err.Code)
	}
	return fmt.Sprintf("Soxy returned HTTP %d", err.Status)
}

// Config identifies one Soxy control plane and the lease timing policy.
type Config struct {
	URL   string
	Token string
	// Client labels this program's sessions so a restart can release the
	// leases its previous run left behind.
	Client           string
	SessionTTL       time.Duration
	RenewInterval    time.Duration
	MaxRenewFailures int
	HTTPClient       *http.Client
}

// Client talks to one Soxy control plane.
type Client struct {
	baseURL          string
	token            string
	name             string
	sessionTTL       time.Duration
	renewInterval    time.Duration
	maxRenewFailures int
	httpClient       *http.Client
}

type session struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Ready  bool   `json:"ready"`
	Proxy  struct {
		Scheme   string `json:"scheme"`
		Host     string `json:"host"`
		Port     int    `json:"port"`
		Username string `json:"username"`
		Password string `json:"password"`
	} `json:"proxy"`
}

// New validates the configuration and creates a client. It sends no request.
func New(config Config) (*Client, error) {
	baseURL, plainHTTP, err := parseOrigin(config.URL)
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(config.Token)
	if token == "" {
		return nil, errors.New("soxy API token is required")
	}
	name := strings.TrimSpace(config.Client)
	if !clientNamePattern.MatchString(name) {
		return nil, errors.New("soxy client name must be 1-64 letters, digits, '.', '_' or '-'")
	}
	if config.SessionTTL == 0 {
		config.SessionTTL = defaultSessionTTL
	}
	if config.SessionTTL < minimumSessionTTL || config.SessionTTL > maximumSessionTTL {
		return nil, fmt.Errorf("soxy session TTL must be between %s and %s", minimumSessionTTL, maximumSessionTTL)
	}
	if config.RenewInterval == 0 {
		config.RenewInterval = config.SessionTTL / 2
	}
	if config.RenewInterval < 0 || config.RenewInterval >= config.SessionTTL {
		return nil, errors.New("soxy renewal interval must be positive and shorter than the session TTL")
	}
	if config.MaxRenewFailures == 0 {
		config.MaxRenewFailures = defaultMaxRenewFailures
	}
	if config.MaxRenewFailures < 1 {
		return nil, errors.New("soxy renewal failure limit must be positive")
	}
	httpClient := config.HTTPClient
	if httpClient == nil {
		httpClient = defaultHTTPClient(plainHTTP)
	}
	clone := *httpClient
	clone.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{
		baseURL: baseURL, token: token, name: name,
		sessionTTL: config.SessionTTL, renewInterval: config.RenewInterval,
		maxRenewFailures: config.MaxRenewFailures, httpClient: &clone,
	}, nil
}

func parseOrigin(rawURL string) (string, bool, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", false, errors.New("soxy URL is invalid")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" || parsed.Host == "" {
		return "", false, errors.New("soxy URL must be an HTTP or HTTPS origin")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path != "" && parsed.Path != "/" {
		return "", false, errors.New("soxy URL must not contain credentials, a path, query, or fragment")
	}
	return parsed.Scheme + "://" + parsed.Host, parsed.Scheme == "http", nil
}

// The bearer token travels in clear text over plain HTTP, so such an origin
// may only resolve to loopback or private addresses.
func defaultHTTPClient(plainHTTP bool) *http.Client {
	transport := &http.Transport{
		Proxy:                 nil,
		MaxIdleConns:          4,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: requestTimeout,
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	transport.DialContext = dialer.DialContext
	if plainHTTP {
		transport.DialContext = privateDialContext(dialer, net.DefaultResolver.LookupIPAddr)
	}
	return &http.Client{Timeout: requestTimeout, Transport: transport}
}

func privateDialContext(
	dialer *net.Dialer,
	lookup func(context.Context, string) ([]net.IPAddr, error),
) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, fmt.Errorf("parse Soxy address: %w", err)
		}
		addresses, err := lookup(ctx, host)
		if err != nil || len(addresses) == 0 {
			return nil, errors.New("soxy host cannot be resolved")
		}
		for _, resolved := range addresses {
			if !resolved.IP.IsPrivate() && !resolved.IP.IsLoopback() {
				return nil, errors.New("soxy URL must use HTTPS unless its host resolves only to private addresses")
			}
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(addresses[0].IP.String(), port))
	}
}

// Check proves that the control plane is reachable and accepts the token.
func (client *Client) Check(ctx context.Context) error {
	return client.request(ctx, http.MethodGet, "/v1/capacity", nil, http.StatusOK, nil)
}

// ReleaseStale closes every active session that carries this client's name.
// It returns how many sessions Soxy closed.
func (client *Client) ReleaseStale(ctx context.Context) (int, error) {
	var response struct {
		Released int `json:"released"`
	}
	path := "/v1/sessions?client=" + url.QueryEscape(client.name)
	if err := client.request(ctx, http.MethodDelete, path, nil, http.StatusOK, &response); err != nil {
		return 0, err
	}
	return response.Released, nil
}

// Lease reserves one slot and keeps it renewed until the returned session is
// closed. Every purpose takes the first available slot.
func (client *Client) Lease(parent context.Context, _ egress.Purpose) (egress.ManagedSession, error) {
	if parent == nil {
		return egress.ManagedSession{}, errors.New("soxy lease context is required")
	}
	created, err := client.createSession(parent)
	if err != nil {
		return egress.ManagedSession{}, err
	}
	proxy, err := proxyFromSession(created)
	if err != nil {
		return egress.ManagedSession{}, errors.Join(err, client.releaseSession(created.ID))
	}
	leaseContext, cancel := context.WithCancelCause(parent)
	done := make(chan struct{})
	go client.keepAlive(leaseContext, cancel, created.ID, done)
	return egress.ManagedSession{
		Proxy:   proxy,
		Context: leaseContext,
		Close: func() error {
			cancel(nil)
			<-done
			return client.releaseSession(created.ID)
		},
	}, nil
}

func (client *Client) createSession(ctx context.Context) (session, error) {
	payload := struct {
		TTLSeconds int64  `json:"ttl_seconds"`
		Client     string `json:"client"`
	}{TTLSeconds: int64(client.sessionTTL / time.Second), Client: client.name}
	var created session
	if err := client.request(ctx, http.MethodPost, "/v1/sessions", payload, http.StatusCreated, &created); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict {
			return session{}, ErrNoCapacity
		}
		return session{}, err
	}
	if created.ID == "" {
		return session{}, errors.New("soxy returned a session without an ID")
	}
	if created.Status != "active" || !created.Ready {
		return session{}, errors.Join(errors.New("soxy returned a session that is not ready"), client.releaseSession(created.ID))
	}
	return created, nil
}

func proxyFromSession(created session) (egress.Proxy, error) {
	if created.Proxy.Host == "" || created.Proxy.Port < 1 || created.Proxy.Port > 65535 {
		return egress.Proxy{}, errors.New("soxy returned an invalid proxy endpoint")
	}
	server := created.Proxy.Scheme + "://" + net.JoinHostPort(created.Proxy.Host, strconv.Itoa(created.Proxy.Port))
	proxy, err := egress.ParseProxy(server)
	if err != nil {
		return egress.Proxy{}, fmt.Errorf("soxy returned an invalid proxy endpoint: %w", err)
	}
	proxy.Username, proxy.Password = created.Proxy.Username, created.Proxy.Password
	return proxy, nil
}

func (client *Client) releaseSession(sessionID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	return client.request(ctx, http.MethodDelete, "/v1/sessions/"+url.PathEscape(sessionID), nil, http.StatusNoContent, nil)
}

func (client *Client) renewSession(ctx context.Context, sessionID string) error {
	payload := struct {
		TTLSeconds int64 `json:"ttl_seconds"`
	}{TTLSeconds: int64(client.sessionTTL / time.Second)}
	return client.request(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(sessionID)+"/extend", payload, http.StatusOK, nil)
}

func (client *Client) keepAlive(ctx context.Context, cancel context.CancelCauseFunc, sessionID string, done chan<- struct{}) {
	defer close(done)
	timer := time.NewTimer(client.renewInterval)
	defer timer.Stop()
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		err := client.renewSession(ctx, sessionID)
		if err == nil {
			failures = 0
			timer.Reset(client.renewInterval)
			continue
		}
		if ctx.Err() != nil {
			return
		}
		failures++
		if sessionGone(err) || failures >= client.maxRenewFailures {
			cancel(fmt.Errorf("%w: %w", ErrLeaseLost, err))
			return
		}
		timer.Reset(renewalRetryDelay(client.renewInterval))
	}
}

func sessionGone(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && (apiErr.Status == http.StatusNotFound || apiErr.Status == http.StatusConflict)
}

func renewalRetryDelay(interval time.Duration) time.Duration {
	return min(max(interval/10, time.Millisecond), 5*time.Second)
}

func (client *Client) request(
	ctx context.Context,
	method, path string,
	payload any,
	wantStatus int,
	destination any,
) error {
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("encode Soxy request: %w", err)
		}
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, client.baseURL+path, body)
	if err != nil {
		return fmt.Errorf("create Soxy request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+client.token)
	request.Header.Set("Accept", "application/json")
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("call Soxy: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != wantStatus {
		var envelope struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&envelope)
		return &APIError{Status: response.StatusCode, Code: envelope.Error.Code}
	}
	if destination == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(destination); err != nil {
		return fmt.Errorf("decode Soxy response: %w", err)
	}
	return nil
}
