package localserver

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// displayIdleCommand prints, in milliseconds, how long the X display has
// received no pointer or keyboard input.
const displayIdleCommand = "xprintidle"

// displayNamePattern matches a local X display name such as ":101".
var displayNamePattern = regexp.MustCompile(`^:[0-9]{1,4}$`)

// DisplayIdle reports how long the virtual X display named display, as
// ":101", has gone without input.
// Only a person at the remote view produces such input: Cineko drives the
// booking browser over the DevTools protocol, which the X server never sees.
// Checked on 2026-12-20 against Xtigervnc: a VNC pointer event resets the
// time, and an idle connected viewer does not.
func DisplayIdle(ctx context.Context, display string) (time.Duration, error) {
	if !displayNamePattern.MatchString(display) {
		return 0, fmt.Errorf("display %q is not an X display name", display)
	}
	command := exec.CommandContext(ctx, displayIdleCommand)
	command.Env = append(os.Environ(), "DISPLAY="+display)
	output, err := command.Output()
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
