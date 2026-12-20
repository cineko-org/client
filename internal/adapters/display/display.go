// Package display runs one virtual X display per signed-in person: an X
// server that speaks VNC, a window manager, and a WebSocket bridge that
// serves noVNC. A person's booking browsers open on their display, and the
// remote view shows only that display. Displays start on first use and stop
// when nothing has used them for a while.
package display

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/cineko-org/client/internal/logging"
)

// ErrClosed means the supervisor is shutting down.
var ErrClosed = errors.New("display supervisor is closed")

// ErrExhausted means every display number is in use.
var ErrExhausted = errors.New("no virtual display is free")

const (
	defaultFirstNumber = 100
	defaultMaxDisplays = 32
	defaultIdleStop    = 2 * time.Minute
	defaultReadyWait   = 10 * time.Second
	stopGrace          = 3 * time.Second
	restartDelay       = time.Second
	// restartBudget bounds how often a display that keeps dying is started
	// again within restartWindow.
	restartBudget = 5
	restartWindow = time.Minute
)

// Config describes the displays the supervisor runs.
type Config struct {
	// Geometry is the size each display starts with, as "1920x1200".
	Geometry string
	// NoVNCDir is the directory websockify serves the noVNC page from.
	NoVNCDir string
	// FirstNumber is the lowest X display number used. Zero means 100.
	FirstNumber int
	// MaxDisplays bounds how many displays run at once. Zero means 32.
	MaxDisplays int
	// IdleStop is how long a display without users keeps running. Zero
	// means two minutes.
	IdleStop time.Duration
	// SocketDir holds the X server sockets. Empty means /tmp/.X11-unix.
	SocketDir string
	// LockDir holds the X server lock files. Empty means /tmp.
	LockDir string
	// Launcher starts the processes. Nil starts real ones.
	Launcher Launcher
	// ReadyWait bounds how long one start may take. Zero means ten seconds.
	ReadyWait time.Duration
}

// Process is one running helper of a display.
type Process interface {
	// Wait returns when the process has ended.
	Wait() error
	// Stop ends the process, forcibly after grace.
	Stop(grace time.Duration)
}

// Launcher starts the helpers of a display.
type Launcher interface {
	// Start runs name with args and the extra environment entries.
	Start(name string, args []string, environment []string) (Process, error)
	// WaitX returns when the X server of display number is accepting
	// clients.
	WaitX(ctx context.Context, socket string) error
	// WaitTCP returns when address accepts connections.
	WaitTCP(ctx context.Context, address string) error
	// FreePort returns a loopback TCP port nobody listens on.
	FreePort() (int, error)
}

// Supervisor owns the displays of every person.
type Supervisor struct {
	config Config
	// background outlives the request that first needed a display: the
	// display keeps running, and is restarted, after that request ends.
	background context.Context

	mu       sync.Mutex
	closed   bool
	displays map[string]*Display
	numbers  map[int]bool
}

// New prepares a supervisor. It starts no display.
func New(config Config) (*Supervisor, error) {
	if config.Geometry == "" || config.NoVNCDir == "" {
		return nil, errors.New("virtual displays need a geometry and the noVNC directory")
	}
	if config.FirstNumber <= 0 {
		config.FirstNumber = defaultFirstNumber
	}
	if config.MaxDisplays <= 0 {
		config.MaxDisplays = defaultMaxDisplays
	}
	if config.IdleStop <= 0 {
		config.IdleStop = defaultIdleStop
	}
	if config.SocketDir == "" {
		config.SocketDir = "/tmp/.X11-unix"
	}
	if config.LockDir == "" {
		config.LockDir = "/tmp"
	}
	if config.ReadyWait <= 0 {
		config.ReadyWait = defaultReadyWait
	}
	if config.Launcher == nil {
		config.Launcher = osLauncher{}
	}
	supervisor := &Supervisor{config: config, background: context.Background(), displays: make(map[string]*Display), numbers: make(map[int]bool)}
	// No display of this process runs yet, so whatever lock or socket is
	// there was left by a container that was killed, and would make the X
	// server refuse to start.
	for number := config.FirstNumber; number < config.FirstNumber+config.MaxDisplays; number++ {
		_ = os.Remove(supervisor.lockPath(number))
		_ = os.Remove(supervisor.socketPath(number))
	}
	return supervisor, nil
}

// Geometry is the size displays start with.
func (supervisor *Supervisor) Geometry() string { return supervisor.config.Geometry }

// For returns owner's display, which has not necessarily started.
func (supervisor *Supervisor) For(owner string) *Display {
	supervisor.mu.Lock()
	defer supervisor.mu.Unlock()
	display := supervisor.displays[owner]
	if display == nil {
		display = &Display{supervisor: supervisor, owner: owner}
		supervisor.displays[owner] = display
	}
	return display
}

// Running lists the owners whose display is up.
func (supervisor *Supervisor) Running() []string {
	supervisor.mu.Lock()
	displays := make([]*Display, 0, len(supervisor.displays))
	for _, display := range supervisor.displays {
		displays = append(displays, display)
	}
	supervisor.mu.Unlock()
	owners := make([]string, 0, len(displays))
	for _, display := range displays {
		if display.Name() != "" {
			owners = append(owners, display.owner)
		}
	}
	return owners
}

// Close stops every display.
func (supervisor *Supervisor) Close() {
	supervisor.mu.Lock()
	supervisor.closed = true
	displays := make([]*Display, 0, len(supervisor.displays))
	for _, display := range supervisor.displays {
		displays = append(displays, display)
	}
	supervisor.mu.Unlock()
	for _, display := range displays {
		display.Stop()
	}
}

func (supervisor *Supervisor) reserveNumber() (int, error) {
	supervisor.mu.Lock()
	defer supervisor.mu.Unlock()
	if supervisor.closed {
		return 0, ErrClosed
	}
	for number := supervisor.config.FirstNumber; number < supervisor.config.FirstNumber+supervisor.config.MaxDisplays; number++ {
		if !supervisor.numbers[number] {
			supervisor.numbers[number] = true
			return number, nil
		}
	}
	return 0, ErrExhausted
}

func (supervisor *Supervisor) releaseNumber(number int) {
	_ = os.Remove(supervisor.lockPath(number))
	_ = os.Remove(supervisor.socketPath(number))
	supervisor.mu.Lock()
	delete(supervisor.numbers, number)
	supervisor.mu.Unlock()
}

func (supervisor *Supervisor) lockPath(number int) string {
	return filepath.Join(supervisor.config.LockDir, fmt.Sprintf(".X%d-lock", number))
}

func (supervisor *Supervisor) socketPath(number int) string {
	return filepath.Join(supervisor.config.SocketDir, fmt.Sprintf("X%d", number))
}

// Display is one person's virtual screen and its remote view.
type Display struct {
	supervisor *Supervisor
	owner      string

	// startMu serializes starting and stopping.
	startMu sync.Mutex

	mu       sync.Mutex
	leases   int
	idle     *time.Timer
	running  *instance
	restarts []time.Time
}

type instance struct {
	number    int
	name      string
	view      *url.URL
	processes []Process
	stopping  bool
	done      chan struct{}
}

// Name is the X display name while the display runs, else "".
func (display *Display) Name() string {
	display.mu.Lock()
	defer display.mu.Unlock()
	if display.running == nil {
		return ""
	}
	return display.running.name
}

// Acquire starts the display when needed and keeps it up until release
// runs. It returns the X display name, as ":101".
func (display *Display) Acquire(ctx context.Context) (string, func(), error) {
	current, release, err := display.acquire(ctx)
	if err != nil {
		return "", nil, err
	}
	return current.name, release, nil
}

// View starts the display when needed and returns the address of its
// noVNC bridge. The display stays up until release runs.
func (display *Display) View(ctx context.Context) (*url.URL, func(), error) {
	current, release, err := display.acquire(ctx)
	if err != nil {
		return nil, nil, err
	}
	view := *current.view
	return &view, release, nil
}

func (display *Display) acquire(ctx context.Context) (*instance, func(), error) {
	display.mu.Lock()
	display.leases++
	if display.idle != nil {
		display.idle.Stop()
		display.idle = nil
	}
	display.mu.Unlock()
	current, err := display.ensureRunning(ctx)
	if err != nil {
		display.releaseLease()
		return nil, nil, err
	}
	var once sync.Once
	return current, func() { once.Do(display.releaseLease) }, nil
}

func (display *Display) releaseLease() {
	display.mu.Lock()
	defer display.mu.Unlock()
	display.leases--
	if display.leases > 0 || display.running == nil {
		return
	}
	if display.idle != nil {
		display.idle.Stop()
	}
	display.idle = time.AfterFunc(display.supervisor.config.IdleStop, display.stopIfIdle)
}

func (display *Display) stopIfIdle() {
	display.mu.Lock()
	idle := display.leases == 0
	display.idle = nil
	display.mu.Unlock()
	if idle {
		display.stop("idle")
	}
}

// Stop ends the display whatever uses it.
func (display *Display) Stop() {
	display.mu.Lock()
	if display.idle != nil {
		display.idle.Stop()
		display.idle = nil
	}
	display.mu.Unlock()
	display.stop("stopped")
}

func (display *Display) ensureRunning(ctx context.Context) (*instance, error) {
	display.startMu.Lock()
	defer display.startMu.Unlock()
	display.mu.Lock()
	current := display.running
	display.mu.Unlock()
	if current != nil {
		return current, nil
	}
	started, err := display.start(ctx)
	if err != nil {
		return nil, err
	}
	display.mu.Lock()
	display.running = started
	display.mu.Unlock()
	go display.supervise(display.supervisor.background, started)
	return started, nil
}

func (display *Display) start(ctx context.Context) (*instance, error) {
	config := display.supervisor.config
	number, err := display.supervisor.reserveNumber()
	if err != nil {
		return nil, err
	}
	current := &instance{number: number, name: ":" + strconv.Itoa(number), done: make(chan struct{})}
	succeeded := false
	defer func() {
		if !succeeded {
			stopProcesses(current.processes)
			display.supervisor.releaseNumber(number)
		}
	}()
	startContext, cancel := context.WithTimeout(ctx, config.ReadyWait)
	defer cancel()
	launcher := config.Launcher
	vncPort, err := launcher.FreePort()
	if err != nil {
		return nil, err
	}
	// The VNC port has no password, so it listens on loopback only, and the
	// Cineko server is the one way in.
	server, err := launcher.Start("Xtigervnc", []string{
		current.name, "-geometry", config.Geometry, "-depth", "24",
		"-rfbport", strconv.Itoa(vncPort), "-localhost=1", "-nolisten", "tcp",
		"-SecurityTypes", "None", "-AlwaysShared", "-desktop", "Cineko",
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("start the virtual display: %w", err)
	}
	current.processes = append(current.processes, server)
	if err := launcher.WaitX(startContext, display.supervisor.socketPath(number)); err != nil {
		return nil, fmt.Errorf("the virtual display did not start: %w", err)
	}
	environment := []string{"DISPLAY=" + current.name}
	manager, err := launcher.Start("openbox", nil, environment)
	if err != nil {
		return nil, fmt.Errorf("start the window manager: %w", err)
	}
	current.processes = append(current.processes, manager)
	viewPort, err := launcher.FreePort()
	if err != nil {
		return nil, err
	}
	viewAddress := net.JoinHostPort("127.0.0.1", strconv.Itoa(viewPort))
	bridge, err := launcher.Start("websockify", []string{
		"--web", config.NoVNCDir, viewAddress, net.JoinHostPort("127.0.0.1", strconv.Itoa(vncPort)),
	}, environment)
	if err != nil {
		return nil, fmt.Errorf("start the remote view bridge: %w", err)
	}
	current.processes = append(current.processes, bridge)
	if err := launcher.WaitTCP(startContext, viewAddress); err != nil {
		return nil, fmt.Errorf("the remote view bridge did not start: %w", err)
	}
	current.view = &url.URL{Scheme: "http", Host: viewAddress}
	succeeded = true
	logging.Info(ctx, "Virtual display started", "event", "client.display.started",
		"display", current.name, "owner_hash", ownerHash(display.owner))
	return current, nil
}

// supervise waits for any helper of current to end. A helper that ends on
// its own takes the display down, and the display starts again while
// something still uses it.
func (display *Display) supervise(ctx context.Context, current *instance) {
	ended := make(chan struct{}, len(current.processes))
	for _, process := range current.processes {
		go func() {
			_ = process.Wait()
			ended <- struct{}{}
		}()
	}
	<-ended
	display.mu.Lock()
	stopping := current.stopping
	if display.running == current {
		display.running = nil
	}
	current.stopping = true
	display.mu.Unlock()
	stopProcesses(current.processes)
	display.supervisor.releaseNumber(current.number)
	close(current.done)
	if stopping {
		return
	}
	logging.Warn(ctx, "Virtual display stopped by itself", "event", "client.display.failed",
		"display", current.name, "owner_hash", ownerHash(display.owner))
	if !display.allowRestart(time.Now()) {
		return
	}
	time.Sleep(restartDelay)
	display.mu.Lock()
	wanted := display.leases > 0
	display.mu.Unlock()
	if wanted {
		if _, err := display.ensureRunning(ctx); err != nil {
			logging.Warn(ctx, "Virtual display did not start again", "event", "client.display.restart_failed",
				"owner_hash", ownerHash(display.owner), "error", err.Error())
		}
	}
}

func (display *Display) allowRestart(now time.Time) bool {
	display.mu.Lock()
	defer display.mu.Unlock()
	kept := display.restarts[:0]
	for _, at := range display.restarts {
		if now.Sub(at) < restartWindow {
			kept = append(kept, at)
		}
	}
	display.restarts = kept
	if len(display.restarts) >= restartBudget {
		return false
	}
	display.restarts = append(display.restarts, now)
	return true
}

func (display *Display) stop(reason string) {
	display.startMu.Lock()
	defer display.startMu.Unlock()
	display.mu.Lock()
	current := display.running
	display.running = nil
	if current != nil {
		current.stopping = true
	}
	display.mu.Unlock()
	if current == nil {
		return
	}
	stopProcesses(current.processes)
	<-current.done
	logging.Info(context.Background(), "Virtual display stopped", "event", "client.display.stopped",
		"display", current.name, "reason", reason, "owner_hash", ownerHash(display.owner))
}

func stopProcesses(processes []Process) {
	var wait sync.WaitGroup
	for index := len(processes) - 1; index >= 0; index-- {
		wait.Add(1)
		go func(process Process) {
			defer wait.Done()
			process.Stop(stopGrace)
		}(processes[index])
	}
	wait.Wait()
}
