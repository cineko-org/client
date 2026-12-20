package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/adapters/cgv"
	"github.com/cineko-org/client/internal/application"
	"github.com/cineko-org/client/internal/booking"
	"github.com/cineko-org/client/internal/logging"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
)

func TestNormalEmptySchedulesDoNotFloodWarnings(t *testing.T) {
	var output strings.Builder
	restore := logging.SetOutput(&output)
	defer restore()
	disableDebug := logging.SetDebug(false)
	defer disableDebug()
	for range 1595 {
		logScheduleCaptureHealth(context.Background(), "yongsan", 1, 1, 0, 0, []int32{5, 6, 0})
	}
	if output.Len() != 0 {
		t.Fatalf("normal empties produced logs: %s", output.String())
	}
	t.Log("same 1595 complete empty captures: previous WARN=1595, current WARN=0")
	logScheduleCaptureHealth(context.Background(), "yongsan", 1, 0, 0, 0, []int32{5})
	logScheduleCaptureHealth(context.Background(), "yongsan", 1, 1, 3, 0, []int32{5})
	if strings.Count(output.String(), `"level":"WARN"`) != 2 {
		t.Fatalf("unexpected captures not reported: %s", output.String())
	}
}

type observabilityProcess struct {
	done chan struct{}
	once sync.Once
}

func (*observabilityProcess) PID() int              { return 123 }
func (*observabilityProcess) ProfileDir() string    { return "test-profile" }
func (*observabilityProcess) PageCount() int        { return 1 }
func (*observabilityProcess) Ready() bool           { return true }
func (*observabilityProcess) Crashed() <-chan error { return nil }
func (p *observabilityProcess) Close() error        { p.once.Do(func() { close(p.done) }); return nil }
func (p *observabilityProcess) KillTree() error     { return p.Close() }
func (p *observabilityProcess) Wait() error         { <-p.done; return nil }

func TestWinningOrClosedBookingHostDoesNotAcceptSpareCapacity(t *testing.T) {
	pool, err := booking.NewPool(context.Background(), func(context.Context, uint64) (booking.Process, error) {
		return &observabilityProcess{done: make(chan struct{})}, nil
	}, booking.Config{InitialDesired: 1, MaxCapacity: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pool.Close() }()
	deadline := time.Now().Add(time.Second)
	for pool.Stats().Ready != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if pool.Stats().Ready != 1 {
		t.Fatal("fake browser was not admitted")
	}
	host := &bookingAutomationHost{pool: pool}
	if !host.CanAccept() || host.Hold() != "" {
		t.Fatal("ready capacity unavailable")
	}
	host.queryPacer.paused = &bookingQueryPausedError{after: time.Now().Add(time.Minute)}
	if host.Hold() != bookingHoldQueries {
		t.Fatalf("paused queries reported as %q", host.Hold())
	}
	host.winner = &bookingTabAutomation{}
	if host.CanAccept() || host.Hold() != bookingHoldPayment {
		t.Fatal("payment winner allowed another booking")
	}
	host.winner, host.closed = nil, true
	if host.CanAccept() || host.Hold() != bookingHoldClosed {
		t.Fatal("closed host accepted spare capacity")
	}
	var missing *bookingAutomationHost
	if missing.Hold() != bookingHoldClosed {
		t.Fatal("missing host accepted a booking")
	}
	if starting := (&bookingAutomationHost{}); starting.Hold() != bookingHoldBrowser {
		t.Fatalf("host without a browser reported %q", starting.Hold())
	}
}

func TestMonitorUnavailableResultRemainsVisibleWithoutDebug(t *testing.T) {
	var output strings.Builder
	restore := logging.SetOutput(&output)
	defer restore()
	disableDebug := logging.SetDebug(false)
	defer disableDebug()
	logLocalMonitorFailure(context.Background(), localMonitorResult{monitorID: "monitor", showtimeID: "round", signal: localMonitorSignalNewSchedule, err: application.ErrSeatUnavailable})
	if !strings.Contains(output.String(), `"outcome":"unavailable"`) || !strings.Contains(output.String(), `"level":"INFO"`) {
		t.Fatalf("terminal result missing: %s", output.String())
	}
}

func TestMonitorWaitingIsLoggedOnlyOnTransition(t *testing.T) {
	var output strings.Builder
	restore := logging.SetOutput(&output)
	defer restore()
	runtime := &localMonitorRuntime{worker: &desktopMonitorWorker{server: monitorWakeServer{}}, active: make(map[string]*localMonitorExecution)}
	id := "round"
	targets := []*localMonitorTarget{{monitorID: "monitor", signal: localMonitorSignalNewSchedule, showtime: catalogpb.Showtime_builder{Id: &id}.Build()}}
	for range 100 {
		runtime.startExecutions(context.Background(), targets)
	}
	if strings.Count(output.String(), `"msg":"monitor.execution.waiting.started"`) != 1 || strings.Contains(output.String(), `"level":"WARN"`) {
		t.Fatalf("a browser that is still starting must be logged once and not as a warning: %s", output.String())
	}
}

func TestMonitorWaitingWarnsOnlyWhenBrowserStaysUnready(t *testing.T) {
	var output strings.Builder
	restore := logging.SetOutput(&output)
	defer restore()
	reason := bookingHoldPayment
	worker := &desktopMonitorWorker{hold: func() string { return reason }}
	runtime := &localMonitorRuntime{worker: worker}
	runtime.noteWait(context.Background(), true, 3)
	runtime.waitSince = time.Now().Add(-time.Hour)
	runtime.noteWait(context.Background(), true, 3)
	if strings.Contains(output.String(), `"level":"WARN"`) || !strings.Contains(output.String(), `"reason":"payment_open"`) {
		t.Fatalf("an open payment window is not a fault: %s", output.String())
	}
	reason = ""
	runtime.noteWait(context.Background(), true, 3)
	if runtime.waitReason != bookingHoldBrowser || strings.Count(output.String(), `"msg":"monitor.execution.waiting.started"`) != 2 {
		t.Fatalf("unnamed hold not treated as a starting browser: %s", output.String())
	}
	runtime.noteWait(context.Background(), true, 3)
	if strings.Contains(output.String(), `"level":"WARN"`) {
		t.Fatalf("warned before the grace period: %s", output.String())
	}
	runtime.waitSince = time.Now().Add(-bookingBrowserGrace)
	for range 5 {
		runtime.noteWait(context.Background(), true, 3)
	}
	if strings.Count(output.String(), `"level":"WARN"`) != 1 || !strings.Contains(output.String(), "booking browser is still not ready") {
		t.Fatalf("stuck browser must be reported once: %s", output.String())
	}
	runtime.noteWait(context.Background(), false, 0)
	runtime.noteWait(context.Background(), false, 0)
	if strings.Count(output.String(), `"msg":"monitor.execution.waiting.ended"`) != 1 || runtime.waitReason != "" || runtime.waitReported {
		t.Fatalf("end of the wait not recorded once: %s", output.String())
	}
}

func TestAuthenticationFailurePreservesNewScheduleForAfterLogin(t *testing.T) {
	worker := &desktopMonitorWorker{server: monitorWakeServer{}}
	id := "round"
	target := &localMonitorTarget{monitorID: "monitor", signal: localMonitorSignalNewSchedule, showtime: catalogpb.Showtime_builder{Id: &id}.Build()}
	execution := &localMonitorExecution{target: target, cancel: func() {}}
	key := localMonitorTargetKey(target)
	runtime := &localMonitorRuntime{worker: worker, active: map[string]*localMonitorExecution{key: execution}}
	runtime.handleResult(context.Background(), localMonitorResult{monitorID: "monitor", showtimeID: id, signal: localMonitorSignalNewSchedule, execution: execution, err: cgv.ErrAuthenticationRequired})
	if _, pending := worker.newTargets[key]; !pending {
		t.Fatal("authentication failure consumed the only new-schedule signal")
	}
}
