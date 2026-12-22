package cgv

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	seatmappb "github.com/cineko-org/contracts/v3/gen/go/cineko/seatmap"
)

func availableLabels(observation *seatmappb.LiveSeatObservation) string {
	free := make(map[string]bool)
	for _, seat := range observation.GetAvailability().GetAvailableSeats() {
		free[seat.GetSeatId()] = true
	}
	var labels []string
	for _, seat := range observation.GetLayout().GetLayout().GetSeats() {
		if free[seat.GetId()] {
			labels = append(labels, seat.GetLabel())
		}
	}
	slices.Sort(labels)
	return strings.Join(labels, ",")
}

func TestALostHoldLeavesThePageReadyForOtherSeats(t *testing.T) {
	const message = `{"statusCode":4001,"statusMessage":"이미 선택된 좌석입니다."}`
	for name, test := range map[string]struct {
		status int
		body   string
		// price has CGV refuse at the price query, before any hold request.
		price bool
		fresh string
		asked int
	}{
		"refused by code":          {status: http.StatusOK, body: message, fresh: "B1", asked: 2},
		"refused by HTTP status":   {status: http.StatusConflict, body: message, fresh: "B1", asked: 2},
		"refused with the price":   {price: true, fresh: "A19,B1", asked: 2},
		"refused without a reason": {status: http.StatusOK, body: `{"statusCode":4001}`, asked: 1},
	} {
		t.Run(name, func(t *testing.T) {
			fake, root := newFakeCGV(t)
			fake.set(0, "1", fakeSeatAnswer{free: "B1"})
			showtime := fake.showtime(t, 0, "1")
			if _, err := root.openSeats(t.Context(), showtime, 1); err != nil {
				t.Fatal(err)
			}
			if test.price {
				if err := root.evaluate(`(() => { window.priceRefusal = '이미 판매된 좌석입니다.'; return true; })()`, nil); err != nil {
					t.Fatal(err)
				}
			} else {
				fake.holds = []fakeHoldAnswer{{status: test.status, body: test.body, showing: fake.dates[0] + "/1",
					seats: fakeSeatAnswer{taken: true, free: "B1"}}}
			}
			target := catalogpb.Showtime_builder{Id: &showtime.ID}.Build()
			_, err := root.PreparePayment(t.Context(), target, []string{"A19"})
			var refusal *seatRefusal
			if !errors.As(err, &refusal) || !refusal.SeatsLost() || !strings.Contains(err.Error(), "seats A19 are no longer selectable") {
				t.Fatalf("PreparePayment(A19) error = %v, want lost seats", err)
			}
			if !refusal.PageCleared() {
				t.Fatal("the page counts as unfit for another look")
			}
			if !test.price && !errors.Is(err, ErrSeatHoldRefused) {
				t.Fatalf("PreparePayment(A19) error = %v, want a refused hold", err)
			}
			if fresh := availableLabels(refusal.FreshSeats()); fresh != test.fresh {
				t.Fatalf("fresh seats = %q, want %q", fresh, test.fresh)
			}
			if _, asked := fake.counts(); len(asked) != test.asked {
				t.Fatalf("seat requests = %v, want %d: none of our own", asked, test.asked)
			}
			if state, err := root.readSeatChoice(); err != nil || state.Dialog != "" || len(state.Selected) != 0 {
				t.Fatalf("the page is left with %+v, %v; want no alert and no seat chosen", state, err)
			}
			started := time.Now()
			held, err := root.PreparePayment(t.Context(), target, []string{"B1"})
			if err != nil || held.GetTotalPrice() != "15,000원" {
				t.Fatalf("PreparePayment(B1) = %v, %v; want the next group held", held, err)
			}
			t.Logf("next group held in %s", time.Since(started).Round(time.Millisecond))
		})
	}
}

func TestSeatsThePageDoesNotOfferAreNotReportedAsLost(t *testing.T) {
	fake, root := newFakeCGV(t)
	showtime := fake.showtime(t, 0, "1")
	if _, err := root.openSeats(t.Context(), showtime, 1); err != nil {
		t.Fatal(err)
	}
	// An alert left on the page must not outlive the refusal it answers.
	if err := root.evaluate(`(() => { raiseAlert('안내', () => {}); return true; })()`, nil); err != nil {
		t.Fatal(err)
	}
	target := catalogpb.Showtime_builder{Id: &showtime.ID}.Build()
	_, err := root.PreparePayment(t.Context(), target, []string{"B1"})
	var refusal *seatRefusal
	if !errors.As(err, &refusal) || refusal.SeatsLost() || refusal.FreshSeats() != nil {
		t.Fatalf("PreparePayment(B1) error = %v, want a refusal that lost nothing", err)
	}
	if text := root.seatDialogText(); text != "" {
		t.Fatalf("alert %q is still open", text)
	}
	if _, asked := fake.counts(); len(asked) != 1 {
		t.Fatalf("seat requests = %v, want only the first", asked)
	}
}

func TestABrowserRefusedAfterALostHoldStopsTheTries(t *testing.T) {
	fake, root := newFakeCGV(t)
	showtime := fake.showtime(t, 0, "1")
	if _, err := root.openSeats(t.Context(), showtime, 1); err != nil {
		t.Fatal(err)
	}
	fake.holds = []fakeHoldAnswer{{status: http.StatusOK, body: `{"statusCode":4001,"statusMessage":"이미 선택된 좌석입니다."}`,
		showing: fake.dates[0] + "/1", seats: fakeSeatAnswer{status: http.StatusForbidden}}}
	_, err := root.PreparePayment(t.Context(), catalogpb.Showtime_builder{Id: &showtime.ID}.Build(), []string{"A19"})
	var refusal *seatRefusal
	if !errors.Is(err, ErrProviderAccessBlocked) || errors.As(err, &refusal) {
		t.Fatalf("error = %v, want the blocked browser and no try for other seats", err)
	}
}

// After a refused hold CGV clears the party size a render later than it
// answers, so a read in between still shows it chosen.
func TestAPartySizeThatIsClearedLateIsChosenAgain(t *testing.T) {
	fake, root := newFakeCGV(t)
	showtime := fake.showtime(t, 0, "1")
	if _, err := root.openSeats(t.Context(), showtime, 1); err != nil {
		t.Fatal(err)
	}
	if err := root.evaluate(`(() => {
		party = 1; free = []; draw();
		setTimeout(() => { free = ['A19']; clearChoice(); }, 250);
		return true;
	})()`, nil); err != nil {
		t.Fatal(err)
	}
	if err := root.readySeatPage(showtime.ID, []string{"A19"}); err != nil {
		t.Fatal(err)
	}
	state, err := root.readSeatChoice()
	if err != nil || !slices.Equal(state.Enabled, []string{"A19"}) {
		t.Fatalf("offered seats = %v, %v; want A19 for a party chosen again", state.Enabled, err)
	}
	if presses, err := root.page.Evaluate("window.partyPresses"); err != nil || presses != 1 {
		t.Fatalf("party size presses = %v (%v), want 1", presses, err)
	}
}

func TestALookLeavesThePageAloneForEveryPartySize(t *testing.T) {
	fake, root := newFakeCGV(t)
	fake.set(0, "1", fakeSeatAnswer{free: "B1"})
	for party := 1; party <= 3; party++ {
		selection, err := root.openSeats(t.Context(), fake.showtime(t, 0, "1"), party)
		if err != nil || freeLabels(selection) != "A19,B1" {
			t.Fatalf("party of %d: free = %s, %v; want A19,B1 from the data", party, freeLabels(selection), err)
		}
	}
	if presses, err := root.page.Evaluate("window.partyPresses || 0"); err != nil || presses != 0 {
		t.Fatalf("party size presses = %v (%v), want none before there are seats to press", presses, err)
	}
}

// A ticket limit is no lost race: CGV would refuse any other seats as well.
func TestAnAlertAboutTheAccountIsNotALostRace(t *testing.T) {
	fake, root := newFakeCGV(t)
	showtime := fake.showtime(t, 0, "1")
	if _, err := root.openSeats(t.Context(), showtime, 1); err != nil {
		t.Fatal(err)
	}
	if err := root.evaluate(`(() => { window.priceRefusal = '1인 최대 8매까지 예매할 수 있는 좌석입니다.'; return true; })()`, nil); err != nil {
		t.Fatal(err)
	}
	target := catalogpb.Showtime_builder{Id: &showtime.ID}.Build()
	_, err := root.PreparePayment(t.Context(), target, []string{"A19"})
	var refusal *seatRefusal
	if !errors.As(err, &refusal) || refusal.SeatsLost() || !errors.Is(err, ErrSeatAlert) || errors.Is(err, ErrSeatHoldRefused) || !refusal.PageCleared() {
		t.Fatalf("error = %v, want an alert that lost no race on a page that is clean again", err)
	}
	if _, err := root.openSeats(t.Context(), showtime, 1); err != nil || root.seatPath != seatPathSamePage {
		t.Fatalf("the next look went by %s: %v", root.seatPath, err)
	}
	// An alert that cannot be closed would be read as the answer to the next seats.
	if err := root.evaluate(`(() => { document.body.insertAdjacentHTML('beforeend', '<div role="dialog">처리 중</div>'); return true; })()`, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := root.PreparePayment(t.Context(), target, []string{"A19"}); !errors.As(err, &refusal) || refusal.PageCleared() {
		t.Fatalf("error = %v, want a page that is not clean", err)
	}
}

func TestAnAcceptedHoldWithoutAnAmountIsHandedOver(t *testing.T) {
	fake, root := newFakeCGV(t)
	showtime := fake.showtime(t, 0, "1")
	if _, err := root.openSeats(t.Context(), showtime, 1); err != nil {
		t.Fatal(err)
	}
	const alert = "이미 선택된 좌석입니다."
	if err := root.evaluate(`(() => {
		new MutationObserver(() => {
			const pay = [...document.querySelectorAll('button')].find(button => button.textContent.startsWith('15,000'));
			if (!pay) return;
			pay.remove();
			raiseAlert('`+alert+`', () => {});
		}).observe(root, {childList: true});
		return true;
	})()`, nil); err != nil {
		t.Fatal(err)
	}
	held, err := root.PreparePayment(t.Context(), catalogpb.Showtime_builder{Id: &showtime.ID}.Build(), []string{"A19"})
	if err != nil || held.GetTotalPrice() != "" || !slices.Equal(held.GetSeatLabels(), []string{"A19"}) || !root.preparedPayment {
		t.Fatalf("PreparePayment() = %v, %v; want the held seats without an amount", held, err)
	}
	if text := root.seatDialogText(); !strings.Contains(text, alert) {
		t.Fatalf("alert = %q, want it left to the person who pays", text)
	}
}
