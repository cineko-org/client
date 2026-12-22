package eventhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cineko-org/client/internal/logging"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

type Kind string

const (
	KindDiscord Kind = "discord"
	KindSlack   Kind = "slack"
	KindWebhook Kind = "webhook"

	defaultQueueSize = 128
)

type Adapter interface {
	Deliver(context.Context, *http.Client, *clientpb.WebhookTarget, *clientpb.AppEvent) error
}

type Failure struct {
	Target *clientpb.WebhookTarget
	Event  *clientpb.AppEvent
	Err    error
}

type Dispatcher struct {
	client   *http.Client
	timeout  time.Duration
	resolver ipResolver
	dial     func(context.Context, string, string) (net.Conn, error)
	adapters map[Kind]Adapter
	queue    chan *clientpb.AppEvent
	done     chan struct{}
	// retryDelays are the waits before each repeated attempt, and
	// retryWindow is how long all attempts together may take.
	retryDelays []time.Duration
	retryWindow time.Duration

	mu        sync.RWMutex
	targets   []*clientpb.WebhookTarget
	onFailure func(Failure)
	closeOnce sync.Once
}

func New(client *http.Client) *Dispatcher {
	if client == nil {
		client = &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	timeout := client.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	dispatcher := &Dispatcher{
		client: client, timeout: timeout, resolver: net.DefaultResolver,
		dial: (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		adapters: map[Kind]Adapter{
			KindDiscord: discordAdapter{},
			KindSlack:   slackAdapter{},
			KindWebhook: webhookAdapter{},
		},
		queue:       make(chan *clientpb.AppEvent, defaultQueueSize),
		done:        make(chan struct{}),
		retryDelays: []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second},
		retryWindow: 20 * time.Second,
	}
	go dispatcher.run()
	return dispatcher
}

func (dispatcher *Dispatcher) Configure(targets []*clientpb.WebhookTarget) error {
	normalized, err := normalizeTargets(targets, dispatcher.adapters)
	if err != nil {
		return err
	}
	dispatcher.mu.Lock()
	dispatcher.targets = normalized
	dispatcher.mu.Unlock()
	return nil
}

func (dispatcher *Dispatcher) SetFailureHandler(handler func(Failure)) {
	dispatcher.mu.Lock()
	dispatcher.onFailure = handler
	dispatcher.mu.Unlock()
}

func (dispatcher *Dispatcher) Publish(ctx context.Context, event *clientpb.AppEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-dispatcher.done:
		return errors.New("event hook dispatcher is closed")
	default:
	}
	select {
	case dispatcher.queue <- event:
		return nil
	default:
		return errors.New("event hook queue is full")
	}
}

func (dispatcher *Dispatcher) Close() {
	dispatcher.closeOnce.Do(func() { close(dispatcher.done) })
}

func (dispatcher *Dispatcher) run() {
	for {
		select {
		case event := <-dispatcher.queue:
			dispatcher.deliver(event)
		case <-dispatcher.done:
			return
		}
	}
}

func (dispatcher *Dispatcher) deliver(event *clientpb.AppEvent) {
	dispatcher.mu.RLock()
	targets := append([]*clientpb.WebhookTarget(nil), dispatcher.targets...)
	handler := dispatcher.onFailure
	dispatcher.mu.RUnlock()
	for _, target := range targets {
		if event == nil || target == nil || !target.GetEnabled() || !matches(target.GetEventKinds(), event.GetKind()) {
			continue
		}
		deadline := time.Now().Add(dispatcher.retryWindow)
		err := dispatcher.attempt(target, event, deadline)
		if !retryable(err) {
			dispatcher.finish(handler, target, event, err)
			continue
		}
		// The next event must not wait for this target to recover.
		go func() {
			dispatcher.finish(handler, target, event, dispatcher.retry(target, event, deadline, err))
		}()
	}
}

func (dispatcher *Dispatcher) attempt(target *clientpb.WebhookTarget, event *clientpb.AppEvent, deadline time.Time) error {
	timeout := min(dispatcher.timeout, time.Until(deadline))
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	client, err := dispatcher.clientForTarget(ctx, target.GetUrl())
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	return dispatcher.adapters[targetKind(target.GetUrl())].Deliver(ctx, client, target, event)
}

// finish reports the outcome of a delivery once no attempt is left.
func (dispatcher *Dispatcher) finish(handler func(Failure), target *clientpb.WebhookTarget, event *clientpb.AppEvent, err error) {
	if err == nil {
		// A delivered notification is otherwise only visible on the
		// receiving side. The target's URL is a credential and stays out.
		logging.Info(context.Background(), "hook.delivery.completed",
			"event", "hook.delivery.completed", "scenario", "notification",
			"operation", "deliver_hook", "outcome", "succeeded",
			"target_name", target.GetName(), "event_kind", event.GetKind())
		return
	}
	if handler != nil {
		handler(Failure{Target: target, Event: event, Err: err})
	}
}

func normalizeTargets(targets []*clientpb.WebhookTarget, adapters map[Kind]Adapter) ([]*clientpb.WebhookTarget, error) {
	result := make([]*clientpb.WebhookTarget, 0, len(targets))
	ids := make(map[string]struct{}, len(targets))
	for index, target := range targets {
		normalized, err := normalizeTarget(index, target, adapters)
		if err != nil {
			return nil, err
		}
		if _, exists := ids[normalized.GetId()]; exists {
			return nil, fmt.Errorf("hook ID %q is duplicated", normalized.GetId())
		}
		ids[normalized.GetId()] = struct{}{}
		result = append(result, normalized)
	}
	return result, nil
}

func normalizeTarget(index int, target *clientpb.WebhookTarget, adapters map[Kind]Adapter) (*clientpb.WebhookTarget, error) {
	if target == nil {
		return nil, fmt.Errorf("hook %d: target is required", index+1)
	}
	target = proto.CloneOf(target)
	target.SetId(strings.TrimSpace(target.GetId()))
	target.SetName(strings.TrimSpace(target.GetName()))
	target.SetUrl(strings.TrimSpace(target.GetUrl()))
	if target.GetId() == "" {
		return nil, fmt.Errorf("hook %d: ID is required", index+1)
	}
	if target.GetName() == "" {
		return nil, fmt.Errorf("hook %q: name is required", target.GetId())
	}
	kind := targetKind(target.GetUrl())
	if _, exists := adapters[kind]; !exists {
		return nil, fmt.Errorf("hook %q: unsupported adapter %q", target.GetId(), kind)
	}
	parsed, err := url.Parse(target.GetUrl())
	if err != nil || parsed.Hostname() == "" {
		return nil, fmt.Errorf("hook %q: valid URL is required", target.GetId())
	}
	if err := validateTargetURL(target, kind, parsed); err != nil {
		return nil, err
	}
	if query := parsed.Query(); kind == KindDiscord && query.Has(discordMentionRole) && !isDiscordID(query.Get(discordMentionRole)) {
		return nil, fmt.Errorf("hook %q: %s must be a Discord role ID", target.GetId(), discordMentionRole)
	}
	target.SetEventKinds(uniqueStrings(target.GetEventKinds()))
	return target, nil
}

func validateTargetURL(target *clientpb.WebhookTarget, kind Kind, parsed *url.URL) error {
	if parsed.User != nil {
		return fmt.Errorf("hook %q: URL credentials are not allowed", target.GetId())
	}
	if parsed.Scheme != "https" && (parsed.Scheme != "http" || !isLoopback(parsed.Hostname())) {
		return fmt.Errorf("hook %q: HTTPS is required outside loopback", target.GetId())
	}
	if ip := net.ParseIP(parsed.Hostname()); ip != nil && !isLoopback(parsed.Hostname()) && !isPublicWebhookIP(ip) {
		return fmt.Errorf("hook %q: private or reserved destinations are not allowed", target.GetId())
	}
	switch {
	case kind == KindDiscord && !isDiscordWebhook(parsed):
		return fmt.Errorf("hook %q: invalid Discord webhook URL", target.GetId())
	case kind == KindSlack && !isSlackWebhook(parsed):
		return fmt.Errorf("hook %q: invalid Slack webhook URL", target.GetId())
	default:
		return nil
	}
}

func targetKind(rawURL string) Kind {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return KindWebhook
	}
	host := strings.ToLower(parsed.Hostname())
	switch host {
	case "discord.com", "discordapp.com":
		return KindDiscord
	case "hooks.slack.com", "hooks.slack-gov.com":
		return KindSlack
	default:
		return KindWebhook
	}
}

func isLoopback(host string) bool {
	return strings.EqualFold(host, "localhost") || net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback()
}

type ipResolver interface {
	LookupIPAddr(context.Context, string) ([]net.IPAddr, error)
}

var blockedWebhookPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.31.196.0/24"),
	netip.MustParsePrefix("192.52.193.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("192.175.48.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("5f00::/16"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

func isPublicWebhookIP(ip net.IP) bool {
	address, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	address = address.Unmap()
	if !address.IsGlobalUnicast() {
		return false
	}
	for _, prefix := range blockedWebhookPrefixes {
		if prefix.Contains(address) {
			return false
		}
	}
	return true
}

func (dispatcher *Dispatcher) clientForTarget(ctx context.Context, rawURL string) (*http.Client, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Hostname() == "" {
		return nil, errors.New("webhook destination is invalid")
	}
	if isLoopback(parsed.Hostname()) {
		client := redirectSafeClient(dispatcher.client)
		client.Jar = nil
		client.Transport = directTransport(client.Transport)
		return client, nil
	}
	addresses, err := dispatcher.resolver.LookupIPAddr(ctx, parsed.Hostname())
	if err != nil || len(addresses) == 0 {
		return nil, &deliveryError{message: "webhook destination could not be resolved", temporary: true}
	}
	for _, address := range addresses {
		if !isPublicWebhookIP(address.IP) {
			return nil, errors.New("webhook destination resolved to a private or reserved address")
		}
	}
	pinnedIP := addresses[0].IP.String()
	client := redirectSafeClient(dispatcher.client)
	transport := directTransport(client.Transport)
	transport.DialTLSContext = nil
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		_, port, splitErr := net.SplitHostPort(address)
		if splitErr != nil {
			return nil, errors.New("webhook destination port is invalid")
		}
		return dispatcher.dial(ctx, network, net.JoinHostPort(pinnedIP, port))
	}
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	} else {
		transport.TLSClientConfig = transport.TLSClientConfig.Clone()
		transport.TLSClientConfig.MinVersion = max(transport.TLSClientConfig.MinVersion, tls.VersionTLS12)
	}
	transport.TLSClientConfig.ServerName = parsed.Hostname()
	client.Transport = transport
	client.Jar = nil
	return client, nil
}

func directTransport(roundTripper http.RoundTripper) *http.Transport {
	transport := cloneTransport(roundTripper)
	transport.Proxy = nil
	return transport
}

func redirectSafeClient(base *http.Client) *http.Client {
	client := *base
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &client
}

func cloneTransport(roundTripper http.RoundTripper) *http.Transport {
	if transport, ok := roundTripper.(*http.Transport); ok {
		return transport.Clone()
	}
	return &http.Transport{
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
	}
}

func isDiscordWebhook(parsed *url.URL) bool {
	host := strings.ToLower(parsed.Hostname())
	return (host == "discord.com" || host == "discordapp.com") &&
		hasWebhookPath(parsed.Path, []string{"api", "webhooks"}, 4)
}

func isSlackWebhook(parsed *url.URL) bool {
	host := strings.ToLower(parsed.Hostname())
	return (host == "hooks.slack.com" || host == "hooks.slack-gov.com") &&
		hasWebhookPath(parsed.Path, []string{"services"}, 4)
}

func hasWebhookPath(path string, prefix []string, minimumParts int) bool {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	return len(parts) >= minimumParts && slices.Equal(parts[:len(prefix)], prefix)
}

func uniqueStrings(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && !slices.Contains(result, value) {
			result = append(result, value)
		}
	}
	return result
}

func matches(filters []string, kind string) bool {
	return len(filters) == 0 || slices.Contains(filters, kind)
}

type webhookAdapter struct{}

func (webhookAdapter) Deliver(ctx context.Context, client *http.Client, target *clientpb.WebhookTarget, event *clientpb.AppEvent) error {
	payload, err := (protojson.MarshalOptions{UseProtoNames: false}).Marshal(event)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target.GetUrl(), bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "Cineko-Hook/1")
	request.Header.Set("X-Cineko-Event", event.GetKind())
	request.Header.Set("X-Cineko-Delivery", event.GetId())
	if target.GetSecret() != "" {
		mac := hmac.New(sha256.New, []byte(target.GetSecret()))
		_, _ = mac.Write(payload)
		request.Header.Set("X-Cineko-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	return send(client, request)
}

type discordAdapter struct{}

// discordMentionRole is a query parameter Cineko reads from a Discord hook
// URL and removes before sending. A message that mentions a role reaches a
// phone as a push notification where a plain channel message does not.
const discordMentionRole = "mention_role"

func (discordAdapter) Deliver(ctx context.Context, client *http.Client, target *clientpb.WebhookTarget, event *clientpb.AppEvent) error {
	endpoint, role := discordEndpoint(target.GetUrl())
	content := fmt.Sprintf("[%s] %s", eventTone(event), event.GetMessage())
	mentions := map[string]any{"parse": []string{}}
	if role != "" {
		content = fmt.Sprintf("<@&%s> %s", role, content)
		mentions["roles"] = []string{role}
	}
	payload, err := json.Marshal(map[string]any{"username": "Cineko", "content": content, "allowed_mentions": mentions})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "Cineko-Hook/1")
	return send(client, request)
}

// discordEndpoint splits a hook URL into the URL to post to and the role to
// mention. normalizeTarget has already checked that the URL and role parse.
func discordEndpoint(rawURL string) (string, string) {
	parsed, err := url.Parse(rawURL)
	if err != nil || !parsed.Query().Has(discordMentionRole) {
		return rawURL, ""
	}
	query := parsed.Query()
	role := query.Get(discordMentionRole)
	query.Del(discordMentionRole)
	parsed.RawQuery = query.Encode()
	return parsed.String(), role
}

// isDiscordID reports whether value has the form of a Discord snowflake.
func isDiscordID(value string) bool {
	if len(value) < 15 || len(value) > 20 {
		return false
	}
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}

type slackAdapter struct{}

func (slackAdapter) Deliver(ctx context.Context, client *http.Client, target *clientpb.WebhookTarget, event *clientpb.AppEvent) error {
	payload, err := json.Marshal(map[string]string{
		"text": fmt.Sprintf("[%s] %s", eventTone(event), event.GetMessage()),
	})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target.GetUrl(), bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "Cineko-Hook/1")
	return send(client, request)
}

func eventTone(event *clientpb.AppEvent) string {
	switch {
	case event.GetSuccess() != nil:
		return "success"
	case event.GetWarning() != nil:
		return "warning"
	case event.GetError() != nil:
		return "error"
	default:
		return "info"
	}
}

func send(client *http.Client, request *http.Request) error {
	// Keep the adapter usable in isolation while ensuring every webhook
	// delivery shares the same request-ID and structured HTTP logging boundary.
	observedClient := *client
	observedClient.Transport = logging.RoundTripper(client.Transport)
	var written atomic.Bool
	request = request.WithContext(httptrace.WithClientTrace(request.Context(), &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) { written.Store(info.Err == nil) },
	}))
	response, err := observedClient.Do(request)
	if err != nil {
		// A receiver that got the request and is slow to answer has most
		// likely taken it, so another attempt would tell the person twice.
		var failure net.Error
		unanswered := written.Load() && errors.As(err, &failure) && failure.Timeout()
		// url.Error includes the complete webhook URL. Discord, Slack, and
		// custom webhook paths frequently contain credentials.
		return &deliveryError{message: "webhook request failed", temporary: !unanswered}
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return responseError(response, time.Now())
	}
	return nil
}
