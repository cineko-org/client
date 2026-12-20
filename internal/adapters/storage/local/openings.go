package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/cineko-org/client/internal/application"
)

// openingsFile holds the showtime opening history beside the catalog.
const openingsFile = "openings.json"

// LoadOpeningHistory reads the opening history. A history that was never
// written is empty.
func (store *Store) LoadOpeningHistory(context.Context) (application.OpeningHistory, error) {
	contents, err := os.ReadFile(filepath.Join(store.root, openingsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return application.OpeningHistory{}, nil
	}
	if err != nil {
		return application.OpeningHistory{}, err
	}
	if trimmed := bytes.TrimSpace(contents); len(trimmed) > 0 && trimmed[0] == '[' {
		return legacyOpeningHistory(trimmed)
	}
	var history application.OpeningHistory
	if err := json.Unmarshal(contents, &history); err != nil {
		return application.OpeningHistory{}, fmt.Errorf("decode %s: %w", openingsFile, err)
	}
	return history, nil
}

// legacyOpeningHistory reads the first journal, one record per showtime
// sighting. None of its records was ever dated, so only the start of
// tracking carries over.
func legacyOpeningHistory(contents []byte) (application.OpeningHistory, error) {
	var records []struct {
		FirstSeen time.Time `json:"firstSeen"`
	}
	if err := json.Unmarshal(contents, &records); err != nil {
		return application.OpeningHistory{}, fmt.Errorf("decode %s: %w", openingsFile, err)
	}
	var history application.OpeningHistory
	for _, record := range records {
		if history.TrackingSince.IsZero() || record.FirstSeen.Before(history.TrackingSince) {
			history.TrackingSince = record.FirstSeen
		}
	}
	return history, nil
}

// PutOpeningHistory replaces the opening history.
func (store *Store) PutOpeningHistory(_ context.Context, history application.OpeningHistory) error {
	contents, err := json.Marshal(history)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(store.root, openingsFile), contents)
}

// openingBaselineFile holds what the scanner has seen of the schedules, so
// that a restart does not hide the showtimes opened across it. It is
// written apart from the history, which grows with every opening, because
// it is rewritten about once a minute.
const openingBaselineFile = "opening-baseline.json"

// LoadOpeningBaseline reads the opening baseline. A baseline that was never
// written is the zero baseline.
func (store *Store) LoadOpeningBaseline(context.Context) (application.OpeningBaseline, error) {
	contents, err := os.ReadFile(filepath.Join(store.root, openingBaselineFile))
	if errors.Is(err, fs.ErrNotExist) {
		return application.OpeningBaseline{}, nil
	}
	if err != nil {
		return application.OpeningBaseline{}, err
	}
	var baseline application.OpeningBaseline
	if err := json.Unmarshal(contents, &baseline); err != nil {
		return application.OpeningBaseline{}, fmt.Errorf("decode %s: %w", openingBaselineFile, err)
	}
	return baseline, nil
}

// PutOpeningBaseline replaces the opening baseline.
func (store *Store) PutOpeningBaseline(_ context.Context, baseline application.OpeningBaseline) error {
	contents, err := json.Marshal(baseline)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(store.root, openingBaselineFile), contents)
}
