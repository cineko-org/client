package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cineko-org/client/internal/logging"
	"github.com/cineko-org/probe/v2/probe"
)

func TestARefusedScannerAsksOnceAfterEachPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		restore := logging.SetOutput(&strings.Builder{})
		defer restore()
		refused := false
		cgv := &cgvSchedule{latency: 500 * time.Millisecond, movieDates: scannedDates(time.Now(), 14)}
		cgv.answer = func(string) error {
			if refused {
				return fmt.Errorf("read the schedule: %w", probe.ErrProviderAccessBlocked)
			}
			return nil
		}
		embedded := scannerOf(cgv, surveying(t, "yongsan"), watchingMonitor("yongsan", 0))
		scan(t, embedded, time.Minute)
		if embedded.holdsOtherScans() {
			t.Fatal("an answered scanner holds the other scans")
		}

		refused = true
		start := time.Now()
		scan(t, embedded, 190*time.Minute)
		asked := since(cgv.requests, start)
		waits := make([]time.Duration, 0, len(asked))
		for index := 1; index < len(asked); index++ {
			waits = append(waits, asked[index].Sub(asked[index-1]).Round(time.Minute))
		}
		want := []time.Duration{3 * time.Minute, 7 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour, time.Hour}
		if !slices.Equal(waits, want) {
			t.Fatalf("waits = %v, want %v", waits, want)
		}
		if !embedded.holdsOtherScans() {
			t.Fatal("a refused scanner lets other scans through")
		}
		if embedded.refreshCatalog(t.Context()) < localScannerRetry {
			t.Fatal("the catalog did not wait")
		}
		counts := embedded.summary.take(time.Now(), false).Theaters["yongsan"]
		if counts.Failed < 700 || counts.Completed != counts.Succeeded+counts.Failed {
			t.Fatalf("summary of the refusal = %+v", counts)
		}

		refused = false
		time.Sleep(embedded.pauseLeft())
		start = time.Now()
		pause := embedded.runScheduleCycle(t.Context())
		if got := len(since(cgv.requests, start)); got != 2 {
			t.Fatalf("the read after the pause made %d requests, want the date list and one date", got)
		}
		time.Sleep(pause)
		start = time.Now()
		scan(t, embedded, 4*time.Minute)
		if rate := float64(len(since(cgv.requests, start))) / time.Since(start).Minutes(); rate > 32 || rate < 25 {
			t.Fatalf("requests a minute after the refusal = %.1f, want half of 64", rate)
		}
		if !embedded.holdsOtherScans() || embedded.recovery.refusals == 0 {
			t.Fatal("the refusal was forgotten while scanning at half rate")
		}
		scan(t, embedded, 2*time.Minute)
		start = time.Now()
		scan(t, embedded, 5*time.Minute)
		if rate := float64(len(since(cgv.requests, start))) / time.Since(start).Minutes(); rate < 55 || rate > 64 {
			t.Fatalf("requests a minute in full scanning = %.1f", rate)
		}
		if embedded.holdsOtherScans() || embedded.recovery.refusals != 0 {
			t.Fatalf("recovery did not end: %+v", embedded.recovery)
		}
	})
}

func TestOnlyACompleteReadEndsAPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		restore := logging.SetOutput(&strings.Builder{})
		defer restore()
		cgv := &cgvSchedule{movieDates: scannedDates(time.Now(), 3)}
		embedded := scannerOf(cgv, nil, watchingMonitor("yongsan", 0))
		result := func(err error) { _ = embedded.withScan(t.Context(), func(context.Context) error { return err }) }

		result(errors.New("the page did not load"))
		if embedded.pauseLeft() != 0 {
			t.Fatal("a broken scan paused the scanner")
		}
		result(probe.ErrProviderAccessBlocked)
		time.Sleep(embedded.pauseLeft())
		result(context.Canceled)
		if embedded.pauseLeft() != 0 || !embedded.recovery.probing {
			t.Fatal("a canceled read decided about the pause")
		}
		cgv.answer = func(date string) error {
			if date != "" {
				return errIncompleteDate
			}
			return nil
		}
		embedded.runScheduleCycle(t.Context())
		if embedded.pauseLeft() != 3*time.Minute || embedded.recovery.refusals != 1 {
			t.Fatalf("after an incomplete read: %+v", embedded.recovery)
		}
		time.Sleep(embedded.pauseLeft())
		cgv.answer = nil
		embedded.runScheduleCycle(t.Context())
		// A refusal at half rate goes on where the last one stopped.
		result(probe.ErrProviderAccessBlocked)
		if embedded.pauseLeft() != 7*time.Minute {
			t.Fatalf("pause of a second refusal = %s", embedded.pauseLeft())
		}
	})
}

func TestAThrottledScannerKeepsTheLongPauses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		restore := logging.SetOutput(&strings.Builder{})
		defer restore()
		embedded := scannerOf(&cgvSchedule{}, nil)
		for _, want := range []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, time.Hour} {
			_ = embedded.withScan(t.Context(), func(context.Context) error { return probe.ErrProviderThrottled })
			if got := embedded.pauseLeft(); got != want {
				t.Fatalf("pause = %s, want %s", got, want)
			}
		}
		// Without an active monitor there is nothing to ask for.
		time.Sleep(embedded.pauseLeft())
		embedded.runScheduleCycle(t.Context())
		if embedded.holdsOtherScans() {
			t.Fatal("the scans somebody asks for wait although nothing is watched")
		}
	})
}
