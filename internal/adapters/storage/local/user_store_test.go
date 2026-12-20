package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/application"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	commonpb "github.com/cineko-org/contracts/v3/gen/go/cineko/common"
	seatmappb "github.com/cineko-org/contracts/v3/gen/go/cineko/seatmap"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func identity(id string) *commonpb.ResourceIdentity {
	revision := int64(0)
	return commonpb.ResourceIdentity_builder{Id: &id, Revision: &revision}.Build()
}

func presetOf(id, owner string) *clientpb.Resource {
	name := "preset " + id
	return clientpb.Resource_builder{Identity: identity(id), Preset: clientpb.Preset_builder{Id: &id, UserId: &owner, Name: &name}.Build()}.Build()
}

func monitorOf(id, owner string) *clientpb.Resource {
	return clientpb.Resource_builder{Identity: identity(id), Monitor: clientpb.Monitor_builder{
		Id: &id, UserId: &owner, State: clientpb.MonitorState_builder{Pending: clientpb.MonitorPending_builder{}.Build()}.Build(),
	}.Build()}.Build()
}

func reservationOf(id, owner string) *clientpb.Resource {
	return clientpb.Resource_builder{Identity: identity(id), Reservation: clientpb.Reservation_builder{
		Id: &id, UserId: &owner, Prepared: clientpb.ReservationPrepared_builder{}.Build(),
	}.Build()}.Build()
}

func eventOf(id, owner string, createdAt time.Time) *clientpb.Resource {
	kind, message := "test", "event "+id
	resource := clientpb.Resource_builder{Identity: identity(id), AppEvent: clientpb.AppEvent_builder{
		Id: &id, UserId: &owner, Kind: &kind, Message: &message, Info: clientpb.EventInfo_builder{}.Build(),
	}.Build()}.Build()
	resource.GetIdentity().SetCreatedAt(timestamppb.New(createdAt))
	return resource
}

// seedPerson stores one record of each kind for owner through their view.
func seedPerson(t *testing.T, view *UserStore, suffix string) {
	t.Helper()
	ctx := t.Context()
	owner := view.UserID()
	for _, put := range []func() error{
		func() error { return view.PutPreset(ctx, presetOf("preset-"+suffix, owner)) },
		func() error { return view.PutMonitor(ctx, monitorOf("monitor-"+suffix, owner)) },
		func() error { return view.PutReservation(ctx, reservationOf("reservation-"+suffix, owner)) },
		func() error { return view.PutAppEvent(ctx, eventOf("event-"+suffix, owner, time.Now())) },
		func() error {
			return view.PutSettings(ctx, clientpb.Settings_builder{Webhooks: []*clientpb.WebhookTarget{
				clientpb.WebhookTarget_builder{Id: proto.String("hook-" + suffix)}.Build(),
			}}.Build(), 0)
		},
	} {
		if err := put(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOnePersonCannotReachAnotherPersonsRecords(t *testing.T) {
	t.Parallel()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	alice, bob := store.ForUser("sub-a"), store.ForUser("sub-b")
	seedPerson(t, alice, "a")
	seedPerson(t, bob, "b")

	// Lists hold only the person's own records, and asking for another
	// person's list is refused.
	for name, list := range map[string]func(*UserStore, string) ([]*clientpb.Resource, error){
		"presets": func(view *UserStore, user string) ([]*clientpb.Resource, error) {
			return view.ListPresetsByUser(ctx, user)
		},
		"monitors": func(view *UserStore, user string) ([]*clientpb.Resource, error) {
			return view.ListMonitorsByUser(ctx, user)
		},
		"reservations": func(view *UserStore, user string) ([]*clientpb.Resource, error) {
			return view.ListReservationsByUser(ctx, user)
		},
		"events": func(view *UserStore, user string) ([]*clientpb.Resource, error) {
			return view.ListAppEvents(ctx, user, 0)
		},
	} {
		own, err := list(bob, "sub-b")
		if err != nil || len(own) != 1 || resourceOwner(own[0]) != "sub-b" {
			t.Errorf("bob's %s = %v, %v", name, own, err)
		}
		if other, err := list(bob, "sub-a"); !errors.Is(err, application.ErrNotFound) || len(other) != 0 {
			t.Errorf("bob listed alice's %s: %v, %v", name, other, err)
		}
	}

	// Reading, replacing, and deleting by id behave as if alice's records
	// did not exist.
	for name, get := range map[string]func(string) (*clientpb.Resource, error){
		"preset":      func(id string) (*clientpb.Resource, error) { return bob.GetPreset(ctx, id) },
		"monitor":     func(id string) (*clientpb.Resource, error) { return bob.GetMonitor(ctx, id) },
		"reservation": func(id string) (*clientpb.Resource, error) { return bob.GetReservation(ctx, id) },
	} {
		if value, err := get(name + "-a"); !errors.Is(err, application.ErrNotFound) || value != nil {
			t.Errorf("bob read alice's %s: %v, %v", name, value, err)
		}
	}
	stolen := presetOf("preset-a", "sub-b")
	stolen.GetIdentity().SetRevision(1)
	if err := bob.PutPreset(ctx, stolen); !errors.Is(err, application.ErrNotFound) {
		t.Errorf("bob replaced alice's preset: %v", err)
	}
	if err := bob.PutMonitor(ctx, monitorOf("monitor-new", "sub-a")); !errors.Is(err, application.ErrNotFound) {
		t.Errorf("bob created a monitor for alice: %v", err)
	}
	if err := bob.PutAppEvent(ctx, eventOf("event-new", "sub-a", time.Now())); !errors.Is(err, application.ErrNotFound) {
		t.Errorf("bob wrote an event for alice: %v", err)
	}
	if err := bob.PutReservation(ctx, reservationOf("reservation-a", "sub-b")); !errors.Is(err, application.ErrNotFound) {
		t.Errorf("bob overwrote alice's reservation: %v", err)
	}
	for name, remove := range map[string]func(string) error{
		"preset":      func(id string) error { return bob.DeletePreset(ctx, id) },
		"monitor":     func(id string) error { return bob.DeleteMonitor(ctx, id) },
		"reservation": func(id string) error { return bob.DeleteReservation(ctx, id) },
	} {
		if err := remove(name + "-a"); !errors.Is(err, application.ErrNotFound) {
			t.Errorf("bob deleted alice's %s: %v", name, err)
		}
	}
	for _, mutate := range []func() error{
		func() error { return bob.MarkAppEventsRead(ctx, "sub-a", time.Now()) },
		func() error { return bob.DeleteAppEvents(ctx, "sub-a") },
	} {
		if err := mutate(); !errors.Is(err, application.ErrNotFound) {
			t.Errorf("bob changed alice's events: %v", err)
		}
	}
	if err := bob.DeleteAppEventsBefore(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	// Alice still has everything, unread.
	for name, get := range map[string]func(string) (*clientpb.Resource, error){
		"preset":      func(id string) (*clientpb.Resource, error) { return alice.GetPreset(ctx, id) },
		"monitor":     func(id string) (*clientpb.Resource, error) { return alice.GetMonitor(ctx, id) },
		"reservation": func(id string) (*clientpb.Resource, error) { return alice.GetReservation(ctx, id) },
	} {
		if value, err := get(name + "-a"); err != nil || resourceOwner(value) != "sub-a" || value.GetIdentity().GetRevision() != 1 {
			t.Errorf("alice's %s after bob's attempts = %v, %v", name, value, err)
		}
	}
	events, err := alice.ListAppEvents(ctx, "sub-a", 0)
	if err != nil || len(events) != 1 || events[0].GetAppEvent().GetReadAt() != nil {
		t.Fatalf("alice's events after bob's attempts = %v, %v", events, err)
	}
	if left, _ := bob.ListAppEvents(ctx, "sub-b", 0); len(left) != 0 {
		t.Fatalf("bob's own old events were kept: %v", left)
	}

	// Each person has their own notification settings.
	settings := &clientpb.Settings{}
	if _, err := bob.GetSettings(ctx, settings); err != nil || settings.GetWebhooks()[0].GetId() != "hook-b" {
		t.Fatalf("bob's settings = %v, %v", settings, err)
	}
	if _, err := alice.GetSettings(ctx, settings); err != nil || settings.GetWebhooks()[0].GetId() != "hook-a" {
		t.Fatalf("alice's settings = %v, %v", settings, err)
	}
	if _, err := store.ForUser("sub-c").GetSettings(ctx, settings); !errors.Is(err, application.ErrNotFound) {
		t.Fatalf("a newcomer read somebody's settings: %v", err)
	}
	if _, err := store.GetSettings(ctx, settings); !errors.Is(err, application.ErrNotFound) {
		t.Fatalf("legacy settings = %v", err)
	}

	// A view without a person reaches nothing.
	nobody := store.ForUser(" ")
	if value, err := nobody.GetPreset(ctx, "preset-a"); !errors.Is(err, application.ErrNotFound) || value != nil {
		t.Fatalf("a view without a person read a preset: %v", err)
	}
	if err := nobody.DeleteAppEventsBefore(ctx, time.Now()); !errors.Is(err, application.ErrNotFound) {
		t.Fatalf("a view without a person dropped events: %v", err)
	}
}

func TestSettingsOfEveryPersonSurviveRestart(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	store, err := Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	seedPerson(t, store.ForUser("sub-a"), "a")
	reopened, err := Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	settings := &clientpb.Settings{}
	revision, err := reopened.ForUser("sub-a").GetSettings(t.Context(), settings)
	if err != nil || revision != 1 || settings.GetWebhooks()[0].GetId() != "hook-a" {
		t.Fatalf("reopened settings = %v, %d, %v", settings, revision, err)
	}
	if err := reopened.ForUser("sub-a").PutSettings(t.Context(), settings, 0); !errors.Is(err, application.ErrConflict) {
		t.Fatalf("stale settings revision = %v", err)
	}
	if err := reopened.PutUserSettings(t.Context(), "", settings, 0); err == nil {
		t.Fatal("settings without a person were saved")
	}
}

func TestChangesNameThePersonWhoseRecordChanged(t *testing.T) {
	t.Parallel()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var owners []string
	store.OnChange(func(owner string) { owners = append(owners, owner) })
	store.OnChange(nil)
	ctx := t.Context()
	if err := store.ForUser("sub-a").PutPreset(ctx, presetOf("preset-a", "sub-a")); err != nil {
		t.Fatal(err)
	}
	if err := store.ForUser("sub-b").DeletePreset(ctx, "preset-a"); !errors.Is(err, application.ErrNotFound) {
		t.Fatal(err)
	}
	if err := store.ForUser("sub-a").DeletePreset(ctx, "preset-a"); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSeatMap(ctx, seatMapOf("auditorium-1")); err != nil {
		t.Fatal(err)
	}
	if want := []string{"sub-a", "sub-a", ""}; !slices.Equal(owners, want) {
		t.Fatalf("changes = %q, want %q", owners, want)
	}
}

func TestLegacyRecordsMoveToTheNamedPersonOnce(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	store, err := Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	// What a single-user Cineko wrote: records of "local", one of nobody,
	// and the settings file.
	for _, put := range []func() error{
		func() error { return store.PutPreset(ctx, presetOf("preset-1", LegacyUserID)) },
		func() error { return store.PutMonitor(ctx, monitorOf("monitor-1", LegacyUserID)) },
		func() error { return store.PutReservation(ctx, reservationOf("reservation-1", "")) },
		func() error { return store.PutAppEvent(ctx, eventOf("event-1", LegacyUserID, time.Now())) },
		func() error { return store.PutPreset(ctx, presetOf("preset-other", "sub-b")) },
		func() error {
			return store.PutSettings(ctx, clientpb.Settings_builder{Webhooks: []*clientpb.WebhookTarget{
				clientpb.WebhookTarget_builder{Id: proto.String("legacy-hook")}.Build(),
			}}.Build(), 0)
		},
	} {
		if err := put(); err != nil {
			t.Fatal(err)
		}
	}
	if owners := store.ActiveMonitorOwners(ctx); len(owners) != 0 {
		t.Fatalf("legacy monitors counted as somebody's: %v", owners)
	}
	// Before the migration nobody signed in sees the legacy records.
	if presets, _ := store.ForUser("sub-a").ListPresetsByUser(ctx, "sub-a"); len(presets) != 0 {
		t.Fatalf("legacy presets visible before migration: %v", presets)
	}
	if _, err := store.MigrateLegacyOwner(ctx, LegacyUserID); err == nil {
		t.Fatal("legacy data was given to the legacy owner")
	}

	result, err := store.MigrateLegacyOwner(ctx, "sub-a")
	if err != nil || result.Records != 4 || !result.Settings {
		t.Fatalf("migration = %+v, %v", result, err)
	}
	again, err := store.MigrateLegacyOwner(ctx, "sub-a")
	if err != nil || again.Records != 0 || again.Settings {
		t.Fatalf("second migration = %+v, %v", again, err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "state", "settings.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy settings file still in place: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "state", legacySettingsMigrated)); err != nil {
		t.Fatalf("legacy settings were not kept aside: %v", err)
	}

	// The move is on disk: a restarted server finds the records with their
	// ids and revisions, now the person's, and bob's untouched.
	reopened, err := Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	alice := reopened.ForUser("sub-a")
	for name, get := range map[string]func(string) (*clientpb.Resource, error){
		"preset-1":      func(id string) (*clientpb.Resource, error) { return alice.GetPreset(ctx, id) },
		"monitor-1":     func(id string) (*clientpb.Resource, error) { return alice.GetMonitor(ctx, id) },
		"reservation-1": func(id string) (*clientpb.Resource, error) { return alice.GetReservation(ctx, id) },
	} {
		if value, err := get(name); err != nil || value.GetIdentity().GetRevision() != 1 {
			t.Errorf("migrated %s = %v, %v", name, value, err)
		}
	}
	if events, err := alice.ListAppEvents(ctx, "sub-a", 0); err != nil || len(events) != 1 {
		t.Fatalf("migrated events = %v, %v", events, err)
	}
	if value, err := alice.GetPreset(ctx, "preset-other"); !errors.Is(err, application.ErrNotFound) || value != nil {
		t.Fatalf("bob's preset moved: %v", err)
	}
	settings := &clientpb.Settings{}
	if _, err := alice.GetSettings(ctx, settings); err != nil || settings.GetWebhooks()[0].GetId() != "legacy-hook" {
		t.Fatalf("migrated settings = %v, %v", settings, err)
	}
	if owners := reopened.ActiveMonitorOwners(ctx); !slices.Equal(owners, []string{"sub-a"}) {
		t.Fatalf("active monitor owners = %v", owners)
	}
	all, err := reopened.ListAllPresets(ctx)
	if err != nil || len(all) != 2 {
		t.Fatalf("all presets = %v, %v", all, err)
	}
}

func TestLegacySettingsDoNotReplaceThePersonsOwn(t *testing.T) {
	t.Parallel()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.PutSettings(ctx, clientpb.Settings_builder{}.Build(), 0); err != nil {
		t.Fatal(err)
	}
	seedPerson(t, store.ForUser("sub-a"), "a")
	result, err := store.MigrateLegacyOwner(ctx, "sub-a")
	if err != nil || result.Settings {
		t.Fatalf("migration = %+v, %v", result, err)
	}
	settings := &clientpb.Settings{}
	if _, err := store.ForUser("sub-a").GetSettings(ctx, settings); err != nil || settings.GetWebhooks()[0].GetId() != "hook-a" {
		t.Fatalf("the person's settings = %v, %v", settings, err)
	}
	if _, err := store.MigrateLegacyOwner(ctx, " "); err == nil {
		t.Fatal("legacy data was given to nobody")
	}
}

func seatMapOf(auditoriumID string) *seatmappb.Snapshot {
	return seatmappb.Snapshot_builder{AuditoriumId: &auditoriumID}.Build()
}
