package cgv

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cineko-org/client/internal/logging"
	"github.com/mxschmitt/playwright-go"
)

const (
	uiEvidenceButtonLimit     = 60
	uiEvidenceLabelLength     = 28
	uiEvidenceTextLength      = 500
	uiEvidenceScreenshotLimit = 4000 // milliseconds
	// A failure that repeats every round is recorded once per interval, and
	// only the newest screenshots are kept, so evidence cannot fill the disk.
	uiEvidenceRepeatInterval = 5 * time.Minute
	uiEvidenceScreenshotKeep = 40
	uiEvidenceCauseKeyLength = 80
)

var uiEvidenceLog = struct {
	sync.Mutex
	recorded map[string]time.Time
}{recorded: make(map[string]time.Time)}

// uiEvidenceDue reports whether this failure has not been recorded recently.
func uiEvidenceDue(operation string, cause error, now time.Time) bool {
	key := cause.Error()
	if len(key) > uiEvidenceCauseKeyLength {
		key = key[:uiEvidenceCauseKeyLength]
	}
	key = operation + "\x00" + key
	uiEvidenceLog.Lock()
	defer uiEvidenceLog.Unlock()
	if last, seen := uiEvidenceLog.recorded[key]; seen && now.Sub(last) < uiEvidenceRepeatInterval {
		return false
	}
	uiEvidenceLog.recorded[key] = now
	return true
}

// uiEvidence is what the page showed when a step did not find what it
// expected. "CGV UI contract changed" alone cannot tell a changed page from a
// popup, a login wall or a page that never rendered.
type uiEvidence struct {
	URL        string   `json:"url"`
	Title      string   `json:"title"`
	Viewport   string   `json:"viewport"`
	Visibility string   `json:"visibility"`
	Buttons    []string `json:"buttons"`
	Disabled   []string `json:"disabled"`
	Seats      int      `json:"seats"`
	Text       string   `json:"text"`
}

// recordUIEvidence logs the page state behind a UI-contract failure. The
// caller holds the adapter lock, so the page is still the one that failed.
// Evidence is best effort: a failure here never replaces the original error.
func (adapter *Adapter) recordUIEvidence(ctx context.Context, operation string, cause error) {
	if !errors.Is(cause, ErrUIContractChanged) {
		return
	}
	adapter.recordFailureEvidence(ctx, operation, cause)
}

// recordFailureEvidence records the page for any failure. Booking steps use
// it directly: a seat that cannot be clicked is not a contract error, but the
// page is the only thing that tells a lost seat from a changed seat map.
func (adapter *Adapter) recordFailureEvidence(ctx context.Context, operation string, cause error) {
	if cause == nil || adapter.page == nil ||
		errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) ||
		!uiEvidenceDue(operation, cause, time.Now()) {
		return
	}
	evidence, err := adapter.readUIEvidence()
	if err != nil {
		logging.Info(ctx, "cgv.ui_contract.evidence",
			"event", "cgv.ui_contract.evidence", "scenario", "seat_selection", "operation", operation,
			"outcome", "unavailable", "cause", cause.Error(), "evidence_error", err.Error())
		return
	}
	logging.Info(ctx, "cgv.ui_contract.evidence",
		"event", "cgv.ui_contract.evidence", "scenario", "seat_selection", "operation", operation,
		"outcome", "recorded", "cause", cause.Error(),
		"page_url", evidence.URL, "page_title", evidence.Title,
		"viewport", evidence.Viewport, "visibility", evidence.Visibility,
		"buttons", strings.Join(evidence.Buttons, " | "), "disabled_buttons", strings.Join(evidence.Disabled, " | "),
		"seat_buttons", evidence.Seats,
		"text", evidence.Text, "screenshot", adapter.evidenceScreenshot(operation))
}

// readUIEvidence reads what the page shows now.
func (adapter *Adapter) readUIEvidence() (uiEvidence, error) {
	var evidence uiEvidence
	expression := fmt.Sprintf(`(() => {
		const queryAll = window.__cinekoQueryAll || ((selector, root = document) => Array.from(root.querySelectorAll(selector)));
		const normalize = value => (value || '').replace(/\s+/g, ' ').trim();
		// Seat buttons are counted, not listed: several hundred of them would
		// push every other control out of the list. "~" marks a button the
		// page keeps hidden.
		const seat = /^[A-Z]\s?\d{1,2}$/i;
		const named = queryAll('button')
			.map(button => ({button, label: normalize(button.innerText || button.textContent)}))
			.filter(item => item.label);
		const seats = named.filter(item => seat.test(item.label)).length;
		const labels = disabled => named
			.filter(item => !seat.test(item.label) && Boolean(item.button.disabled) === disabled)
			.map(item => (getComputedStyle(item.button).visibility === 'hidden' ? '~' : '') + item.label.slice(0, %d))
			.slice(0, %d);
		return {
			url: location.href, title: document.title,
			viewport: innerWidth + 'x' + innerHeight, visibility: document.visibilityState,
			buttons: labels(false), disabled: labels(true), seats,
			text: normalize(document.body ? document.body.innerText : '').slice(0, %d),
		};
	})()`, uiEvidenceLabelLength, uiEvidenceButtonLimit, uiEvidenceTextLength)
	err := adapter.evaluate(expression, &evidence)
	return evidence, err
}

var seatPageControlsLogged sync.Once

// logSeatPageControlsOnce records, once per run, which controls CGV offers
// on a seat page that opened correctly. The steps after seat selection rely
// on these controls and only run when seats are found, so this is the one
// routine look at them between bookings.
func (adapter *Adapter) logSeatPageControlsOnce(ctx context.Context) {
	seatPageControlsLogged.Do(func() {
		evidence, err := adapter.readUIEvidence()
		if err != nil {
			return
		}
		logging.Info(ctx, "cgv.seat_page.controls",
			"event", "cgv.seat_page.controls", "scenario", "seat_selection", "operation", "open_seat_selection",
			"outcome", "recorded", "page_url", evidence.URL, "viewport", evidence.Viewport,
			"buttons", strings.Join(evidence.Buttons, " | "), "disabled_buttons", strings.Join(evidence.Disabled, " | "),
			"seat_buttons", evidence.Seats)
	})
}

// evidenceScreenshot returns the saved file, or why there is none. A hidden
// window may never paint, so the capture gives up quickly.
func (adapter *Adapter) evidenceScreenshot(operation string) string {
	if adapter.artifactsDir == "" {
		return "skipped: no artifacts directory"
	}
	image, err := adapter.page.Screenshot(playwright.PageScreenshotOptions{
		Type: playwright.ScreenshotTypePng, Timeout: playwright.Float(uiEvidenceScreenshotLimit),
	})
	if err != nil {
		return "failed: " + err.Error()
	}
	directory := filepath.Join(adapter.artifactsDir, "ui-evidence")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "failed: " + err.Error()
	}
	path := filepath.Join(directory, fmt.Sprintf("%s-%s.png", time.Now().Format("20060102T150405.000"), operation))
	if err := os.WriteFile(path, image, 0o600); err != nil {
		return "failed: " + err.Error()
	}
	pruneEvidenceScreenshots(directory, uiEvidenceScreenshotKeep)
	return path
}

// pruneEvidenceScreenshots keeps the newest files. Their names start with a
// timestamp, so name order is age order.
func pruneEvidenceScreenshots(directory string, keep int) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".png") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	for index := 0; index < len(names)-keep; index++ {
		_ = os.Remove(filepath.Join(directory, names[index]))
	}
}
