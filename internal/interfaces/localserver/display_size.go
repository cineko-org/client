package localserver

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// displaySizeCommand changes the size of the X display.
const displaySizeCommand = "xrandr"

// SetDisplaySize sets the virtual display to size, written as "1920x1200".
// Xtigervnc keeps a fixed list of sizes besides the one a viewer last asked
// for, and only those can be set this way. Checked on 2026-12-20 against
// Xtigervnc 1.13.1: 1920x1200 is on the list, and the size the server was
// started with is not once a viewer has changed it.
func SetDisplaySize(ctx context.Context, size string) error {
	if !screenSizePattern.MatchString(size) {
		return fmt.Errorf("display size %q is not a size such as 1920x1200", size)
	}
	// #nosec G204 -- the command is fixed and size has matched the pattern above.
	output, err := exec.CommandContext(ctx, displaySizeCommand, "--size", size).CombinedOutput()
	if err != nil {
		return fmt.Errorf("set display size to %s: %w: %s", size, err, strings.TrimSpace(string(output)))
	}
	return nil
}
