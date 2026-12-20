package localserver

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// displayIdleCommand prints, in milliseconds, how long the X display has
// received no pointer or keyboard input.
const displayIdleCommand = "xprintidle"

// DisplayIdle reports how long the virtual display has gone without input.
// Only a person at the remote view produces such input: Cineko drives the
// booking browser over the DevTools protocol, which the X server never sees.
// Checked on 2026-12-20 against Xtigervnc: a VNC pointer event resets the
// time, and an idle connected viewer does not.
func DisplayIdle(ctx context.Context) (time.Duration, error) {
	output, err := exec.CommandContext(ctx, displayIdleCommand).Output()
	if err != nil {
		return 0, fmt.Errorf("read display idle time: %w", err)
	}
	return parseDisplayIdle(string(output))
}

func parseDisplayIdle(output string) (time.Duration, error) {
	milliseconds, err := strconv.ParseInt(strings.TrimSpace(output), 10, 64)
	if err != nil || milliseconds < 0 {
		return 0, fmt.Errorf("display idle time %q is not a count of milliseconds", strings.TrimSpace(output))
	}
	return time.Duration(milliseconds) * time.Millisecond, nil
}
