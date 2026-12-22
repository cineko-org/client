package main

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/adapters/cgv"
	seatmappb "github.com/cineko-org/contracts/v3/gen/go/cineko/seatmap"
)

func refusal(answer string) error {
	return fmt.Errorf("seats J17,J18 are no longer selectable: %w with code -1 %q", cgv.ErrSeatHoldRefused, answer)
}

func observationWithFree(labels ...string) *seatmappb.LiveSeatObservation {
	layout, free := make([]*seatmappb.Seat, 0, 4), make([]*seatmappb.AvailableSeat, 0, len(labels))
	for _, label := range []string{"J17", "J18", "J19", "J20"} {
		layout = append(layout, seatmappb.Seat_builder{Id: new("id-" + label), Label: new(label)}.Build())
	}
	for _, label := range labels {
		free = append(free, seatmappb.AvailableSeat_builder{SeatId: new("id-" + label)}.Build())
	}
	return seatmappb.LiveSeatObservation_builder{
		Layout:       seatmappb.Snapshot_builder{Layout: seatmappb.Layout_builder{Seats: layout}.Build()}.Build(),
		Availability: seatmappb.AvailabilitySnapshot_builder{AvailableSeats: free}.Build(),
	}.Build()
}

func TestRepeatedlyRefusedHoldsStopTheClaims(t *testing.T) {
	var holds refusedHolds
	now, cause := time.Now(), refusal("처리할 수 없습니다.")
	showtimes := 0
	hold := func(at time.Time) refusedHold {
		showtimes++
		return refusedHold{at: at, showtimeID: strconv.Itoa(showtimes), labels: []string{"J17", "J18"}}
	}
	for range refusedHoldLimit - 1 {
		if err := holds.add(hold(now), cause); err != cause { //nolint:errorlint // The cause itself has to come back.
			t.Fatalf("a refused hold = %v, want only the refusal", err)
		}
	}
	// The window has passed for the first ones.
	now = now.Add(refusedHoldWindow)
	if err := holds.add(hold(now), cause); providerRefused(err) {
		t.Fatalf("old refusals still count: %v", err)
	}
	var err error
	for range refusedHoldLimit - 1 {
		err = holds.add(hold(now), cause)
	}
	if !providerRefused(err) || !strings.Contains(err.Error(), "처리할 수 없습니다.") {
		t.Fatalf("%d refused holds = %v, want the claims stopped with CGV's answer", refusedHoldLimit, err)
	}
	if strings.Contains(err.Error(), "no longer selectable") {
		t.Fatalf("%v reads like a lost seat, which has the worker press the next one", err)
	}
}

func TestOneShowtimeAloneDoesNotStopTheClaims(t *testing.T) {
	var holds refusedHolds
	for range 3 * refusedHoldLimit {
		if err := holds.add(refusedHold{at: time.Now(), showtimeID: "one"}, refusal("처리할 수 없습니다.")); providerRefused(err) {
			t.Fatal("refusals of one showtime stopped the claims of all")
		}
	}
	if len(holds.list) != refusedHoldsPerShowtime {
		t.Fatalf("one showtime counts %d times", len(holds.list))
	}
}

func TestSeatsSomeoneElseTookDoNotCountAsRefusals(t *testing.T) {
	hold := refusedHold{at: time.Now(), showtimeID: "one", labels: []string{"J17", "J18"}}
	var holds refusedHolds
	for range 2 * refusedHoldLimit {
		if err := holds.add(hold, refusal("이미 선택된 좌석입니다.")); providerRefused(err) {
			t.Fatal("CGV said that the seat was taken, and the claims stopped")
		}
	}
	// Without a clear answer the next look tells: one of the seats is gone.
	for range 2 * refusedHoldLimit {
		if err := holds.add(hold, refusal("")); providerRefused(err) {
			t.Fatal("lost races stopped the claims")
		}
		holds.compare("one", observationWithFree("J18", "J19"))
	}
	for look := range refusedHoldLimit {
		hold.showtimeID = []string{"one", "three", "four"}[look/2]
		err := holds.add(hold, refusal(""))
		holds.compare("two", observationWithFree())
		holds.compare("one", nil)
		holds.compare("one", observationWithFree("J17", "J18"))
		if providerRefused(err) != (look == refusedHoldLimit-1) {
			t.Fatalf("refusal %d of seats that stay free = %v", look+1, err)
		}
	}
	_ = holds.add(hold, refusal(""))
	if holds.clear(); len(holds.list) != 0 {
		t.Fatal("an accepted hold did not clear the account")
	}
}

func TestOnlyClearAnswersNameATakenSeat(t *testing.T) {
	for answer, want := range map[string]bool{
		"이미 선택된 좌석입니다.":             true,
		"다른 고객님이 결제 중인 좌석입니다.":      true,
		"이미 예매된 좌석이 있어 매수를 초과했습니다.": false,
		"1인 최대 8석까지 선택 가능한 좌석입니다.":  false,
		"이미 예매하신 내역이 있습니다.":         false,
		"CGV refused with HTTP 500": false,
	} {
		if got := cgv.NamesTakenSeat(answer); got != want {
			t.Errorf("%q names a taken seat = %t, want %t", answer, got, want)
		}
	}
	if got := refusalAnswer(fmt.Errorf("other")); got != "other" {
		t.Errorf("answer = %q", got)
	}
}

func TestOneLookCountsAsOneRefusal(t *testing.T) {
	automation := &bookingTabAutomation{}
	automation.beginLook()
	if !automation.firstRefusal() || automation.firstRefusal() {
		t.Fatal("several seat groups of one look count more than once")
	}
	automation.beginLook()
	if !automation.firstRefusal() {
		t.Fatal("the next look does not count")
	}
}
