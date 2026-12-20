package display

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

const pollInterval = 50 * time.Millisecond

// osLauncher runs the helpers as child processes.
type osLauncher struct{}

type osProcess struct {
	command *exec.Cmd
	done    chan struct{}
	err     error
	once    sync.Once
}

func (osLauncher) Start(name string, args []string, environment []string) (Process, error) {
	// #nosec G204 -- name is one of the fixed helper programs of the image and
	// args are built from numbers and configured paths, not from a request.
	// The helper lives until Stop, not until some request ends.
	command := exec.CommandContext(context.Background(), name, args...)
	command.Env = append(os.Environ(), environment...)
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	// Its own process group, so that stopping it also stops what it started.
	command.SysProcAttr = processGroup()
	if err := command.Start(); err != nil {
		return nil, err
	}
	process := &osProcess{command: command, done: make(chan struct{})}
	go func() {
		process.err = command.Wait()
		close(process.done)
	}()
	return process, nil
}

func (process *osProcess) Wait() error {
	<-process.done
	return process.err
}

func (process *osProcess) Stop(grace time.Duration) {
	process.once.Do(func() {
		signalGroup(process.command.Process.Pid, syscall.SIGTERM)
		select {
		case <-process.done:
			return
		case <-time.After(grace):
		}
		signalGroup(process.command.Process.Pid, syscall.SIGKILL)
		<-process.done
	})
}

func (osLauncher) WaitX(ctx context.Context, socket string) error {
	for {
		if info, err := os.Stat(socket); err == nil && info.Mode()&os.ModeSocket != 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

func (osLauncher) WaitTCP(ctx context.Context, address string) error {
	dialer := net.Dialer{Timeout: time.Second}
	for {
		connection, err := dialer.DialContext(ctx, "tcp", address)
		if err == nil {
			_ = connection.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(pollInterval):
		}
	}
}

func (osLauncher) FreePort() (int, error) {
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = listener.Close() }()
	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		return 0, errors.New("loopback listener has no TCP address")
	}
	return address.Port, nil
}

// ownerHash names a person in the logs without writing down their id.
func ownerHash(owner string) string {
	digest := sha256.Sum256([]byte("display-owner\x00" + owner))
	return hex.EncodeToString(digest[:6])
}
