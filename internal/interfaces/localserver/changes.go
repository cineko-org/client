package localserver

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	changeBacklog     = 16
	changeKeepAlive   = 25 * time.Second
	changesRoute      = "/api/server/changes"
	changeEventPrefix = "event: "
)

// Changes fans UI events out to the browsers connected to the change stream.
// Each stream belongs to the person who opened it and hears only the events
// meant for that person or for everyone.
type Changes struct {
	mu          sync.Mutex
	subscribers map[chan string]string
}

// NewChanges creates an empty event fan-out.
func NewChanges() *Changes {
	return &Changes{subscribers: make(map[chan string]string)}
}

// Emit announces an event by name to the streams of owner, or to every
// stream when owner is "", which is for changes of shared data such as the
// catalog. Payloads are not forwarded: the UI reloads its state over HTTP
// when it hears a name. A subscriber that has fallen behind misses the event
// instead of blocking the caller.
func (changes *Changes) Emit(owner, name string) {
	if name = strings.TrimSpace(name); name == "" || strings.ContainsAny(name, "\r\n") {
		return
	}
	changes.mu.Lock()
	defer changes.mu.Unlock()
	for subscriber, subscriberOwner := range changes.subscribers {
		if owner != "" && subscriberOwner != owner {
			continue
		}
		select {
		case subscriber <- name:
		default:
		}
	}
}

func (changes *Changes) subscribe(owner string) (<-chan string, func()) {
	subscriber := make(chan string, changeBacklog)
	changes.mu.Lock()
	changes.subscribers[subscriber] = owner
	changes.mu.Unlock()
	return subscriber, func() {
		changes.mu.Lock()
		delete(changes.subscribers, subscriber)
		changes.mu.Unlock()
	}
}

// ServeHTTP streams events as server-sent events until the client leaves.
func (changes *Changes) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	identity, ok := IdentityFrom(request.Context())
	if !ok {
		http.Error(writer, "sign-in required", http.StatusUnauthorized)
		return
	}
	controller := http.NewResponseController(writer)
	events, unsubscribe := changes.subscribe(identity.ID)
	defer unsubscribe()
	writer.Header().Set("Content-Type", "text/event-stream")
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("X-Accel-Buffering", "no")
	writer.WriteHeader(http.StatusOK)
	if _, err := fmt.Fprint(writer, ": connected\n\n"); err != nil || controller.Flush() != nil {
		return
	}
	keepAlive := time.NewTicker(changeKeepAlive)
	defer keepAlive.Stop()
	for {
		message := ": keep-alive\n\n"
		select {
		case <-request.Context().Done():
			return
		case name := <-events:
			message = changeEventPrefix + name + "\ndata: {}\n\n"
		case <-keepAlive.C:
		}
		if _, err := fmt.Fprint(writer, message); err != nil || controller.Flush() != nil {
			return
		}
	}
}
