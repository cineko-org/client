package localserver

import (
	"context"
	"strings"
	"sync"
	"time"
)

// displayIdleTimeout bounds one reading of the display's idle time.
const displayIdleTimeout = 2 * time.Second

// browserViewSocket is the noVNC WebSocket path under browserViewPrefix. It
// stays open for as long as a person has the booking browser on screen.
const browserViewSocket = "/websockify"

// fittingViewerQuery marks the socket of a viewer that sizes the display to
// its own screen. The view page asks for it on a phone only.
const fittingViewerQuery = "fit"

// Viewers records when the remote view of the booking browser is open. The
// payment flow uses it to tell a seat hold somebody is paying for from one
// nobody has looked at.
type Viewers struct {
	mu      sync.Mutex
	open    int
	fitting int
	changed time.Time
	now     func() time.Time
	idle    func(context.Context) (time.Duration, error)
	// fittingLeft runs when no viewer that sizes the display is left.
	fittingLeft func()
}

// NewViewers returns a record with no viewer. The idle function reports how
// long the booking browser's display has received no input.
func NewViewers(idle func(context.Context) (time.Duration, error)) *Viewers {
	return &Viewers{now: time.Now, idle: idle}
}

// WhenFittingViewersLeft sets what runs each time the last viewer that sized
// the display to its screen disconnects, even while other viewers stay. It
// has finished before the next viewer is connected, so a viewer that arrives
// at the same moment finds the display as run left it.
func (viewers *Viewers) WhenFittingViewersLeft(run func()) {
	viewers.mu.Lock()
	viewers.fittingLeft = run
	viewers.mu.Unlock()
}

// UsedSince reports whether a person has used the remote view from since on:
// the view was open and the display received input. A view that is merely
// left open in a browser tab does not count. When the idle time cannot be
// read, an open view counts as used, so that a payment in progress is never
// mistaken for an abandoned one.
func (viewers *Viewers) UsedSince(since time.Time) bool {
	if !viewers.SeenSince(since) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), displayIdleTimeout)
	defer cancel()
	idle, err := viewers.idle(ctx)
	if err != nil {
		return true
	}
	return !viewers.now().Add(-idle).Before(since)
}

// SeenSince reports whether the view was open at any moment from since on.
func (viewers *Viewers) SeenSince(since time.Time) bool {
	viewers.mu.Lock()
	defer viewers.mu.Unlock()
	return viewers.open > 0 || !viewers.changed.Before(since)
}

func (viewers *Viewers) enter(fits bool) {
	viewers.mu.Lock()
	viewers.open++
	if fits {
		viewers.fitting++
	}
	viewers.changed = viewers.now()
	viewers.mu.Unlock()
}

func (viewers *Viewers) leave(fits bool) {
	viewers.mu.Lock()
	defer viewers.mu.Unlock()
	viewers.open--
	viewers.changed = viewers.now()
	if !fits {
		return
	}
	viewers.fitting--
	if viewers.fitting == 0 && viewers.fittingLeft != nil {
		viewers.fittingLeft()
	}
}

func isBrowserViewSocket(path string) bool {
	return strings.HasSuffix(path, browserViewSocket)
}
