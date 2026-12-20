package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"

	"github.com/cineko-org/client/internal/application"
	"github.com/cineko-org/client/internal/logging"
)

// openingStore is what the opening statistics need from the local store.
type openingStore interface {
	application.OpeningJournal
	// ListAllPresets lists everyone's seat presets.
	ListAllPresets(context.Context) ([]*clientpb.Resource, error)
	GetTheater(context.Context, string) (*catalogpb.Theater, error)
}

// loadShowtimeOpenings reads the opening history. When it cannot be read the
// statistics stop, and scanning and booking go on. A survey list that was
// never chosen starts with the theaters of everyone's seat presets.
func loadShowtimeOpenings(ctx context.Context, store openingStore) *application.ShowtimeOpenings {
	openings := application.NewShowtimeOpenings(store, time.Now)
	if err := openings.Load(ctx); err != nil {
		logging.ErrorUnexpected(ctx, "scanner.openings.load.failed", "schedule_collection", "load_showtime_openings",
			"readable opening journal", "journal unreadable; openings are not recorded", err)
		return openings
	}
	if openings.SurveyTheaters() != nil {
		return openings
	}
	presets, err := store.ListAllPresets(ctx)
	if err != nil {
		logging.WarnUnexpected(ctx, "scanner.openings.survey.seed.failed", "schedule_collection", "seed_survey_theaters",
			"preset theaters listed", "presets unreadable; no theater is surveyed", "error", err.Error())
		return openings
	}
	theaters := []string{}
	for _, resource := range presets {
		theaterID := resource.GetPreset().GetTheaterId()
		if theaterID != "" && len(theaters) < application.MaxSurveyTheaters && !slices.Contains(theaters, theaterID) {
			theaters = append(theaters, theaterID)
		}
	}
	if err := openings.SetSurveyTheaters(ctx, theaters); err != nil {
		logging.WarnUnexpected(ctx, "scanner.openings.survey.seed.failed", "schedule_collection", "seed_survey_theaters",
			"survey theaters saved", "save failed; no theater is surveyed", "error", err.Error())
	}
	return openings
}

// saveOpeningBaseline writes what the scanner saw since the baseline was
// last written, so a clean restart loses none of it.
func saveOpeningBaseline(ctx context.Context, openings *application.ShowtimeOpenings) {
	if err := openings.SaveBaseline(ctx); err != nil {
		logging.ErrorUnexpected(ctx, "scanner.openings.baseline.save.failed", "schedule_collection", "save_opening_baseline",
			"opening baseline written on shutdown", "the next run dates showtimes from an older baseline", err)
	}
}

// surveyTheaterSetter keeps only theaters of the catalog in the survey.
func surveyTheaterSetter(openings *application.ShowtimeOpenings, store openingStore) func(context.Context, []string) error {
	return func(ctx context.Context, theaterIDs []string) error {
		for _, theaterID := range theaterIDs {
			if _, err := store.GetTheater(ctx, theaterID); err != nil {
				if errors.Is(err, application.ErrNotFound) {
					return fmt.Errorf("%w: theater %q is not in the catalog", application.ErrInvalidSurvey, theaterID)
				}
				return err
			}
		}
		return openings.SetSurveyTheaters(ctx, theaterIDs)
	}
}
