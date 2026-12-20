//go:build windows

package display

import (
	"os"
	"syscall"
)

func processGroup() *syscall.SysProcAttr { return nil }

func signalGroup(pid int, _ syscall.Signal) {
	if process, err := os.FindProcess(pid); err == nil {
		_ = process.Kill()
	}
}
