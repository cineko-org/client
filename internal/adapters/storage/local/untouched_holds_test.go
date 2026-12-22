package local

import (
	"os"
	"testing"
	"time"

	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
)

func TestUntouchedHoldSurvivesARestartAndStaysPersonal(t *testing.T) {
	dataDir := t.TempDir()
	ctx := t.Context()
	store, err := Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	heldAt := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	alice := store.ForUser("sub-a")
	if err := alice.PutUntouchedHold(ctx, "monitor", "reservation", heldAt); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	alice = reopened.ForUser("sub-a")
	since := func(view *UserStore, monitorID, reservationID string) time.Time {
		t.Helper()
		value, err := view.UntouchedHoldSince(ctx, monitorID, reservationID)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	if got := since(alice, "monitor", "reservation"); !got.Equal(heldAt) {
		t.Fatalf("held since %v, want %v", got, heldAt)
	}
	for name, got := range map[string]time.Time{
		"another person":            since(reopened.ForUser("sub-b"), "monitor", "reservation"),
		"another monitor":           since(alice, "other", "reservation"),
		"another reservation":       since(alice, "monitor", "later"),
		"monitor without a holding": since(alice, "monitor", ""),
	} {
		if !got.IsZero() {
			t.Errorf("%s: held since %v, want no proof", name, got)
		}
	}
	for range 2 {
		if err := alice.DeleteUntouchedHold(ctx, "monitor"); err != nil {
			t.Fatal(err)
		}
	}
	if got := since(alice, "monitor", "reservation"); !got.IsZero() {
		t.Fatalf("a deleted note still proves %v", got)
	}
	if err := alice.PutUntouchedHold(ctx, "monitor", "reservation", heldAt); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(alice.untouchedHoldPath("monitor"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := alice.UntouchedHoldSince(ctx, "monitor", "reservation"); err == nil || !got.IsZero() {
		t.Fatalf("a damaged note = %v, %v; want an error and no proof", got, err)
	}
}

func TestOwnersOfHeldSeatsStartWithTheServer(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	held := monitorOf("monitor-1", "sub-a")
	held.GetMonitor().SetState(clientpb.MonitorState_builder{Triggered: clientpb.MonitorTriggered_builder{}.Build()}.Build())
	if err := store.PutMonitor(t.Context(), held); err != nil {
		t.Fatal(err)
	}
	if owners := store.ActiveMonitorOwners(t.Context()); len(owners) != 1 || owners[0] != "sub-a" {
		t.Fatalf("owners = %v, want the person whose payment window went away", owners)
	}
}
