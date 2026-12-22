package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	commonpb "github.com/cineko-org/contracts/v3/gen/go/cineko/common"

	"github.com/cineko-org/client/internal/adapters/eventhook"
	localstore "github.com/cineko-org/client/internal/adapters/storage/local"
	"github.com/cineko-org/client/internal/interfaces/webui"
	"github.com/cineko-org/client/internal/logging"
	"github.com/cineko-org/client/internal/platform"
	"github.com/cineko-org/probe/v2/probe"
)

func TestASilentScannerIsReportedOnceAndSoIsItsRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var output strings.Builder
		restore := logging.SetOutput(&output)
		defer restore()
		refused := false
		cgv := &cgvSchedule{latency: 500 * time.Millisecond, movieDates: scannedDates(time.Now(), 14)}
		cgv.answer = func(string) error {
			if refused {
				return probe.ErrProviderAccessBlocked
			}
			return nil
		}
		embedded := scannerOf(cgv, nil, watchingMonitor("yongsan", 0))
		var told []bool
		var toldAt time.Time
		embedded.silence.tellTo(func(silent bool) { told, toldAt = append(told, silent), time.Now() })
		go embedded.silence.run(t.Context())

		scan(t, embedded, 5*time.Minute)
		if len(told) != 0 {
			t.Fatalf("a working scanner was reported: %v", told)
		}
		for range 2 {
			refused, told = true, nil
			start := time.Now()
			scan(t, embedded, 150*time.Second)
			synctest.Wait()
			if !slices.Equal(told, []bool{true}) || toldAt.Sub(start) > 100*time.Second {
				t.Fatalf("told = %v after %s", told, toldAt.Sub(start))
			}
			refused = false
			scan(t, embedded, scannerPauses[0]+10*time.Minute)
			if !slices.Equal(told, []bool{true, false}) {
				t.Fatalf("told = %v", told)
			}
		}
		if strings.Count(output.String(), `"msg":"scanner.watch.silent"`) != 2 || strings.Count(output.String(), `"msg":"scanner.watch.recovered"`) != 2 {
			t.Fatalf("log = %s", output.String())
		}
	})
}

func TestNothingToWatchIsNoSilence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		restore := logging.SetOutput(&strings.Builder{})
		defer restore()
		// The only listed date is nearer than the monitor books.
		cgv := &cgvSchedule{movieDates: scannedDates(time.Now(), 1)}
		embedded := scannerOf(cgv, nil, watchingMonitor("yongsan", 1))
		embedded.silence.tellTo(func(bool) { t.Error("reported a silence") })
		go embedded.silence.run(t.Context())
		scan(t, embedded, 5*time.Minute)

		// The monitor stops while the scanner is down.
		embedded.store = &scannerStoreFake{}
		scan(t, embedded, 5*time.Minute)

		cgv.answer = func(string) error { return errors.New("page did not load") }
		embedded.silence.tellTo(nil)
		embedded.store = &scannerStoreFake{monitors: []*clientpb.Resource{watchingMonitor("yongsan", 0)}}
		scan(t, embedded, 2*time.Minute)
		synctest.Wait()
		cgv.answer = nil
		scan(t, embedded, time.Minute)
	})
}

func TestTheSilenceReachesWhoeverWatchesInTheAppAndByWebhook(t *testing.T) {
	var output strings.Builder
	restore := logging.SetOutput(&output)
	defer restore()
	store, err := localstore.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	view := store.ForUser("user")
	server, err := webui.New(webui.Dependencies{
		Repository: view, UserID: "user", IDs: platform.IDGenerator{}, Clock: platform.Clock{}, Waiter: platform.Waiter{},
		Factory: func(context.Context, bool, webui.AutomationPurpose, string) (webui.Automation, error) {
			return nil, errors.New("no browser in this test")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	person := &userRuntime{userID: "user", ready: make(chan struct{}), server: server, hooks: eventhook.New(nil)}
	close(person.ready)
	runtimes := &userRuntimes{ctx: t.Context(), runtimes: map[string]*userRuntime{"user": person}}
	runtimes.announceScannerSilence(true)
	if events, err := view.ListAppEvents(t.Context(), "user", 10); err != nil || len(events) != 0 {
		t.Fatalf("events without an active monitor = %v, %v", events, err)
	}
	monitor := watchingMonitor("yongsan", 0)
	monitor.GetMonitor().SetUserId("user")
	monitorID := "monitor"
	monitor.SetIdentity(commonpb.ResourceIdentity_builder{Id: &monitorID}.Build())
	if err := view.PutMonitor(t.Context(), monitor); err != nil {
		t.Fatal(err)
	}
	runtimes.announceScannerSilence(true)
	runtimes.announceScannerSilence(false)
	events, err := view.ListAppEvents(t.Context(), "user", 10)
	if err != nil || len(events) != 2 {
		t.Fatalf("events = %v, %v", events, err)
	}
	silences := 0
	for _, resource := range events {
		if resource.GetAppEvent().GetKind() != "monitor.failed" {
			t.Fatalf("event = %v", resource)
		}
		if resource.GetAppEvent().HasError() {
			silences++
		}
	}
	if silences != 1 || strings.Contains(output.String(), "scanner.watch.notify_failed") {
		t.Fatalf("silences = %d, log = %s", silences, output.String())
	}
	person.hooks.Close()
	runtimes.announceScannerSilence(true)
	if !strings.Contains(output.String(), "scanner.watch.notify_failed") {
		t.Fatal("an unsent webhook left no trace")
	}
}
