package cgv

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cineko-org/client/internal/logging"
)

// When many people use CGV at once, it holds a page back behind a screen that
// reads "동시 접속량이 많아 대기중입니다" with the number of people ahead, and
// goes on by itself when the page's turn comes. It does so when the cinema
// page opens and when a showtime is pressed there, but not when the seat page
// changes to another showtime of its day. Loading the page again gives up the
// place in the line, so the only thing to do is to wait.
const (
	siteQueuePollInterval = 200 * time.Millisecond
	// siteQueueLimit ends a wait in a line that does not move.
	siteQueueLimit = 30 * time.Minute
)

// ErrSiteQueueTooLong reports that CGV's line did not end within siteQueueLimit.
var ErrSiteQueueTooLong = errors.New("CGV kept the page in its waiting line")

// siteQueueVisible is the element CGV's waiting line (NetFunnel) draws its
// screen in. It keeps the element, hidden, once the turn has come.
const siteQueueVisible = `(() => {
	const screen = document.getElementById('NetFunnel_Loading_Popup');
	if (!screen) return false;
	const style = getComputedStyle(screen);
	return style.display !== 'none' && style.visibility !== 'hidden';
})()`

type siteQueueState struct {
	Visible bool   `json:"visible"`
	Ahead   string `json:"ahead"`
	Wait    string `json:"wait"`
}

func (adapter *Adapter) readSiteQueue() (siteQueueState, error) {
	const expression = `(() => {
		const text = id => (document.getElementById(id)?.innerText || '').replace(/\s+/g, ' ').trim();
		return {visible: ` + siteQueueVisible + `, ahead: text('NetFunnel_Loading_Popup_Count'), wait: text('NetFunnel_timer')};
	})()`
	var state siteQueueState
	if err := adapter.evaluate(expression, &state); err != nil {
		return siteQueueState{}, fmt.Errorf("inspect CGV's waiting line: %w", err)
	}
	return state, nil
}

type siteQueueNoticeKey struct{}

// WithSiteQueueNotice calls entered when the page has to wait in CGV's line,
// so that work which need not wait can go on. It can be called more than once.
func WithSiteQueueNotice(ctx context.Context, entered func()) context.Context {
	return context.WithValue(ctx, siteQueueNoticeKey{}, entered)
}

// NoteSiteQueue tells whoever asked through WithSiteQueueNotice.
func NoteSiteQueue(ctx context.Context) {
	if entered, ok := ctx.Value(siteQueueNoticeKey{}).(func()); ok {
		entered()
	}
}

// awaitSiteQueue waits until CGV lets the page through. It reports false when
// the page is in no line.
func (adapter *Adapter) awaitSiteQueue(ctx context.Context) (bool, error) {
	state, err := adapter.readSiteQueue()
	if err != nil || !state.Visible {
		return false, err
	}
	started := time.Now()
	logging.Info(ctx, "cgv.site_queue.entered", "event", "cgv.site_queue.entered", "scenario", "seat_selection",
		"operation", "wait_in_line", "outcome", "waiting", "people_ahead", state.Ahead, "expected_wait", state.Wait)
	NoteSiteQueue(ctx)
	for state.Visible {
		if time.Since(started) >= siteQueueLimit {
			return true, fmt.Errorf("%w for %s", ErrSiteQueueTooLong, siteQueueLimit)
		}
		if err := errors.Join(ctx.Err(), adapter.wait(siteQueuePollInterval)); err != nil {
			return true, err
		}
		if state, err = adapter.readSiteQueue(); err != nil {
			return true, err
		}
	}
	logging.Info(ctx, "cgv.site_queue.passed", "event", "cgv.site_queue.passed", "scenario", "seat_selection",
		"operation", "wait_in_line", "outcome", "succeeded", "waited_ms", time.Since(started).Milliseconds())
	return true, nil
}

// throughSiteQueue does one step on the page, and does it again when it failed
// because CGV put the page in its line meanwhile. The step must be one that
// can be repeated on the same page.
func (adapter *Adapter) throughSiteQueue(ctx context.Context, step func() error) error {
	for {
		if _, err := adapter.awaitSiteQueue(ctx); err != nil {
			return err
		}
		err := step()
		if err == nil {
			return nil
		}
		queued, queueErr := adapter.awaitSiteQueue(ctx)
		if queueErr != nil {
			return queueErr
		}
		if !queued {
			return err
		}
	}
}
