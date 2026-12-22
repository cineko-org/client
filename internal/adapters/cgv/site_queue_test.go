package cgv

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAPageInCGVsWaitingLineIsNotLoadedAgain(t *testing.T) {
	fake, root := newFakeCGV(t)
	// Both are longer than the page may take without a line.
	fake.queue, fake.queuePress = showtimeRenderTimeout+500*time.Millisecond, bookingPageReadyTimeout+500*time.Millisecond
	notices := 0
	ctx := WithSiteQueueNotice(t.Context(), func() { notices++ })
	started := time.Now()
	selection, err := root.openSeats(ctx, fake.showtime(t, 0, "1"), 3)
	if err != nil {
		t.Fatal(err)
	}
	if loads, _ := fake.counts(); loads != 1 || notices != 2 || freeLabels(selection) != "A19" {
		t.Fatalf("site loads = %d, notices = %d, free = %s", loads, notices, freeLabels(selection))
	}
	if waited := time.Since(started); waited < fake.queue+fake.queuePress {
		t.Fatalf("the seats came after %s, before the line ended", waited)
	}
}

func TestAStoppedLookLeavesTheWaitingLine(t *testing.T) {
	fake, root := newFakeCGV(t)
	fake.queue = time.Minute
	stopped := errors.New("monitor stopped")
	ctx, cancel := context.WithCancelCause(t.Context())
	started := time.Now()
	_, err := root.openSeats(WithSiteQueueNotice(ctx, func() { cancel(stopped) }), fake.showtime(t, 0, "1"), 3)
	if !errors.Is(err, context.Canceled) || time.Since(started) > 20*time.Second {
		t.Fatalf("error %v after %s", err, time.Since(started))
	}
}
