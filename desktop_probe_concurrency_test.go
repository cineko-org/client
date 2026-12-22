package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/interfaces/webui"
	"github.com/cineko-org/client/internal/logging"
)

func TestScheduleCycleDoesNotReplayMissedTicks(t *testing.T) {
	for _, test := range []struct{ elapsed, target, want time.Duration }{
		{0, 15 * time.Second, 15 * time.Second}, {9 * time.Second, 15 * time.Second, 6 * time.Second},
		{15 * time.Second, 15 * time.Second, scheduleRequestPace}, {time.Hour, 15 * time.Second, scheduleRequestPace},
		{-time.Second, 15 * time.Second, 15 * time.Second}, {15 * time.Second, 20 * time.Second, 5 * time.Second},
	} {
		if got := nextScheduleCycleDelay(test.elapsed, test.target); got != test.want {
			t.Fatalf("elapsed %v of %v: got %v, want %v", test.elapsed, test.target, got, test.want)
		}
	}
}

func TestScheduleCycleWarnsOnlyWhenLateCyclesRepeat(t *testing.T) {
	var output strings.Builder
	restore := logging.SetOutput(&output)
	defer restore()
	embedded := &embeddedProbe{}
	late, onTime := localScheduleInterval+time.Second, localScheduleInterval
	embedded.noteScheduleCycle(context.Background(), late, localScheduleInterval, 1)
	embedded.noteScheduleCycle(context.Background(), onTime, localScheduleInterval, 1)
	if strings.Contains(output.String(), `"level":"WARN"`) || strings.Count(output.String(), `"msg":"scanner.schedule.cycle.late"`) != 1 {
		t.Fatalf("one late cycle is recorded, not warned about: %s", output.String())
	}
	if strings.Contains(output.String(), "scanner.schedule.cycle.recovered") {
		t.Fatalf("nothing to recover from after one late cycle: %s", output.String())
	}
	for range 4 {
		embedded.noteScheduleCycle(context.Background(), late, localScheduleInterval, 2)
	}
	if strings.Count(output.String(), `"level":"WARN"`) != 1 || !strings.Contains(output.String(), `"late_cycles":2`) {
		t.Fatalf("repeated late cycles must be reported once: %s", output.String())
	}
	embedded.noteScheduleCycle(context.Background(), onTime, localScheduleInterval, 2)
	if strings.Count(output.String(), `"msg":"scanner.schedule.cycle.recovered"`) != 1 || embedded.lateScheduleCycles != 0 {
		t.Fatalf("recovery not recorded: %s", output.String())
	}
}

func TestEmbeddedProbeKeepsScanningWhileBookingOpens(t *testing.T) {
	t.Parallel()
	embedded := &embeddedProbe{}
	scanStarted := make(chan struct{})
	releaseScan := make(chan struct{})
	scanDone := make(chan error, 1)
	go func() {
		scanDone <- embedded.withScan(context.Background(), func(ctx context.Context) error {
			close(scanStarted)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-releaseScan:
				return nil
			}
		})
	}()
	<-scanStarted

	if _, err := embedded.OpenBooking(func() (webui.Automation, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-scanDone:
		t.Fatalf("booking interrupted active scan: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(releaseScan)
	if err := <-scanDone; err != nil {
		t.Fatal(err)
	}
}

func TestMonitorProviderWeekdaysIncludeExtendedHourSourceDay(t *testing.T) {
	t.Parallel()
	weekdays := make(map[int32]struct{})
	addMonitorProviderWeekdays(weekdays, []int32{int32(time.Monday), int32(time.Friday)})
	for _, want := range []struct {
		value int32
		name  time.Weekday
	}{{0, time.Sunday}, {1, time.Monday}, {4, time.Thursday}, {5, time.Friday}} {
		if _, exists := weekdays[want.value]; !exists {
			t.Fatalf("provider weekday %s missing from %v", want.name, weekdays)
		}
	}
	if len(weekdays) != 4 {
		t.Fatalf("provider weekdays = %v, want four unique days", weekdays)
	}
}

func TestSingleScheduleMovieDoesNotFanOut(t *testing.T) {
	for _, test := range []struct {
		name   string
		movies map[string]struct{}
		want   string
	}{
		{"no movie", nil, ""},
		{"shared movie", map[string]struct{}{"30001323": {}}, "30001323"},
		{"multiple movies", map[string]struct{}{"30001323": {}, "30001359": {}}, ""},
		{"unknown identity", map[string]struct{}{"": {}}, ""},
		{"invalid identity", map[string]struct{}{"invalid": {}}, ""},
		{"one unknown monitor", map[string]struct{}{"30001323": {}, "": {}}, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := singleScheduleMovie(test.movies); got != test.want {
				t.Fatalf("scope = %q, want %q", got, test.want)
			}
		})
	}
}
