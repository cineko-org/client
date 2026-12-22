package cgv

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// slowWindow is a Chrome window whose window manager restores it some reads
// after Chrome accepted the request.
type slowWindow struct {
	playwright.CDPSession
	readsLeft int
	err       error
	sent      []string
}

func (window *slowWindow) Send(method string, params map[string]any) (any, error) {
	if window.err != nil {
		return nil, window.err
	}
	state := "minimized"
	if method == "Browser.getWindowBounds" {
		if window.readsLeft--; window.readsLeft < 0 {
			state = "normal"
		}
		return map[string]any{"bounds": map[string]any{"windowState": state}}, nil
	}
	bounds, _ := params["bounds"].(map[string]any)
	requested, _ := bounds["windowState"].(string)
	window.sent = append(window.sent, requested)
	return map[string]any{}, nil
}

func TestTheWindowIsNormalBeforeItIsMaximized(t *testing.T) {
	t.Parallel()
	window := &slowWindow{readsLeft: 3}
	adapter := &Adapter{ctx: t.Context(), identitySession: window}
	if err := adapter.restoreNormalWindow(1); err != nil || window.readsLeft >= 0 {
		t.Fatalf("restoreNormalWindow() = %v with %d reads left, want to end on the normal state", err, window.readsLeft)
	}
	if !slices.Equal(window.sent, []string{"normal", "normal", "normal", "normal"}) {
		t.Fatalf("states asked for = %v, want only the normal one", window.sent)
	}

	stuck := &slowWindow{readsLeft: 1000}
	adapter.identitySession = stuck
	started := time.Now()
	if err := adapter.restoreNormalWindow(1); err != nil || time.Since(started) > 2*windowRestoreTimeout {
		t.Fatalf("restoreNormalWindow() = %v after %s, want to give up in time", err, time.Since(started))
	}

	failure := errors.New("no such window")
	adapter.identitySession = &slowWindow{err: failure}
	if err := adapter.restoreNormalWindow(1); !errors.Is(err, failure) {
		t.Fatalf("restoreNormalWindow() = %v, want %v", err, failure)
	}
}
