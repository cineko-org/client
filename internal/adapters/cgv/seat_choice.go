package cgv

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	seatPressSettleTimeout = 500 * time.Millisecond
	seatPressPollInterval  = 40 * time.Millisecond
	seatDialogCloseTimeout = 500 * time.Millisecond
)

// seatChoiceState is what CGV's seat map shows between two presses.
type seatChoiceState struct {
	Selected []string `json:"selected"`
	Enabled  []string `json:"enabled"`
	// Dialog is the text of an alert CGV raised, empty when there is none.
	Dialog string `json:"dialog"`
}

// selectBookingSeats makes CGV's seat map show exactly seatLabels as chosen.
//
// CGV does not select one seat per press. While two or more seats are still
// to be chosen, a press selects the seat together with a neighbour, and the
// last seat of an odd party is selected alone. Pressing a chosen seat again
// releases its whole set, and CGV disables seats whose choice would leave a
// single seat stranded, which changes with every press. Which neighbour joins
// depends on that rule, so each press is checked against the seat map and a
// press that brings in a seat outside the request is undone and another seat
// tried. A failure leaves nothing chosen for the next attempt on the page.
func (adapter *Adapter) selectBookingSeats(seatLabels []string) error {
	targets := make([]string, 0, len(seatLabels))
	for _, label := range seatLabels {
		label = strings.ToUpper(strings.TrimSpace(label))
		if label != "" && !slices.Contains(targets, label) {
			targets = append(targets, label)
		}
	}
	if len(targets) == 0 {
		return fmt.Errorf("%w: no seats were requested", ErrUIContractChanged)
	}
	err := adapter.chooseSeats(targets)
	if err != nil {
		adapter.clearSeatChoice()
	}
	return err
}

func (adapter *Adapter) chooseSeats(targets []string) error {
	requested := strings.Join(targets, ",")
	rejected := make(map[string]bool)
	state, err := adapter.readSeatChoice()
	for presses := 0; ; presses++ {
		if err != nil {
			return err
		}
		if state.Dialog != "" {
			adapter.dismissSeatDialog()
			return seatAlertError(requested, state.Dialog)
		}
		stray := firstSeatOutside(state.Selected, targets)
		missing := seatsMissing(targets, state.Selected)
		if stray == "" && len(missing) == 0 {
			return nil
		}
		if presses >= 4*len(targets)+6 {
			return fmt.Errorf("seats %s are %w: CGV shows %d of them chosen after %d presses",
				requested, errNotSelectable, len(targets)-len(missing), presses)
		}
		next := stray
		if next == "" {
			if next = nextSeatToPress(missing, state.Enabled, rejected); next == "" {
				offered := "CGV does not offer " + strings.Join(missing, ",")
				if len(state.Selected) > 0 {
					offered += " with " + strings.Join(state.Selected, ",") + " chosen"
				}
				return fmt.Errorf("seats %s are %w: %s", requested, errNotSelectable, offered)
			}
		}
		var after seatChoiceState
		after, err = adapter.pressSeat(next, state)
		if stray == "" {
			if slices.Equal(after.Selected, state.Selected) || firstSeatOutside(after.Selected, targets) != "" {
				rejected[next] = true
			} else {
				clear(rejected)
			}
		}
		state = after
	}
}

// pressSeat presses one seat and returns the seat map once it has changed.
// An unchanged map after seatPressSettleTimeout means CGV ignored the press.
func (adapter *Adapter) pressSeat(label string, before seatChoiceState) (seatChoiceState, error) {
	clicked, err := adapter.clickSeat(label)
	if err != nil || !clicked {
		return before, err
	}
	deadline := time.Now().Add(seatPressSettleTimeout)
	for {
		state, err := adapter.readSeatChoice()
		if err != nil {
			return before, err
		}
		if state.Dialog != "" || !slices.Equal(state.Selected, before.Selected) || !time.Now().Before(deadline) {
			return state, nil
		}
		if err := adapter.wait(seatPressPollInterval); err != nil {
			return before, err
		}
	}
}

// clearSeatChoice closes an alert and releases every chosen seat, and reports
// whether the page shows neither afterwards. The alert goes first and also
// when no seat is chosen: CGV clears the choice itself when it refuses a hold,
// and an alert left open would be read as the answer to the next seats.
func (adapter *Adapter) clearSeatChoice() bool {
	state, err := adapter.readSeatChoice()
	for presses := 0; err == nil && presses < 8; presses++ {
		if state.Dialog != "" {
			adapter.dismissSeatDialog()
			if state, err = adapter.readSeatChoice(); err != nil || state.Dialog != "" {
				return false
			}
		}
		if len(state.Selected) == 0 {
			return true
		}
		state, err = adapter.pressSeat(state.Selected[0], state)
	}
	return false
}

func (adapter *Adapter) readSeatChoice() (seatChoiceState, error) {
	const expression = `(() => {` + seatControlsScript + visibleDialogScript + `
		const controls = seatControls();
		const dialog = visibleDialog();
		return {
			selected: controls.filter(control => control.selected).map(control => control.label).sort(),
			enabled: controls.filter(control => !control.disabled).map(control => control.label),
			dialog: dialog ? normalize(dialog.innerText || dialog.textContent).slice(0, 300) : ''
		};
	})()`
	var state seatChoiceState
	if err := adapter.evaluate(expression, &state); err != nil {
		return seatChoiceState{}, fmt.Errorf("read CGV seat choice: %w", err)
	}
	return state, nil
}

// visibleDialogScript declares visibleDialog(), the topmost alert on the
// page. The seat map itself sits in a dialog that stays hidden while the
// automation works, so only a rendered dialog counts.
const visibleDialogScript = `
	const visibleDialog = () => {
		const shown = element => {
			const style = getComputedStyle(element);
			if (style.display === 'none' || style.visibility === 'hidden' || Number(style.opacity) === 0) return false;
			const rect = element.getBoundingClientRect();
			return rect.width > 0 && rect.height > 0;
		};
		const dialogs = window.__cinekoQueryAll('[role="dialog"],[aria-modal="true"],dialog').filter(shown);
		return dialogs.length ? dialogs[dialogs.length - 1] : null;
	};
`

// seatDialogText returns the text of the alert CGV is showing, or "".
func (adapter *Adapter) seatDialogText() string {
	state, err := adapter.readSeatChoice()
	if err != nil {
		return ""
	}
	return state.Dialog
}

// seatAlertText returns the text of an alert that waits for "확인", or "".
// The overlay CGV shows while it works has no such button.
func (adapter *Adapter) seatAlertText() string {
	const expression = `(() => {
		const normalize = value => (value || '').replace(/\s+/g, ' ').trim();` + visibleDialogScript + `
		const dialog = visibleDialog();
		const waits = dialog && window.__cinekoQueryAll('button', dialog)
			.some(button => normalize(button.innerText || button.textContent) === '확인');
		return waits ? normalize(dialog.innerText || dialog.textContent).slice(0, 300) : '';
	})()`
	var text string
	if err := adapter.evaluate(expression, &text); err != nil {
		return ""
	}
	return text
}

// dismissSeatDialog closes the alert so it does not cover the next attempt. It
// returns once the alert is gone or did not go within its time.
func (adapter *Adapter) dismissSeatDialog() {
	const expression = `(() => {
		const normalize = value => (value || '').replace(/\s+/g, ' ').trim();` + visibleDialogScript + `
		const dialog = visibleDialog();
		if (!dialog) return '';
		const buttons = window.__cinekoQueryAll('button', dialog).filter(button => !button.disabled);
		for (const label of ['확인', '닫기', '취소']) {
			const button = buttons.find(candidate => normalize(candidate.innerText || candidate.textContent) === label);
			if (button) {
				const text = normalize(dialog.innerText || dialog.textContent).slice(0, 300);
				button.click();
				return text;
			}
		}
		return '';
	})()`
	var closed string
	if adapter.evaluate(expression, &closed) != nil || closed == "" {
		return
	}
	// The button is pressed once only: CGV can reload the seats on it.
	deadline := time.Now().Add(seatDialogCloseTimeout)
	for time.Now().Before(deadline) && adapter.seatDialogText() == closed {
		if adapter.wait(seatPressPollInterval) != nil {
			return
		}
	}
}

func firstSeatOutside(selected, targets []string) string {
	for _, label := range selected {
		if !slices.Contains(targets, label) {
			return label
		}
	}
	return ""
}

func seatsMissing(targets, selected []string) []string {
	var missing []string
	for _, label := range targets {
		if !slices.Contains(selected, label) {
			missing = append(missing, label)
		}
	}
	return missing
}

// nextSeatToPress picks the seat to press among those still missing. The ends
// of the requested run come first: a press there can only pull in a seat
// outside the run on one side.
func nextSeatToPress(missing, enabled []string, rejected map[string]bool) string {
	order := make([]string, 0, len(missing))
	if len(missing) > 0 {
		order = append(order, missing[0])
	}
	if len(missing) > 1 {
		order = append(order, missing[len(missing)-1])
		order = append(order, missing[1:len(missing)-1]...)
	}
	for _, label := range order {
		if !rejected[label] && slices.Contains(enabled, label) {
			return label
		}
	}
	return ""
}
