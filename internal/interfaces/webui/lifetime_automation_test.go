package webui

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/cineko-org/client/internal/application"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"
	seatmappb "github.com/cineko-org/contracts/v3/gen/go/cineko/seatmap"
)

type refreshableAutomation struct {
	*webProbeAutomation
	refreshed atomic.Int32
	closed    atomic.Int32
}

func (automation *refreshableAutomation) RefreshSeatSelection(
	context.Context,
	*observationpb.SeatAvailabilityTask,
) (*seatmappb.LiveSeatObservation, error) {
	automation.refreshed.Add(1)
	return nil, nil
}

func (automation *refreshableAutomation) Close() { automation.closed.Add(1) }

func TestBookingTabKeepsInPlaceSeatRefresh(t *testing.T) {
	tab := &refreshableAutomation{webProbeAutomation: &webProbeAutomation{}}
	canceled := false
	wrapped := newLifetimeAutomation(tab, func() { canceled = true })
	refresher, ok := wrapped.(application.LiveSeatSelectionRefresher)
	if !ok {
		t.Fatal("the booking worker cannot refresh the open seat page: it would look once and close the tab")
	}
	if _, err := refresher.RefreshSeatSelection(t.Context(), nil); err != nil || tab.refreshed.Load() != 1 {
		t.Fatalf("refresh did not reach the tab: calls=%d error=%v", tab.refreshed.Load(), err)
	}
	wrapped.Close()
	wrapped.Close()
	if tab.closed.Load() != 1 || !canceled {
		t.Fatalf("closing the wrapper closed the tab %d times, canceled=%v; want once and canceled", tab.closed.Load(), canceled)
	}
}

func TestBookingTabWithoutRefreshStaysSingleAttempt(t *testing.T) {
	wrapped := newLifetimeAutomation(&webProbeAutomation{}, func() {})
	if _, ok := wrapped.(application.LiveSeatSelectionRefresher); ok {
		t.Fatal("a tab that cannot refresh in place was offered to the booking worker as one that can")
	}
}
