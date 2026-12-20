package local

import (
	"context"
	"strings"
	"time"

	"github.com/cineko-org/client/internal/application"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	seatmappb "github.com/cineko-org/contracts/v3/gen/go/cineko/seatmap"
)

// UserStore is the part of the Store one signed-in person reaches. Their own
// presets, monitors, reservations, events, and settings are there; another
// person's records are not, and asking for one by id answers
// application.ErrNotFound, exactly like an id that never existed. The
// catalog, seat maps, and posters are shared.
type UserStore struct {
	store  *Store
	userID string
}

// ForUser returns the view of the store that belongs to userID.
func (store *Store) ForUser(userID string) *UserStore {
	return &UserStore{store: store, userID: strings.TrimSpace(userID)}
}

// UserID is the person this view belongs to.
func (view *UserStore) UserID() string { return view.userID }

func (view *UserStore) owns(userID string) bool {
	return view.userID != "" && strings.TrimSpace(userID) == view.userID
}

func (view *UserStore) GetSettings(ctx context.Context, output *clientpb.Settings) (int64, error) {
	return view.store.GetUserSettings(ctx, view.userID, output)
}

func (view *UserStore) PutSettings(ctx context.Context, input *clientpb.Settings, expectedRevision int64) error {
	return view.store.PutUserSettings(ctx, view.userID, input, expectedRevision)
}

func (view *UserStore) PutPreset(ctx context.Context, value *clientpb.Resource) error {
	return view.store.put(ctx, "presets", value, view.ownerOrNone())
}

func (view *UserStore) GetPreset(ctx context.Context, id string) (*clientpb.Resource, error) {
	return view.store.get(ctx, "presets", id, view.ownerOrNone())
}

func (view *UserStore) ListPresetsByUser(ctx context.Context, userID string) ([]*clientpb.Resource, error) {
	return view.list(ctx, "presets", userID)
}

func (view *UserStore) DeletePreset(ctx context.Context, id string) error {
	return view.store.delete(ctx, "presets", id, view.ownerOrNone())
}

func (view *UserStore) PutMonitor(ctx context.Context, value *clientpb.Resource) error {
	return view.store.put(ctx, "monitors", value, view.ownerOrNone())
}

func (view *UserStore) GetMonitor(ctx context.Context, id string) (*clientpb.Resource, error) {
	return view.store.get(ctx, "monitors", id, view.ownerOrNone())
}

func (view *UserStore) ListMonitorsByUser(ctx context.Context, userID string) ([]*clientpb.Resource, error) {
	return view.list(ctx, "monitors", userID)
}

func (view *UserStore) DeleteMonitor(ctx context.Context, id string) error {
	return view.store.delete(ctx, "monitors", id, view.ownerOrNone())
}

func (view *UserStore) PutReservation(ctx context.Context, value *clientpb.Resource) error {
	return view.store.put(ctx, "reservations", value, view.ownerOrNone())
}

func (view *UserStore) GetReservation(ctx context.Context, id string) (*clientpb.Resource, error) {
	return view.store.get(ctx, "reservations", id, view.ownerOrNone())
}

func (view *UserStore) ListReservationsByUser(ctx context.Context, userID string) ([]*clientpb.Resource, error) {
	return view.list(ctx, "reservations", userID)
}

func (view *UserStore) DeleteReservation(ctx context.Context, id string) error {
	return view.store.delete(ctx, "reservations", id, view.ownerOrNone())
}

func (view *UserStore) PutExternalOperation(ctx context.Context, value *clientpb.Resource) error {
	return view.store.put(ctx, "external-operations", value, view.ownerOrNone())
}

func (view *UserStore) PutAppEvent(ctx context.Context, value *clientpb.Resource) error {
	return view.store.put(ctx, "app-events", value, view.ownerOrNone())
}

func (view *UserStore) ListAppEvents(ctx context.Context, userID string, limit int) ([]*clientpb.Resource, error) {
	if !view.owns(userID) {
		return nil, application.ErrNotFound
	}
	return view.store.ListAppEvents(ctx, view.userID, limit)
}

func (view *UserStore) MarkAppEventsRead(ctx context.Context, userID string, at time.Time) error {
	if !view.owns(userID) {
		return application.ErrNotFound
	}
	return view.store.MarkAppEventsRead(ctx, view.userID, at)
}

func (view *UserStore) DeleteAppEvents(ctx context.Context, userID string) error {
	if !view.owns(userID) {
		return application.ErrNotFound
	}
	return view.store.DeleteAppEvents(ctx, view.userID)
}

// DeleteAppEventsBefore drops this person's events created before cutoff.
func (view *UserStore) DeleteAppEventsBefore(ctx context.Context, cutoff time.Time) error {
	if view.userID == "" {
		return application.ErrNotFound
	}
	return view.store.deleteAppEventsBefore(ctx, cutoff, view.userID)
}

func (*UserStore) RecoverInterruptedWork(context.Context, time.Time) ([]*clientpb.Resource, error) {
	return nil, nil
}

func (view *UserStore) list(ctx context.Context, kind, userID string) ([]*clientpb.Resource, error) {
	if !view.owns(userID) {
		return nil, application.ErrNotFound
	}
	return view.store.list(ctx, kind, view.userID)
}

// ownerOrNone is the owner the store must check. A view without a person
// checks against an owner nobody has, so it reaches no record.
func (view *UserStore) ownerOrNone() string {
	if view.userID == "" {
		return "\x00nobody"
	}
	return view.userID
}

// Shared data: the same for everyone.

func (view *UserStore) GetCatalog(ctx context.Context) (*catalogpb.CatalogIndex, error) {
	return view.store.GetCatalog(ctx)
}

func (view *UserStore) GetTheater(ctx context.Context, id string) (*catalogpb.Theater, error) {
	return view.store.GetTheater(ctx, id)
}

func (view *UserStore) ListTheaters(ctx context.Context) ([]*catalogpb.Theater, error) {
	return view.store.ListTheaters(ctx)
}

func (view *UserStore) GetAuditorium(ctx context.Context, id string) (*catalogpb.Auditorium, error) {
	return view.store.GetAuditorium(ctx, id)
}

func (view *UserStore) ListAuditoriumsByTheater(ctx context.Context, theaterID string) ([]*catalogpb.Auditorium, error) {
	return view.store.ListAuditoriumsByTheater(ctx, theaterID)
}

func (view *UserStore) GetSeatMap(ctx context.Context, auditoriumID string) (*seatmappb.Snapshot, error) {
	return view.store.GetSeatMap(ctx, auditoriumID)
}

func (view *UserStore) ResolveSeatMap(ctx context.Context, auditoriumID string) (*seatmappb.Resolution, error) {
	return view.store.ResolveSeatMap(ctx, auditoriumID)
}

func (view *UserStore) WatchSeatMap(ctx context.Context, auditoriumID string, consume func(*seatmappb.Resolution) error) error {
	return view.store.WatchSeatMap(ctx, auditoriumID, consume)
}

func (view *UserStore) SubmitLiveSeatObservation(
	ctx context.Context,
	observation *seatmappb.LiveSeatObservation,
) (*seatmappb.Snapshot, error) {
	return view.store.SubmitLiveSeatObservation(ctx, observation)
}

func (view *UserStore) GetMoviePoster(ctx context.Context, movieID string) (*application.MoviePoster, error) {
	return view.store.GetMoviePoster(ctx, movieID)
}

func (view *UserStore) CachedPosterMovieIDs() []string {
	return view.store.CachedPosterMovieIDs()
}
