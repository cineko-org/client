package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"

	"github.com/cineko-org/client/internal/application"
)

type openingStoreFake struct {
	history    application.OpeningHistory
	loadErr    error
	putErr     error
	presets    []*clientpb.Resource
	presetsErr error
	theaterErr error

	baseline        application.OpeningBaseline
	baselineLoadErr error
	baselinePutErr  error
	baselinePuts    int
}

func (store *openingStoreFake) LoadOpeningHistory(context.Context) (application.OpeningHistory, error) {
	return store.history, store.loadErr
}

func (store *openingStoreFake) PutOpeningHistory(_ context.Context, history application.OpeningHistory) error {
	if store.putErr != nil {
		return store.putErr
	}
	store.history = history
	return nil
}

func (store *openingStoreFake) LoadOpeningBaseline(context.Context) (application.OpeningBaseline, error) {
	return store.baseline, store.baselineLoadErr
}

func (store *openingStoreFake) PutOpeningBaseline(_ context.Context, baseline application.OpeningBaseline) error {
	if store.baselinePutErr != nil {
		return store.baselinePutErr
	}
	store.baseline = baseline
	store.baselinePuts++
	return nil
}

func (store *openingStoreFake) ListAllPresets(context.Context) ([]*clientpb.Resource, error) {
	return store.presets, store.presetsErr
}

func (store *openingStoreFake) GetTheater(_ context.Context, id string) (*catalogpb.Theater, error) {
	if store.theaterErr != nil {
		return nil, store.theaterErr
	}
	if id == "missing" {
		return nil, application.ErrNotFound
	}
	return catalogpb.Theater_builder{Id: &id}.Build(), nil
}

func presetIn(theaterID string) *clientpb.Resource {
	return clientpb.Resource_builder{Preset: clientpb.Preset_builder{TheaterId: &theaterID}.Build()}.Build()
}

func TestAFirstRunSurveysThePresetTheaters(t *testing.T) {
	t.Parallel()
	store := &openingStoreFake{presets: []*clientpb.Resource{
		presetIn("yongsan"), presetIn("yongsan"), presetIn(""), presetIn("a"), presetIn("b"), presetIn("c"), presetIn("d"),
	}}
	openings := loadShowtimeOpenings(t.Context(), store)
	if got := openings.SurveyTheaters(); !slices.Equal(got, []string{"yongsan", "a", "b", "c"}) {
		t.Fatalf("survey theaters = %v", got)
	}

	// A chosen list, even an empty one, is kept.
	store.history.SurveyTheaterIDs = []string{}
	store.presets = []*clientpb.Resource{presetIn("other")}
	if got := loadShowtimeOpenings(t.Context(), store).SurveyTheaters(); got == nil || len(got) != 0 {
		t.Fatalf("survey theaters = %v, want the chosen empty list", got)
	}
}

func TestSurveySeedingFailuresLeaveTheStatisticsRunning(t *testing.T) {
	t.Parallel()
	for name, store := range map[string]*openingStoreFake{
		"unreadable history":  {loadErr: errors.New("unreadable")},
		"unreadable presets":  {presetsErr: errors.New("unreadable")},
		"unwritable history":  {putErr: errors.New("disk full"), presets: []*clientpb.Resource{presetIn("yongsan")}},
		"unreadable baseline": {baselineLoadErr: errors.New("unreadable"), presets: []*clientpb.Resource{presetIn("yongsan")}},
		"unwritable baseline": {baselinePutErr: errors.New("disk full"), presets: []*clientpb.Resource{presetIn("yongsan")}},
	} {
		if got := loadShowtimeOpenings(t.Context(), store).SurveyTheaters(); got != nil {
			t.Fatalf("%s: survey theaters = %v, want none", name, got)
		}
	}
}

func TestTheSurveyTakesOnlyCatalogTheaters(t *testing.T) {
	t.Parallel()
	store := &openingStoreFake{history: application.OpeningHistory{SurveyTheaterIDs: []string{}}}
	openings := loadShowtimeOpenings(t.Context(), store)
	set := surveyTheaterSetter(openings, store)
	if err := set(t.Context(), []string{"a", "missing"}); !errors.Is(err, application.ErrInvalidSurvey) {
		t.Fatalf("set with an unknown theater = %v", err)
	}
	store.theaterErr = errors.New("catalog unreadable")
	if err := set(t.Context(), []string{"a"}); err == nil || errors.Is(err, application.ErrInvalidSurvey) {
		t.Fatalf("set with an unreadable catalog = %v", err)
	}
	store.theaterErr = nil
	if err := set(t.Context(), []string{"a", "b"}); err != nil || !slices.Equal(openings.SurveyTheaters(), []string{"a", "b"}) {
		t.Fatalf("set = %v, survey = %v", err, openings.SurveyTheaters())
	}
}

func TestSurveyedTheatersTakeTurns(t *testing.T) {
	t.Parallel()
	if (&embeddedProbe{}).nextSurveyTheater(false) != "" {
		t.Fatal("a scanner without statistics surveyed a theater")
	}
	store := &openingStoreFake{history: application.OpeningHistory{SurveyTheaterIDs: []string{}}}
	openings := application.NewShowtimeOpenings(store, time.Now)
	if err := openings.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	embedded := &embeddedProbe{openings: openings}
	if embedded.nextSurveyTheater(false) != "" {
		t.Fatal("an empty survey list surveyed a theater")
	}
	if err := openings.SetSurveyTheaters(t.Context(), []string{"a", "b", "c"}); err != nil {
		t.Fatal(err)
	}
	turns := make([]string, 0, 25)
	for range 25 {
		turns = append(turns, embedded.nextSurveyTheater(false))
	}
	want := make([]string, 25)
	want[0], want[8], want[16], want[24] = "a", "b", "c", "a"
	if !slices.Equal(turns, want) {
		t.Fatalf("turns = %q", turns)
	}
	// A shorter list starts over instead of running past its end.
	if err := openings.SetSurveyTheaters(t.Context(), []string{"x"}); err != nil {
		t.Fatal(err)
	}
	for range surveyEvery - 1 {
		embedded.nextSurveyTheater(false)
	}
	// A survey that is due in a busy cycle is put off, not lost.
	if got := embedded.nextSurveyTheater(true); got != "" {
		t.Fatalf("a busy cycle surveyed %q", got)
	}
	if got := embedded.nextSurveyTheater(false); got != "x" {
		t.Fatalf("turn after shortening = %q", got)
	}
}

func TestShutdownSavesTheOpeningBaseline(t *testing.T) {
	t.Parallel()
	store := &openingStoreFake{history: application.OpeningHistory{SurveyTheaterIDs: []string{}}}
	openings := loadShowtimeOpenings(t.Context(), store)
	openings.FinishScan(application.ScheduleScan{TheaterID: "theater", StartedAt: time.Now()})
	saveOpeningBaseline(t.Context(), openings)
	if store.baselinePuts != 1 || len(store.baseline.Scans) != 1 {
		t.Fatalf("baseline writes = %d, baseline = %+v", store.baselinePuts, store.baseline)
	}
	store.baselinePutErr = errors.New("disk full")
	openings.FinishScan(application.ScheduleScan{TheaterID: "theater", StartedAt: time.Now()})
	saveOpeningBaseline(t.Context(), openings)

	unread := &openingStoreFake{baselineLoadErr: errors.New("unreadable")}
	saveOpeningBaseline(t.Context(), loadShowtimeOpenings(t.Context(), unread))
	if unread.baselinePuts != 0 {
		t.Fatal("shutdown wrote over an unreadable baseline")
	}
}
