package webui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/application"
	"github.com/cineko-org/client/internal/domain"
	"github.com/cineko-org/client/internal/testsupport/memoryrepo"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"
	seatmappb "github.com/cineko-org/contracts/v3/gen/go/cineko/seatmap"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type webPaymentAutomation struct {
	*webProbeAutomation
	closed          *atomic.Int32
	retained        *atomic.Int32
	presentationErr error
}

func (automation *webPaymentAutomation) PaymentPresentationError() error {
	return automation.presentationErr
}

func TestFailedWindowPresentationKeepsPaymentSessionAndWarnsUser(t *testing.T) {
	store := memoryrepo.New()
	server := &Server{repository: store, rootContext: t.Context(), ids: &webAtomicIDs{}, clock: webTestClock{time.Now()}}
	var closed, retained atomic.Int32
	automation := &webPaymentAutomation{webProbeAutomation: &webProbeAutomation{}, closed: &closed, retained: &retained, presentationErr: errors.New("window remained hidden")}
	user, id := "user", "reservation"
	resource := clientpb.Resource_builder{Reservation: clientpb.Reservation_builder{Id: &id, UserId: &user, Prepared: clientpb.ReservationPrepared_builder{}.Build()}.Build()}.Build()
	wrapped := &lifetimeAutomation{Automation: automation, cancel: func() {}}
	if !server.retainPaymentSession("monitor", resource, wrapped) {
		t.Fatal("display failure discarded the seat hold")
	}
	defer closePaymentSession(server.removePaymentSession("monitor", nil))
	if closed.Load() != 0 || retained.Load() != 1 {
		t.Fatal("display failure closed the retained browser")
	}
	events, err := store.ListAppEvents(t.Context(), user, 10)
	if err != nil || len(events) != 1 || events[0].GetAppEvent().GetKind() != "payment.window_not_visible" {
		t.Fatalf("missing user warning: %v/%v", events, err)
	}
}

func (*webPaymentAutomation) OpenSeatSelection(
	context.Context,
	*observationpb.SeatAvailabilityTask,
	int,
) (*seatmappb.LiveSeatObservation, error) {
	snapshot := seatMapSnapshot(domain.SeatMap{AuditoriumID: "auditorium", Seats: []domain.Seat{{
		Label: "H10", Row: "H", Number: 10, X: .5, Y: .5, Type: domain.SeatTypeStandard,
	}}})
	return gatewayLiveObservationForWeb(snapshot), nil
}

func gatewayLiveObservationForWeb(snapshot *seatmappb.Snapshot) *seatmappb.LiveSeatObservation {
	snapshot = proto.CloneOf(snapshot)
	auditoriumID := snapshot.GetAuditoriumId()
	snapshotID := "snapshot-web"
	layoutHash := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	capacity := int32(1)
	observedAt := timestamppb.New(time.Date(2026, time.August, 23, 8, 0, 0, 0, time.UTC))
	snapshot.SetId(snapshotID)
	snapshot.SetLayoutHash(layoutHash)
	snapshot.SetCapacity(capacity)
	snapshot.SetObservedAt(observedAt)
	for index, seat := range snapshot.GetLayout().GetSeats() {
		if seat.GetId() == "" {
			seat.SetId(fmt.Sprintf("seat-%d", index+1))
		}
		seat.SetAuditoriumId(auditoriumID)
	}
	showtimeID := "showtime"
	available := make([]*seatmappb.AvailableSeat, 0, len(snapshot.GetLayout().GetSeats()))
	for _, seat := range snapshot.GetLayout().GetSeats() {
		seatID := seat.GetId()
		available = append(available, seatmappb.AvailableSeat_builder{SeatId: &seatID}.Build())
	}
	availability := seatmappb.AvailabilitySnapshot_builder{
		ShowtimeId: &showtimeID, AuditoriumId: &auditoriumID,
		LayoutHash: &layoutHash, AvailableSeats: available, ObservedAt: observedAt,
	}.Build()
	return seatmappb.LiveSeatObservation_builder{Layout: snapshot, Availability: availability}.Build()
}

func (*webPaymentAutomation) PreparePayment(
	_ context.Context,
	showtime *catalogpb.Showtime,
	labels []string,
) (*clientpb.Reservation, error) {
	price := "20,000원"
	return clientpb.Reservation_builder{Showtime: showtime, SeatLabels: labels, TotalPrice: &price}.Build(), nil
}

func (automation *webPaymentAutomation) Close() { automation.closed.Add(1) }

func (automation *webPaymentAutomation) RetainPayment() error {
	if automation.retained != nil {
		automation.retained.Add(1)
	}
	return nil
}

func TestPreparedPaymentKeepsBrowserAndReusesMonitorOnRetry(t *testing.T) {
	ctx, cancelRoot := context.WithCancel(t.Context())
	defer cancelRoot()
	taskContext, cancelTask := context.WithCancel(ctx)
	store := memoryrepo.New()
	now := time.Date(2026, 8, 12, 20, 0, 0, 0, time.FixedZone("KST", 9*60*60))
	theater := domain.Theater{ID: "theater", Name: "용산"}
	auditorium := domain.Auditorium{ID: "auditorium", TheaterID: theater.ID, Name: "IMAX"}
	preset := presetProtoFixture(theater.ID, auditorium.ID, []string{"H10"})
	monitor := monitorProtoFixture(
		preset.GetId(), "movie_1", "영화", []string{"2026-08-20"},
		clientpb.MonitorState_builder{Pending: clientpb.MonitorPending_builder{}.Build()}.Build(), "",
	)
	seatMap := domain.SeatMap{
		AuditoriumID: auditorium.ID,
		Seats:        []domain.Seat{{ID: "seat", Label: "H10", Row: "H", Number: 10, X: 0.5, Y: 0.5, Type: domain.SeatTypeStandard}},
	}
	for _, put := range []func() error{
		func() error { return store.PutTheater(ctx, theaterProtoForTest(theater)) },
		func() error { return store.PutAuditorium(ctx, auditoriumToProto(auditorium)) },
		func() error { return store.PutPreset(ctx, resourceFromPreset(preset)) },
		func() error { return store.PutMonitor(ctx, resourceFromMonitor(monitor)) },
		func() error { return store.PutSeatMap(ctx, seatMapSnapshot(seatMap)) },
	} {
		if err := put(); err != nil {
			t.Fatal(err)
		}
	}
	var closed atomic.Int32
	var retained atomic.Int32
	var factoryCalls atomic.Int32
	var factoryDone <-chan struct{}
	automation := &webPaymentAutomation{
		webProbeAutomation: &webProbeAutomation{probes: &atomic.Int32{}}, closed: &closed, retained: &retained,
	}
	published := &webEventPublisher{}
	server := &Server{
		repository: store, rootContext: ctx, ids: &webAtomicIDs{}, clock: webTestClock{now},
		paymentSessions: make(map[string]*paymentSession), eventPublisher: published,
		factory: func(openContext context.Context, _ bool, _ AutomationPurpose, _ string) (Automation, error) {
			factoryCalls.Add(1)
			factoryDone = openContext.Done()
			return automation, nil
		},
	}
	server.SetRemoteLinks("http://cineko.home.test:8787/", " http://cineko.home.test:8787/browser/ ")
	if err := server.ExecuteAvailability(taskContext, monitor.GetId(), showtimeProtoForTest(domain.Showtime{
		ID: "showtime", ProviderID: "cgv", SourceKey: "0056/2026-08-20/0007/0003",
		MovieID: "movie_1", Movie: "영화", TheaterID: theater.ID, AuditoriumID: auditorium.ID,
		Date: "2026-08-20", StartsAt: "20:00", EndsAt: "22:00", AvailableSeats: 1, Capacity: 100,
	}), true); err != nil {
		t.Fatal(err)
	}
	const wantNotice = "좌석을 잡았습니다. CGV는 좌석을 약 5분만 잡아 둡니다. 20:05 전에 결제를 시작하세요.\n" +
		"영화 · 8월 20일(목) 20:00 · 용산 IMAX · 좌석 H10 · 20,000원\n" +
		"결제 화면: http://cineko.home.test:8787/browser/"
	if len(published.events) != 1 || published.events[0].GetKind() != "monitor.completed" ||
		published.events[0].GetSuccess() == nil || published.events[0].GetMessage() != wantNotice {
		t.Fatalf("published events = %v, want one seat notice:\n%s", published.events, wantNotice)
	}
	cancelTask()
	select {
	case <-factoryDone:
		t.Fatal("payment browser inherited execution cancellation")
	default:
	}
	if !server.hasPaymentSession(monitor.GetId()) || retained.Load() != 1 || closed.Load() != 0 {
		t.Fatalf("active/retained/closed = %t/%d/%d", server.hasPaymentSession(monitor.GetId()), retained.Load(), closed.Load())
	}
	if err := server.ExecuteAvailability(ctx, monitor.GetId(), showtimeProtoForTest(domain.Showtime{}), true); err != nil || factoryCalls.Load() != 1 {
		t.Fatalf("duplicate execution error/calls = %v/%d", err, factoryCalls.Load())
	}
	if len(published.events) != 1 {
		t.Fatalf("held seats were announced %d times, want once", len(published.events))
	}
	retainedMonitor, err := store.GetMonitor(ctx, monitor.GetId())
	if err != nil || retainedMonitor.GetMonitor().GetState().GetTriggered() == nil || retainedMonitor.GetMonitor().GetReservationId() == "" {
		t.Fatalf("retained monitor = %+v, %v", retainedMonitor, err)
	}
	reused, err := server.abandonPaymentSession(ctx, monitor.GetId())
	if err != nil || !reused || closed.Load() != 1 {
		t.Fatalf("abandon result/closed = %t/%v/%d", reused, err, closed.Load())
	}
	reactivated, err := store.GetMonitor(ctx, monitor.GetId())
	if err != nil || reactivated.GetMonitor().GetState().GetPending() == nil || reactivated.GetMonitor().GetReservationId() != "" {
		t.Fatalf("reactivated monitor = %+v, %v", reactivated, err)
	}
	reservation, err := store.GetReservation(ctx, retainedMonitor.GetMonitor().GetReservationId())
	if err != nil || reservation.GetReservation().GetPrepared() == nil {
		t.Fatalf("abandoned reservation = %+v, %v", reservation, err)
	}
}

func TestPaymentSessionExpirationClosesBrowserAndReactivatesMonitor(t *testing.T) {
	ctx := t.Context()
	store := memoryrepo.New()
	now := time.Date(2026, 8, 12, 20, 0, 0, 0, time.UTC)
	monitor := monitorProtoFixture(
		"", "", "", nil,
		clientpb.MonitorState_builder{Triggered: clientpb.MonitorTriggered_builder{}.Build()}.Build(), "reservation",
	)
	reservation := reservationProtoFixture("reservation", "user", monitor.GetId())
	if err := store.PutMonitor(ctx, resourceFromMonitor(monitor)); err != nil {
		t.Fatal(err)
	}
	if err := store.PutReservation(ctx, resourceFromReservation(reservation)); err != nil {
		t.Fatal(err)
	}
	var closed atomic.Int32
	server := &Server{
		repository: store, rootContext: ctx, ids: &webAtomicIDs{}, clock: webTestClock{now},
		paymentSessions: make(map[string]*paymentSession),
	}
	automation := &webPaymentAutomation{
		webProbeAutomation: &webProbeAutomation{probes: &atomic.Int32{}}, closed: &closed,
	}
	server.retainPaymentSession(monitor.GetId(), resourceFromReservation(reservation), automation)
	server.paymentMu.Lock()
	session := server.paymentSessions[monitor.GetId()]
	server.paymentMu.Unlock()
	server.expirePaymentSession(monitor.GetId(), session)
	if server.hasPaymentSession(monitor.GetId()) || closed.Load() != 1 {
		t.Fatalf("active/closed = %t/%d", server.hasPaymentSession(monitor.GetId()), closed.Load())
	}
	updatedMonitor, _ := store.GetMonitor(ctx, monitor.GetId())
	updatedReservation, _ := store.GetReservation(ctx, reservation.GetId())
	if updatedMonitor.GetMonitor().GetState().GetPaymentUnknown() == nil || updatedReservation.GetReservation().GetPrepared() == nil ||
		updatedMonitor.GetMonitor().GetReservationId() != reservation.GetId() {
		t.Fatalf("expired state = %+v / %+v", updatedMonitor, updatedReservation)
	}
	if err := server.ExecuteAvailability(ctx, monitor.GetId(), showtimeProtoForTest(domain.Showtime{}), true); !errors.Is(err, application.ErrSeatUnavailable) {
		t.Fatalf("unknown payment must not report a successful execution: %v", err)
	}
	events, err := store.ListAppEvents(ctx, monitor.GetUserId(), 10)
	if err != nil || len(events) != 1 || events[0].GetAppEvent().GetKind() != "payment.expired" || events[0].GetAppEvent().GetWarning() == nil {
		t.Fatalf("expiration events = %+v, %v", events, err)
	}
}

func TestHoldNobodyOpenedIsReleasedAndTheMonitorResumes(t *testing.T) {
	tests := []struct {
		name       string
		attendance func(time.Time) bool
		// earlier is how many holds in a row this monitor has already lost
		// to an absent person.
		earlier  int
		released bool
		stopped  bool
	}{
		{name: "nobody used the payment window", attendance: func(time.Time) bool { return false }, released: true},
		{name: "nobody used it for the second hold in a row", attendance: func(time.Time) bool { return false }, earlier: 1, released: true, stopped: true},
		{name: "somebody used the payment window", attendance: func(time.Time) bool { return true }},
		{name: "attendance cannot be known"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			store := memoryrepo.New()
			now := time.Date(2026, 12, 20, 21, 0, 0, 0, time.UTC)
			monitor := monitorProtoFixture(
				"", "", "", nil,
				clientpb.MonitorState_builder{Triggered: clientpb.MonitorTriggered_builder{}.Build()}.Build(), "reservation",
			)
			reservation := reservationProtoFixture("reservation", "user", monitor.GetId())
			if err := store.PutMonitor(ctx, resourceFromMonitor(monitor)); err != nil {
				t.Fatal(err)
			}
			if err := store.PutReservation(ctx, resourceFromReservation(reservation)); err != nil {
				t.Fatal(err)
			}
			var closed atomic.Int32
			var heldSince time.Time
			server := &Server{
				repository: store, rootContext: ctx, ids: &webAtomicIDs{}, clock: webTestClock{now},
				paymentSessions: make(map[string]*paymentSession),
			}
			if test.attendance != nil {
				server.SetPaymentAttendance(func(since time.Time) bool {
					heldSince = since
					return test.attendance(since)
				})
			}
			automation := &webPaymentAutomation{
				webProbeAutomation: &webProbeAutomation{probes: &atomic.Int32{}}, closed: &closed,
			}
			for range test.earlier {
				server.countUnattendedHold(monitor.GetId())
			}
			server.retainPaymentSession(monitor.GetId(), resourceFromReservation(reservation), automation)
			server.paymentMu.Lock()
			session := server.paymentSessions[monitor.GetId()]
			server.paymentMu.Unlock()
			t.Cleanup(func() { closePaymentSession(session) })

			server.releaseUnattendedHold(monitor.GetId(), session)

			if test.attendance != nil && !heldSince.Equal(now) {
				t.Errorf("attendance was asked since %v, want the moment the seats were held %v", heldSince, now)
			}
			updated, err := store.GetMonitor(ctx, monitor.GetId())
			if err != nil {
				t.Fatal(err)
			}
			events, err := store.ListAppEvents(ctx, monitor.GetUserId(), 10)
			if err != nil {
				t.Fatal(err)
			}
			if !test.released {
				if !server.hasPaymentSession(monitor.GetId()) || closed.Load() != 0 ||
					updated.GetMonitor().GetState().GetTriggered() == nil || len(events) != 0 {
					t.Fatalf("payment window was not kept: closed=%d monitor=%+v events=%+v", closed.Load(), updated, events)
				}
				return
			}
			if server.hasPaymentSession(monitor.GetId()) || closed.Load() != 1 {
				t.Fatalf("payment window open=%t closed=%d, want it closed once", server.hasPaymentSession(monitor.GetId()), closed.Load())
			}
			state := updated.GetMonitor().GetState()
			if updated.GetMonitor().GetReservationId() != "" || (state.GetPending() != nil) == test.stopped ||
				(state.GetStopped().GetReason() == unattendedStopReason) != test.stopped {
				t.Fatalf("monitor = %+v, want stopped=%t without the reservation", updated.GetMonitor(), test.stopped)
			}
			if len(events) != 1 || events[0].GetAppEvent().GetKind() != "payment.expired" || events[0].GetAppEvent().GetWarning() == nil {
				t.Fatalf("events = %+v, want one payment.expired warning", events)
			}
		})
	}
}

// revisingMonitors numbers every monitor write, as the durable store does.
type revisingMonitors struct{ *memoryrepo.Repository }

func (repository revisingMonitors) PutMonitor(ctx context.Context, value *clientpb.Resource) error {
	revision := int64(1)
	if current, err := repository.GetMonitor(ctx, value.GetIdentity().GetId()); err == nil {
		revision = current.GetIdentity().GetRevision() + 1
	}
	value.GetIdentity().SetRevision(revision)
	return repository.Repository.PutMonitor(ctx, value)
}

func TestDeletingAMonitorClosesItsOpenPaymentSession(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 8, 12, 20, 0, 0, 0, time.UTC)
	for name, test := range map[string]struct {
		revision int64
		status   int
		deleted  bool
	}{
		// Closing the session writes the monitor once more, which must not
		// make the caller's own delete look outdated.
		"revision the caller last saw":      {2, http.StatusOK, true},
		"revision from before another edit": {1, http.StatusConflict, false},
	} {
		t.Run(name, func(t *testing.T) {
			store := revisingMonitors{memoryrepo.New()}
			monitor := monitorProtoFixture(
				"", "", "", nil,
				clientpb.MonitorState_builder{Triggered: clientpb.MonitorTriggered_builder{}.Build()}.Build(), "reservation",
			)
			reservation := reservationProtoFixture("reservation", "user", monitor.GetId())
			for range 2 {
				if err := store.PutMonitor(ctx, resourceFromMonitor(monitor)); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.PutReservation(ctx, resourceFromReservation(reservation)); err != nil {
				t.Fatal(err)
			}
			var closed atomic.Int32
			server := &Server{
				repository: store, rootContext: ctx, ids: &webAtomicIDs{}, clock: webTestClock{now},
				paymentSessions: make(map[string]*paymentSession),
			}
			server.retainPaymentSession(monitor.GetId(), resourceFromReservation(reservation), &webPaymentAutomation{
				webProbeAutomation: &webProbeAutomation{probes: &atomic.Int32{}}, closed: &closed,
			})
			body := fmt.Sprintf(`{"mutation":{"commandId":"delete","expectedRevision":"%d"},"userId":%q,"kind":{"monitor":{}},"id":%q}`,
				test.revision, monitor.GetUserId(), monitor.GetId())
			response := httptest.NewRecorder()
			server.apiRoutes().ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodDelete, "/api/monitors", strings.NewReader(body)))
			if response.Code != test.status {
				t.Fatalf("delete status/body = %d/%s, want %d", response.Code, response.Body.String(), test.status)
			}
			_, err := store.GetMonitor(ctx, monitor.GetId())
			deleted := errors.Is(err, application.ErrNotFound)
			// A refused delete must leave the payment browser to the user.
			if deleted != test.deleted || server.hasPaymentSession(monitor.GetId()) == test.deleted || (closed.Load() == 1) != test.deleted {
				t.Fatalf("deleted/session open/browsers closed = %t/%t/%d, want deleted=%t with the session following it",
					deleted, server.hasPaymentSession(monitor.GetId()), closed.Load(), test.deleted)
			}
		})
	}
}

func TestRetryRecoversPersistedPaymentAttemptAfterAppRestart(t *testing.T) {
	ctx := t.Context()
	store := memoryrepo.New()
	monitor := monitorProtoFixture(
		"", "", "", nil,
		clientpb.MonitorState_builder{Triggered: clientpb.MonitorTriggered_builder{}.Build()}.Build(), "reservation",
	)
	reservation := reservationProtoFixture("reservation", "user", monitor.GetId())
	if err := store.PutMonitor(ctx, resourceFromMonitor(monitor)); err != nil {
		t.Fatal(err)
	}
	if err := store.PutReservation(ctx, resourceFromReservation(reservation)); err != nil {
		t.Fatal(err)
	}
	server := &Server{
		repository: store, clock: webTestClock{time.Date(2026, 8, 12, 20, 0, 0, 0, time.UTC)},
		paymentSessions: make(map[string]*paymentSession),
	}
	recovered, err := server.abandonPaymentSession(ctx, monitor.GetId())
	if err != nil || !recovered {
		t.Fatalf("recover persisted payment = %t, %v", recovered, err)
	}
	updatedMonitor, _ := store.GetMonitor(ctx, monitor.GetId())
	updatedReservation, _ := store.GetReservation(ctx, reservation.GetId())
	if updatedMonitor.GetMonitor().GetState().GetPending() == nil || updatedMonitor.GetMonitor().GetReservationId() != "" ||
		updatedReservation.GetReservation().GetPrepared() == nil {
		t.Fatalf("recovered state = %+v / %+v", updatedMonitor, updatedReservation)
	}
}
