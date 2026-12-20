package browserfactory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/adapters/cgv"
	"github.com/cineko-org/client/internal/adapters/egress"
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

func TestLegacyProfileMovesToTheNamedPersonOnce(t *testing.T) {
	t.Parallel()
	manager, err := egress.New(egress.Config{})
	if err != nil {
		t.Fatal(err)
	}
	config := cgv.DefaultBrowserConfig()
	config.ProfileDir = filepath.Join(t.TempDir(), "chrome-profile")
	factory, err := New(config, manager)
	if err != nil {
		t.Fatal(err)
	}
	defer factory.Close()
	if moved, err := factory.MigrateSessionProfile("local", "sub-a"); err != nil || moved {
		t.Fatalf("migration without a legacy profile = %t, %v", moved, err)
	}
	legacy, err := sessionProfilePath(config.ProfileDir, "local")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sessionStatePath(legacy), []byte(`{"cookies":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	moved, err := factory.MigrateSessionProfile("local", "sub-a")
	if err != nil || !moved {
		t.Fatalf("migration = %t, %v", moved, err)
	}
	target, err := sessionProfilePath(config.ProfileDir, "sub-a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sessionStatePath(target)); err != nil {
		t.Fatalf("the person's profile has no saved session: %v", err)
	}
	if moved, err := factory.MigrateSessionProfile("local", "sub-a"); err != nil || moved {
		t.Fatalf("second migration = %t, %v", moved, err)
	}
	// A person who already has a profile keeps it.
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if moved, err := factory.MigrateSessionProfile("local", "sub-a"); err != nil || moved {
		t.Fatalf("migration over an existing profile = %t, %v", moved, err)
	}
	if _, err := factory.MigrateSessionProfile("", "sub-a"); err == nil {
		t.Fatal("a migration without a source key was accepted")
	}
	if _, err := factory.MigrateSessionProfile("local", " "); err == nil {
		t.Fatal("a migration without a target key was accepted")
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
