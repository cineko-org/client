package browserfactory

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestSessionsOfDifferentPeopleDoNotWaitForEachOther(t *testing.T) {
	t.Parallel()
	var locks sessionLocks
	done := make(chan struct{})
	releaseA, err := locks.acquire(t.Context(), done, "sub-a")
	if err != nil {
		t.Fatal(err)
	}
	releaseB, err := locks.acquire(t.Context(), done, "sub-b")
	if err != nil {
		t.Fatalf("sub-b waited for sub-a's session: %v", err)
	}
	releaseB()
	// The same person's second task waits for the first.
	waiting, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := locks.acquire(waiting, done, "sub-a"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second task of sub-a = %v, want it to wait", err)
	}
	acquired := make(chan func(), 1)
	go func() {
		release, err := locks.acquire(t.Context(), done, "sub-a")
		if err == nil {
			acquired <- release
		}
	}()
	releaseA()
	var held func()
	select {
	case held = <-acquired:
	case <-time.After(5 * time.Second):
		t.Fatal("sub-a's session was not handed on")
	}
	// A task still waiting when the factory closes gives up.
	closed := make(chan error, 1)
	go func() {
		_, err := locks.acquire(context.Background(), done, "sub-a")
		closed <- err
	}()
	close(done)
	if err := <-closed; !errors.Is(err, ErrClosed) {
		t.Fatalf("waiting task after close = %v, want ErrClosed", err)
	}
	held()
	locks.mu.Lock()
	defer locks.mu.Unlock()
	if remaining := len(locks.locks); remaining != 0 {
		t.Fatalf("%d session locks kept after their tasks ended", remaining)
	}
}

func TestEachPersonHasTheirOwnAccountProfile(t *testing.T) {
	t.Parallel()
	first, err := sessionProfilePath("/data/chrome-profile", "sub-a")
	if err != nil {
		t.Fatal(err)
	}
	second, err := sessionProfilePath("/data/chrome-profile", "sub-b")
	if err != nil {
		t.Fatal(err)
	}
	if first == second || filepath.Dir(first) != filepath.Dir(second) {
		t.Fatalf("profiles = %q, %q", first, second)
	}
}
