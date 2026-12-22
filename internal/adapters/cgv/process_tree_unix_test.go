//go:build !windows

package cgv

import (
	"context"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestKillProcessTreeLeavesRootReapToProcessOwner(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "sh", "-c", "sleep 30") // #nosec G204 -- fixed test command.
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	if err := killProcessTree(command.Process.Pid); err != nil {
		t.Fatalf("killProcessTree() error = %v", err)
	}
	if err := command.Wait(); err == nil {
		t.Fatal("command.Wait() unexpectedly succeeded after the root was killed")
	}
}

// The booking pool kills a browser that does not close in time. Nothing that
// still waits for its answers may be left behind.
func TestAHungBrowserLetsGoOnceItIsKilled(t *testing.T) {
	root, tab := paymentBrowser(t)
	if err := syscall.Kill(root.ProcessPID(), syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	finished := make(chan string, 3)
	go func() { _ = root.WaitProcess(); finished <- "wait" }()
	go func() { _ = root.CloseWithError(); finished <- "browser" }()
	go func() { _ = tab.CloseWithError(); finished <- "tab" }()
	time.Sleep(200 * time.Millisecond)
	if err := root.KillProcessTree(); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		select {
		case what := <-finished:
			t.Log("finished:", what)
		case <-time.After(5 * time.Second):
			t.Fatal("something still waits for the killed browser")
		}
	}
}
