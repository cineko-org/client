package webui

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	localstore "github.com/cineko-org/client/internal/adapters/storage/local"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	"google.golang.org/protobuf/encoding/protojson"
)

// evidentAutomation is a payment browser whose pages prove what evidence says.
type evidentAutomation struct {
	*webPaymentAutomation
	evidence paymentEvidence
	failure  chan struct{}
	// offered is whether the page offers to hold the seats longer.
	offered  atomic.Bool
	accepted atomic.Int32
}

func (automation *evidentAutomation) ExtendHold() bool {
	if !automation.offered.Load() {
		return false
	}
	automation.accepted.Add(1)
	return true
}

func (automation *evidentAutomation) PaymentEvidence() (paid, lapsed, leftBooking bool) {
	return automation.evidence.paid, automation.evidence.lapsed, automation.evidence.leftBooking
}

func (automation *evidentAutomation) PaymentFailure() <-chan struct{} { return automation.failure }

// heldSeats is a person's server with seats held in one monitor, on the
// durable store that a restart reads again.
type heldSeats struct {
	dataDir   string
	store     *localstore.UserStore
	server    *Server
	clock     *movingClock
	published *webEventPublisher
	ids       *webAtomicIDs
	browser   *evidentAutomation
	closed    atomic.Int32
	// usedAt is the person's last input; zero while there was none.
	usedAt time.Time
	stop   context.CancelFunc
}

func holdSeats(t *testing.T) *heldSeats {
	t.Helper()
	held := &heldSeats{
		dataDir: t.TempDir(), clock: &movingClock{now: time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)}, ids: &webAtomicIDs{},
	}
	held.start(t)
	monitor := monitorProtoFixture("", "", "", nil, clientpb.MonitorState_builder{Triggered: clientpb.MonitorTriggered_builder{}.Build()}.Build(), "reservation")
	reservation := reservationProtoFixture("reservation", "user", monitor.GetId())
	if err := held.store.PutMonitor(t.Context(), resourceFromMonitor(monitor)); err != nil {
		t.Fatal(err)
	}
	if err := held.store.PutReservation(t.Context(), resourceFromReservation(reservation)); err != nil {
		t.Fatal(err)
	}
	held.browser = &evidentAutomation{
		webPaymentAutomation: &webPaymentAutomation{webProbeAutomation: &webProbeAutomation{}, closed: &held.closed},
		failure:              make(chan struct{}),
	}
	if !held.server.retainPaymentSession("monitor", resourceFromReservation(reservation), newLifetimeAutomation(held.browser, func() {})) {
		t.Fatal("the seats were not kept")
	}
	t.Cleanup(func() { closePaymentSession(held.server.removePaymentSession("monitor", nil)) })
	return held
}

// start opens the store and a server on it, as a new process does.
func (held *heldSeats) start(t *testing.T) {
	t.Helper()
	store, err := localstore.Open(held.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	held.store = store.ForUser("user")
	held.published = &webEventPublisher{}
	ctx, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)
	held.stop = stop
	loggedIn := true
	held.server = &Server{
		repository: held.store, userID: "user", rootContext: ctx, ids: held.ids, clock: held.clock, eventPublisher: held.published,
		tasks: make(map[string]*clientpb.WebUITaskState), paymentSessions: make(map[string]*paymentSession),
		factory: func(context.Context, bool, AutomationPurpose, string) (Automation, error) {
			return &webProbeAutomation{authenticated: &loggedIn}, nil
		},
	}
	held.server.SetPaymentAttendance(func(since time.Time) bool {
		return !held.usedAt.IsZero() && !held.usedAt.Before(since)
	})
}

func (held *heldSeats) session() *paymentSession {
	held.server.paymentMu.Lock()
	defer held.server.paymentMu.Unlock()
	return held.server.paymentSessions["monitor"]
}

func (held *heldSeats) monitor(t *testing.T) *clientpb.Monitor {
	t.Helper()
	resource, err := held.store.GetMonitor(t.Context(), "monitor")
	if err != nil {
		t.Fatal(err)
	}
	return resource.GetMonitor()
}

func (held *heldSeats) wantEvent(t *testing.T, kind, part string) {
	t.Helper()
	if len(held.published.events) != 1 || held.published.events[0].GetKind() != kind || !strings.Contains(held.published.events[0].GetMessage(), part) {
		t.Fatalf("external events = %v, want one %s with %q", held.published.events, kind, part)
	}
}

// Approving a payment in a phone app takes minutes in which the payment window
// receives no input.
func TestATouchedHoldKeepsItsWindowUntilTheSessionEnds(t *testing.T) {
	for name, evidence := range map[string]paymentEvidence{"seat page": {}, "payment page": {leftBooking: true}} {
		t.Run(name, func(t *testing.T) {
			held := holdSeats(t)
			held.browser.evidence = evidence
			session := held.session()
			held.usedAt = held.clock.Now().Add(110 * time.Second)
			held.clock.pass(unattendedHoldLimit)
			held.server.releaseUnattendedHold("monitor", session)
			held.server.followPayment("monitor", session)
			if held.session() != session || held.closed.Load() != 0 || len(held.published.events) != 0 {
				t.Fatalf("the window was closed %v after the last input", held.clock.Now().Sub(held.usedAt))
			}
			held.clock.pass(paymentSessionTTL - unattendedHoldLimit)
			held.server.expirePaymentSession("monitor", session)
			if held.session() != nil || held.closed.Load() != 1 {
				t.Fatal("the window outlasted the session")
			}
			held.wantEvent(t, "payment.expired", "")
		})
	}
}

func TestATouchedHoldResumesOnlyWhenNothingCanHaveBeenPaid(t *testing.T) {
	for name, test := range map[string]struct {
		evidence paymentEvidence
		end      func(*heldSeats, *paymentSession)
		pending  bool
	}{
		"session limit on the seat page":  {end: func(held *heldSeats, session *paymentSession) { held.server.expirePaymentSession("monitor", session) }, pending: true},
		"CGV says the seats are gone":     {evidence: paymentEvidence{lapsed: true}, end: func(held *heldSeats, session *paymentSession) { held.server.followPayment("monitor", session) }, pending: true},
		"seats gone after a payment page": {evidence: paymentEvidence{lapsed: true, leftBooking: true}, end: func(held *heldSeats, session *paymentSession) { held.server.followPayment("monitor", session) }},
		"session limit on a payment page": {evidence: paymentEvidence{leftBooking: true}, end: func(held *heldSeats, session *paymentSession) { held.server.expirePaymentSession("monitor", session) }},
	} {
		t.Run(name, func(t *testing.T) {
			held := holdSeats(t)
			held.server.countUnattendedHold("monitor")
			held.usedAt = held.clock.Now().Add(time.Minute)
			held.clock.pass(7 * time.Minute)
			held.browser.evidence = test.evidence
			test.end(held, held.session())
			state := held.monitor(t).GetState()
			if held.session() != nil || held.closed.Load() != 1 || (state.GetPending() != nil) != test.pending || (state.GetPaymentUnknown() != nil) == test.pending {
				t.Fatalf("closed %d times, monitor = %v, want pending=%t", held.closed.Load(), state, test.pending)
			}
			if (held.monitor(t).GetReservationId() == "") != test.pending {
				t.Fatalf("reservation = %q, want it kept only while its payment is unknown", held.monitor(t).GetReservationId())
			}
			held.wantEvent(t, "payment.expired", "")
			if held.server.countUnattendedHold("monitor") != 1 {
				t.Fatal("a hold a person dealt with still counts as ignored")
			}
		})
	}
}

func TestAnExtendedHoldWaitsLongerForThePerson(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		held := holdSeats(t)
		pass := func(duration time.Duration) {
			held.clock.pass(duration)
			time.Sleep(duration)
			synctest.Wait()
		}
		pass(3 * time.Minute)
		if held.browser.accepted.Load() != 0 || len(held.published.events) != 0 {
			t.Fatal("a hold was extended without an offer")
		}
		held.browser.offered.Store(true)
		pass(10 * time.Second)
		held.wantEvent(t, "monitor.completed", "12:08 전에 결제를 마치세요")
		// The page keeps being read, past the end of a hold that was not
		// extended.
		pass(unattendedHoldLimit + seatHoldExtension - 3*time.Minute - 20*time.Second)
		if held.browser.accepted.Load() != 1 || held.session() == nil {
			t.Fatalf("accepted %d offers, want one that keeps the hold", held.browser.accepted.Load())
		}
		held.wantEvent(t, "monitor.completed", "")
		pass(20 * time.Second)
		if held.session() != nil || held.monitor(t).GetState().GetPending() == nil {
			t.Fatal("an ignored hold outlasted its extension")
		}
	})
}

func TestAFinishedPaymentBooksTheMonitorAtOnce(t *testing.T) {
	held := holdSeats(t)
	session := held.session()
	held.server.followPayment("monitor", session)
	if held.session() != session || len(held.published.events) != 0 {
		t.Fatal("an unfinished payment ended the session")
	}
	held.clock.pass(2 * time.Minute)
	held.browser.evidence = paymentEvidence{paid: true, leftBooking: true}
	held.server.followPayment("monitor", session)
	resource, err := held.store.GetReservation(t.Context(), "reservation")
	if err != nil {
		t.Fatal(err)
	}
	reservation := resource.GetReservation()
	if held.session() != nil || held.closed.Load() != 1 || held.monitor(t).GetState().GetBooked() == nil || held.monitor(t).GetReservationId() != "reservation" ||
		reservation.GetBooked() == nil || !reservation.GetBookedAt().AsTime().Equal(held.clock.Now()) {
		t.Fatalf("monitor/reservation = %v/%v, want both booked", held.monitor(t), reservation)
	}
	held.wantEvent(t, "payment.completed", "예매가 완료")

	// Without a booking number CGV's list would be searched by title only.
	commit := true
	body, err := protojson.Marshal(clientpb.WebUIReservationCancellationRequest_builder{Reservation: reservation, Commit: &commit}.Build())
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	held.server.apiRoutes().ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/reservations/cancel",
		bytes.NewReader(body)))
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "booking_number_missing") {
		t.Fatalf("cancellation = %d/%s, want it refused", response.Code, response.Body.String())
	}
}

func TestHoldsOfAStoppedServerAreSettledAtTheNextStart(t *testing.T) {
	stopCleanly := func(held *heldSeats) {
		held.stop()
		held.server.closePaymentSessions()
	}
	for name, test := range map[string]struct {
		prepare func(*heldSeats)
		end     func(*heldSeats)
		// away is how long the server was down.
		away    time.Duration
		pending bool
		waiting bool
	}{
		"killed after the hold lapsed":         {end: func(*heldSeats) {}, away: 10 * time.Minute, pending: true},
		"stopped and started within the hold":  {end: stopCleanly, away: time.Minute, waiting: true},
		"stopped with a payment window in use": {end: stopCleanly, away: 10 * time.Minute, prepare: func(held *heldSeats) { held.usedAt = held.clock.Now() }},
		"killed with a payment window in use": {end: func(held *heldSeats) { held.server.followPayment("monitor", held.session()) }, away: 10 * time.Minute,
			prepare: func(held *heldSeats) { held.usedAt = held.clock.Now() }},
		"killed without a note about the hold": {end: func(held *heldSeats) { held.server.forgetUntouchedHold("monitor") }, away: 10 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			held := holdSeats(t)
			old := held.session()
			if test.prepare != nil {
				test.prepare(held)
			}
			test.end(held)
			held.stop()
			closePaymentSession(old)
			held.usedAt = time.Time{}
			held.clock.pass(test.away)
			held.start(t)
			held.server.recoverPaymentHolds(t.Context())
			state := held.monitor(t).GetState()
			if test.waiting {
				if state.GetTriggered() == nil || len(held.published.events) != 0 {
					t.Fatalf("monitor/events = %v/%v, want nothing before CGV gives the seats back", state, held.published.events)
				}
				held.clock.pass(6 * time.Minute)
				held.server.recoverPaymentHolds(t.Context())
				state = held.monitor(t).GetState()
			}
			if pending := test.pending || test.waiting; (state.GetPending() != nil) != pending || (state.GetPaymentUnknown() != nil) == pending {
				t.Fatalf("monitor = %v, want pending=%t", state, pending)
			}
			held.wantEvent(t, "payment.expired", "Cineko가 다시 시작되어")
			held.server.recoverPaymentHolds(t.Context())
			if len(held.published.events) != 1 {
				t.Fatalf("a settled hold was reported again: %v", held.published.events)
			}
		})
	}
}

func TestARetryBeforeTheHoldLapsesReplacesTheRecovery(t *testing.T) {
	held := holdSeats(t)
	session := held.session()
	held.stop()
	held.server.closePaymentSessions()
	held.start(t)
	if recovered, err := held.server.abandonPaymentSession(t.Context(), "monitor"); err != nil || !recovered {
		t.Fatalf("retry = %t, %v", recovered, err)
	}
	held.server.resumeInterruptedHold(t.Context(), "monitor", session)
	if len(held.published.events) != 0 || held.monitor(t).GetState().GetPending() == nil {
		t.Fatalf("events/monitor = %v/%v, want the person's own retry only", held.published.events, held.monitor(t))
	}
}

func TestStoppingTheServerDoesNotCountAsABrowserCrash(t *testing.T) {
	held := holdSeats(t)
	held.stop()
	close(held.browser.failure)
	time.Sleep(20 * time.Millisecond)
	if held.monitor(t).GetState().GetTriggered() == nil || len(held.published.events) != 0 {
		t.Fatalf("monitor/events = %v/%v, want the hold left to the next start", held.monitor(t), held.published.events)
	}
}

func TestStartSettlesInterruptedHolds(t *testing.T) {
	held := holdSeats(t)
	old := held.session()
	held.stop()
	closePaymentSession(old)
	held.clock.pass(time.Hour)
	held.start(t)
	held.server.Start(held.server.rootContext)
	if held.monitor(t).GetState().GetPending() == nil {
		t.Fatalf("monitor = %v, want it watching again", held.monitor(t))
	}
	held.wantEvent(t, "payment.expired", "같은 조건으로 다시 찾습니다")
	waitForAccount(t, held.server, func() bool { return held.server.account.GetAuthenticated() != nil })
}
