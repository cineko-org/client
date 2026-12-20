package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	"google.golang.org/protobuf/proto"
)

// legacySettingsMigrated is what the legacy settings file is renamed to once
// its contents belong to a signed-in person. It is kept, not deleted, so the
// settings can still be read by hand.
const legacySettingsMigrated = "settings.json.migrated"

// LegacyMigration reports what MigrateLegacyOwner moved.
type LegacyMigration struct {
	// Records counts the presets, monitors, reservations, operations, and
	// events that changed owner.
	Records int
	// Settings tells whether the legacy settings moved.
	Settings bool
}

// MigrateLegacyOwner gives subject everything a single-user Cineko stored:
// the records owned by LegacyUserID or by nobody, and the legacy settings
// unless subject already has settings of their own. Records keep their id,
// revision, and file format; only the user_id of their body changes. A
// second run finds nothing left to move.
func (store *Store) MigrateLegacyOwner(ctx context.Context, subject string) (LegacyMigration, error) {
	subject = strings.TrimSpace(subject)
	result := LegacyMigration{}
	if subject == "" || subject == LegacyUserID {
		return result, errors.New("legacy data needs a signed-in person to belong to")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	for kind, records := range store.resources {
		for _, current := range records {
			if owner := resourceOwner(current); owner != "" && owner != LegacyUserID {
				continue
			}
			moved := proto.CloneOf(current)
			setResourceOwner(moved, subject)
			if err := store.writeResourceLocked(kind, moved); err != nil {
				return result, fmt.Errorf("move legacy %s: %w", kind, err)
			}
			result.Records++
		}
	}
	moved, err := store.migrateLegacySettingsLocked(subject)
	if err != nil {
		return result, err
	}
	result.Settings = moved
	if result.Records > 0 || result.Settings {
		store.signalChanged(subject)
	}
	return result, nil
}

func (store *Store) migrateLegacySettingsLocked(subject string) (bool, error) {
	legacy := store.settings
	if legacy == nil {
		return false, nil
	}
	own, err := store.userSettingsLocked(subject)
	if err != nil {
		return false, err
	}
	moved := false
	if own == nil {
		if err := writeProtoAtomic(store.userSettingsPath(subject), legacy); err != nil {
			return false, fmt.Errorf("move legacy settings: %w", err)
		}
		store.userSettings[subject] = legacy
		moved = true
	}
	legacyPath := filepath.Join(store.root, "settings.json")
	if err := os.Rename(legacyPath, filepath.Join(store.root, legacySettingsMigrated)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return moved, fmt.Errorf("retire legacy settings: %w", err)
	}
	store.settings = nil
	return moved, nil
}

// setResourceOwner writes owner into the user_id of the record's body.
func setResourceOwner(value *clientpb.Resource, owner string) {
	switch {
	case value.GetPreset() != nil:
		value.GetPreset().SetUserId(owner)
	case value.GetMonitor() != nil:
		value.GetMonitor().SetUserId(owner)
	case value.GetReservation() != nil:
		value.GetReservation().SetUserId(owner)
	case value.GetExternalOperation() != nil:
		value.GetExternalOperation().SetUserId(owner)
	case value.GetAppEvent() != nil:
		value.GetAppEvent().SetUserId(owner)
	}
}
