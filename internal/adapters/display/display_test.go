package display

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeProcess struct {
	name    string
	display string
	done    chan struct{}
	once    sync.Once
}

func (process *fakeProcess) Wait() error {
	<-process.done
	return nil
}

func (process *fakeProcess) Stop(time.Duration) { process.end() }

func (process *fakeProcess) end() { process.once.Do(func() { close(process.done) }) }

// fakeLauncher records the helpers a display starts.
type fakeLauncher struct {
	mu        sync.Mutex
	processes []*fakeProcess
	port      int
	failStart string
}

func (launcher *fakeLauncher) Start(name string, args []string, environment []string) (Process, error) {
	launcher.mu.Lock()
	defer launcher.mu.Unlock()
	if name == launcher.failStart {
		return nil, errors.New("cannot start " + name)
	}
	display := ""
	for _, entry := range environment {
		if value, found := strings.CutPrefix(entry, "DISPLAY="); found {
			display = value
		}
	}
	if name == "Xtigervnc" {
		display = args[0]
	}
	process := &fakeProcess{name: name, display: display, done: make(chan struct{})}
	launcher.processes = append(launcher.processes, process)
	return process, nil
}

func (*fakeLauncher) WaitX(context.Context, string) error { return nil }

func (*fakeLauncher) WaitTCP(context.Context, string) error { return nil }

func (launcher *fakeLauncher) FreePort() (int, error) {
	launcher.mu.Lock()
	defer launcher.mu.Unlock()
	launcher.port++
	return 20000 + launcher.port, nil
}

// running lists "name@display" of the helpers that have not ended.
func (launcher *fakeLauncher) running() []string {
	launcher.mu.Lock()
	defer launcher.mu.Unlock()
	result := []string{}
	for _, process := range launcher.processes {
		select {
		case <-process.done:
		default:
			result = append(result, process.name+"@"+process.display)
		}
	}
	slices.Sort(result)
	return result
}

func (launcher *fakeLauncher) find(name, display string) *fakeProcess {
	launcher.mu.Lock()
	defer launcher.mu.Unlock()
	for _, process := range launcher.processes {
		select {
		case <-process.done:
			continue
		default:
		}
		if process.name == name && process.display == display {
			return process
		}
	}
	return nil
}

func newTestSupervisor(t *testing.T, launcher *fakeLauncher, idle time.Duration) *Supervisor {
	t.Helper()
	supervisor, err := New(Config{
		Geometry: "1920x1200", NoVNCDir: "/usr/share/novnc", Launcher: launcher, IdleStop: idle,
		SocketDir: t.TempDir(), LockDir: t.TempDir(), MaxDisplays: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(supervisor.Close)
	return supervisor
}

func waitFor(t *testing.T, condition func() bool, what string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !condition(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

func TestEachPersonGetsTheirOwnDisplayOnFirstUse(t *testing.T) {
	t.Parallel()
	launcher := &fakeLauncher{}
	supervisor := newTestSupervisor(t, launcher, time.Hour)
	if running := launcher.running(); len(running) != 0 {
		t.Fatalf("displays started before use: %v", running)
	}
	alice, bob := supervisor.For("sub-a"), supervisor.For("sub-b")
	if supervisor.For("sub-a") != alice {
		t.Fatal("one person got two displays")
	}
	nameA, releaseA, err := alice.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer releaseA()
	viewA, releaseViewA, err := alice.View(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer releaseViewA()
	nameB, releaseB, err := bob.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer releaseB()
	viewB, releaseViewB, err := bob.View(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer releaseViewB()
	if nameA != ":100" || nameB != ":101" || viewA.Host == viewB.Host {
		t.Fatalf("displays = %s %s, views = %s %s", nameA, nameB, viewA, viewB)
	}
	want := []string{"Xtigervnc@:100", "Xtigervnc@:101", "openbox@:100", "openbox@:101", "websockify@:100", "websockify@:101"}
	if running := launcher.running(); !slices.Equal(running, want) {
		t.Fatalf("helpers = %v, want %v", running, want)
	}
	if owners := supervisor.Running(); len(owners) != 2 {
		t.Fatalf("running displays = %v", owners)
	}
	// All numbers taken: a third person waits for one to free up.
	if _, _, err := supervisor.For("sub-c").Acquire(t.Context()); !errors.Is(err, ErrExhausted) {
		t.Fatalf("third display = %v, want ErrExhausted", err)
	}
}

func TestDisplayStopsWhenNothingHasUsedItForAWhile(t *testing.T) {
	t.Parallel()
	launcher := &fakeLauncher{}
	supervisor := newTestSupervisor(t, launcher, 20*time.Millisecond)
	display := supervisor.For("sub-a")
	_, release, err := display.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, releaseView, err := display.View(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	release()
	release()
	time.Sleep(60 * time.Millisecond)
	if display.Name() == "" {
		t.Fatal("the display stopped while the remote view still used it")
	}
	releaseView()
	waitFor(t, func() bool { return display.Name() == "" && len(launcher.running()) == 0 }, "the idle display kept running")
	// It starts again on the next use, on a free number.
	name, release, err := display.Acquire(t.Context())
	if err != nil || name != ":100" {
		t.Fatalf("restart = %q, %v", name, err)
	}
	release()
}

func TestDisplayStartsAgainWhenAHelperDies(t *testing.T) {
	t.Parallel()
	launcher := &fakeLauncher{}
	supervisor := newTestSupervisor(t, launcher, time.Hour)
	display := supervisor.For("sub-a")
	name, release, err := display.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	launcher.find("openbox", name).end()
	waitFor(t, func() bool {
		return launcher.find("openbox", ":100") != nil && len(launcher.running()) == 3
	}, "the display did not start again while in use")
	display.Stop()
	if running := launcher.running(); len(running) != 0 {
		t.Fatalf("helpers after stop = %v", running)
	}
}

func TestDisplayThatDiesUnusedStaysDown(t *testing.T) {
	t.Parallel()
	launcher := &fakeLauncher{}
	supervisor := newTestSupervisor(t, launcher, time.Hour)
	display := supervisor.For("sub-a")
	name, release, err := display.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	release()
	launcher.find("Xtigervnc", name).end()
	waitFor(t, func() bool { return display.Name() == "" }, "the dead display was still reported")
	time.Sleep(restartDelay + 100*time.Millisecond)
	if running := launcher.running(); len(running) != 0 {
		t.Fatalf("an unused display started again: %v", running)
	}
}

func TestFailedStartLeavesNothingRunning(t *testing.T) {
	t.Parallel()
	launcher := &fakeLauncher{failStart: "websockify"}
	supervisor := newTestSupervisor(t, launcher, time.Hour)
	if _, _, err := supervisor.For("sub-a").Acquire(t.Context()); err == nil {
		t.Fatal("a display without its bridge was reported ready")
	}
	if running := launcher.running(); len(running) != 0 {
		t.Fatalf("helpers after a failed start = %v", running)
	}
	launcher.mu.Lock()
	launcher.failStart = ""
	launcher.mu.Unlock()
	name, release, err := supervisor.For("sub-a").Acquire(t.Context())
	if err != nil || name != ":100" {
		t.Fatalf("start after a failed one = %q, %v", name, err)
	}
	release()
}

func TestClosedSupervisorStartsNothing(t *testing.T) {
	t.Parallel()
	launcher := &fakeLauncher{}
	supervisor := newTestSupervisor(t, launcher, time.Hour)
	_, release, err := supervisor.For("sub-a").Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	supervisor.Close()
	if running := launcher.running(); len(running) != 0 {
		t.Fatalf("helpers after close = %v", running)
	}
	if _, _, err := supervisor.For("sub-b").Acquire(t.Context()); !errors.Is(err, ErrClosed) {
		t.Fatalf("acquire after close = %v", err)
	}
	if _, err := New(Config{}); err == nil {
		t.Fatal("a supervisor without geometry was made")
	}
}

func TestOwnerHashHidesTheID(t *testing.T) {
	t.Parallel()
	if hash := ownerHash("sub-a"); strings.Contains(hash, "sub-a") || len(hash) != 12 || hash == ownerHash("sub-b") {
		t.Fatalf("owner hash = %q", hash)
	}
}
