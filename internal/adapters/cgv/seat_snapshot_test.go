package cgv

import (
	"slices"
	"strings"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"github.com/cineko-org/client/internal/domain"
)

func TestParseSeatSnapshotUsesSaleYNAndStatusForAvailability(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.August, 9, 20, 40, 0, 0, time.FixedZone("KST", 9*60*60))
	snapshot, err := parseSeatSnapshot([]byte(seatSnapshotFixture), "auditorium-1", now)
	if err != nil {
		t.Fatalf("parseSeatSnapshot() error = %v", err)
	}
	if len(snapshot.Seats) != 3 || len(snapshot.Live) != 3 {
		t.Fatalf("seat counts = %d/%d, want 3/3", len(snapshot.Seats), len(snapshot.Live))
	}

	available := liveSeatByLabel(snapshot.Live, "A19")
	if !available.Available {
		t.Fatal("A19 should be available when seatSaleYn=Y and seatStusCd=00")
	}
	held := liveSeatByLabel(snapshot.Live, "A22")
	if held.Available || held.StatusCode != "04" {
		t.Fatalf("A22 = %+v, want a held and unavailable seat", held)
	}
	sold := liveSeatByLabel(snapshot.Live, "B1")
	if sold.Available {
		t.Fatal("B1 should not be available")
	}
}

func TestSeatLayoutHashIgnoresAvailabilityAndProviderOrdering(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.August, 9, 20, 40, 0, 0, time.UTC)
	baseline, err := parseSeatSnapshot([]byte(seatSnapshotFixture), "auditorium-1", now)
	if err != nil {
		t.Fatalf("parse baseline seat snapshot: %v", err)
	}
	availabilityChanged := strings.ReplaceAll(seatSnapshotFixture, `"seatSaleYn":"Y"`, `"seatSaleYn":"N"`)
	availabilityChanged = strings.ReplaceAll(availabilityChanged, `"seatStusCd":"00"`, `"seatStusCd":"04"`)
	changed, err := parseSeatSnapshot([]byte(availabilityChanged), "auditorium-1", now.Add(time.Minute))
	if err != nil {
		t.Fatalf("parse changed seat snapshot: %v", err)
	}
	if baseline.Hash != changed.Hash {
		t.Fatalf("availability changed layout hash: %s != %s", baseline.Hash, changed.Hash)
	}

	reordered := baseline
	reordered.Seats = slices.Clone(baseline.Seats)
	reordered.Zones = slices.Clone(baseline.Zones)
	slices.Reverse(reordered.Seats)
	slices.Reverse(reordered.Zones)
	hash, err := canonicalLayoutHash(reordered)
	if err != nil {
		t.Fatalf("hash reordered layout: %v", err)
	}
	if hash != baseline.Hash {
		t.Fatalf("provider ordering changed layout hash: %s != %s", hash, baseline.Hash)
	}
}

func TestLiveSeatObservationKeepsLayoutWhenNoSeatIsAvailable(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.August, 9, 20, 40, 0, 0, time.UTC)
	unavailable := strings.ReplaceAll(seatSnapshotFixture, `"seatSaleYn":"Y"`, `"seatSaleYn":"N"`)
	snapshot, err := parseSeatSnapshot([]byte(unavailable), "auditorium-1", now)
	if err != nil {
		t.Fatalf("parse unavailable snapshot: %v", err)
	}
	layout := seatSnapshotProto(snapshot, "auditorium-1")
	observation := liveSeatObservationProto(layout, "showtime-1", snapshot.Live)
	if err := protovalidate.Validate(observation); err != nil {
		t.Fatalf("validate zero-seat observation: %v", err)
	}
	if len(observation.GetLayout().GetLayout().GetSeats()) == 0 {
		t.Fatal("zero availability discarded the layout")
	}
	if got := len(observation.GetAvailability().GetAvailableSeats()); got != 0 {
		t.Fatalf("available seats = %d, want 0", got)
	}
	if observation.GetAvailability().GetLayoutHash() != observation.GetLayout().GetLayoutHash() {
		t.Fatal("layout and availability revisions diverged")
	}
}

func TestParseSeatSnapshotPreservesLayoutSemantics(t *testing.T) {
	t.Parallel()

	snapshot, err := parseSeatSnapshot([]byte(seatSnapshotFixture), "auditorium-1", time.Now())
	if err != nil {
		t.Fatalf("parseSeatSnapshot() error = %v", err)
	}
	seat := seatByLabel(snapshot.Seats, "A19")
	if seat.Type != domain.SeatTypeWheelchair {
		t.Fatalf("A19 type = %q, want wheelchair", seat.Type)
	}
	if seat.ZoneName != "Light존" || seat.SaleFormName != "이동식" || !seat.RightAisle {
		t.Fatalf("A19 layout metadata = %+v", seat)
	}
	if seat.X <= 0.40 || seat.X >= 0.45 || seat.Y <= 0 || seat.Y >= 0.1 {
		t.Fatalf("A19 normalized position = %.4f,%.4f", seat.X, seat.Y)
	}
	if len(snapshot.Zones) != 2 || snapshot.Zones[1].Capacity != 2 {
		t.Fatalf("zones = %+v", snapshot.Zones)
	}
	if len(snapshot.Blocks) != 1 || snapshot.Blocks[0].KindName != "입구" {
		t.Fatalf("blocks = %+v", snapshot.Blocks)
	}
	if snapshot.Hash == "" {
		t.Fatal("snapshot hash should be recorded")
	}
}

func TestParseSeatSnapshotDoesNotTreatBookingCapacityAsPhysicalSeatCount(t *testing.T) {
	t.Parallel()
	body := strings.Replace(seatSnapshotFixture, `"stcnt":3`, `"stcnt":2`, 1)
	snapshot, err := parseSeatSnapshot([]byte(body), "auditorium-1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Seats) != 3 {
		t.Fatalf("physical seat count = %d", len(snapshot.Seats))
	}
}

func TestIntersectAvailabilityTrustsADisabledButtonOnlyForOneOrTwoSeats(t *testing.T) {
	t.Parallel()

	live := []domain.LiveSeat{
		{Label: "D3", Available: true},
		{Label: "D5", Available: true},  // middle of five free seats, disabled until an end pair is chosen
		{Label: "D8", Available: false}, // sold
		{Label: "D9", Available: true},  // offered by the snapshot, absent from the seat map
	}
	raw := []rawSeat{
		{Label: "D3", Disabled: false},
		{Label: "D5", Disabled: true},
		{Label: "D8", Disabled: true},
	}
	for partySize, want := range map[int]struct{ available, source string }{
		1: {"D3", "cgv-seat-snapshot+enabled-button"},
		2: {"D3", "cgv-seat-snapshot+enabled-button"},
		3: {"D3,D5", "cgv-seat-snapshot+seat-button"},
		4: {"D3,D5", "cgv-seat-snapshot+seat-button"},
	} {
		result := intersectAvailability(live, raw, partySize)
		var available []string
		for _, seat := range result {
			if seat.Available {
				available = append(available, seat.Label)
			}
		}
		if strings.Join(available, ",") != want.available || result[0].Source != want.source {
			t.Fatalf("party of %d: available = %v from %q, want %s from %q",
				partySize, available, result[0].Source, want.available, want.source)
		}
	}
	if live[1].Source != "" {
		t.Fatal("the snapshot's own seats were modified")
	}
}

func liveSeatByLabel(seats []domain.LiveSeat, label string) domain.LiveSeat {
	for _, seat := range seats {
		if seat.Label == label {
			return seat
		}
	}
	return domain.LiveSeat{}
}

func seatByLabel(seats []domain.Seat, label string) domain.Seat {
	for _, seat := range seats {
		if seat.Label == label {
			return seat
		}
	}
	return domain.Seat{}
}

const seatSnapshotFixture = `{
  "statusCode": 0,
  "resultMsg": "Success",
  "data": {
    "items": [{
      "sbord": {"xcoordStartVal":"0000","ycoordStartVal":"0000","xcoordEndVal":"0101","ycoordEndVal":"0035","stcnt":3},
      "salfrms": [
        {"seatSalfrmCd":"01","seatSalfrmNm":"일반"},
        {"seatSalfrmCd":"04","seatSalfrmNm":"이동식"}
      ],
      "szones": [
        {"szoneNo":"01001","szoneNm":"일반존","szoneKindCd":"01","szoneKindNm":"일반","xcoordStartVal":"0001","ycoordStartVal":"0005","xcoordEndVal":"0099","ycoordEndVal":"0033","maxNopsn":"1"},
        {"szoneNo":"02001","szoneNm":"Light존","szoneKindCd":"02","szoneKindNm":"Light존","xcoordStartVal":"0007","ycoordStartVal":"0001","xcoordEndVal":"0093","ycoordEndVal":"0005","maxNopsn":"2"}
      ],
      "sblcks": [
        {"sblckNo":"01001","sblckNm":"입구","sblckKindCd":"01","sblckKindNm":"입구","xcoordStartVal":"0067","ycoordStartVal":"0000","xcoordEndVal":"0068","ycoordEndVal":"0001"}
      ],
      "seats": [
        {"seatLocNo":"1","seatRowNm":"A","seatNo":"19","stkndCd":"01","stkndNm":"일반석","szoneNm":"Light존","szoneKindNm":"Light존","seatSalfrmCd":"04","seatStusCd":"00","seatStusNm":"미정","seatSaleYn":"Y","xcoordStartVal":"0041","ycoordStartVal":"0001","xcoordEndVal":"0043","ycoordEndVal":"0003","leftPwayYn":"N","rghtPwayYn":"Y"},
        {"seatLocNo":"2","seatRowNm":"A","seatNo":"22","stkndCd":"01","stkndNm":"일반석","szoneNm":"Light존","szoneKindNm":"Light존","seatSalfrmCd":"04","seatStusCd":"04","seatStusNm":"진행","seatSaleYn":"N","xcoordStartVal":"0047","ycoordStartVal":"0001","xcoordEndVal":"0049","ycoordEndVal":"0003","leftPwayYn":"Y","rghtPwayYn":"N"},
        {"seatLocNo":"3","seatRowNm":"B","seatNo":"1","stkndCd":"01","stkndNm":"일반석","szoneNm":"일반존","szoneKindNm":"일반","seatSalfrmCd":"01","seatStusCd":"01","seatStusNm":"판매","seatSaleYn":"N","xcoordStartVal":"0001","ycoordStartVal":"0005","xcoordEndVal":"0003","ycoordEndVal":"0007","leftPwayYn":"Y","rghtPwayYn":"N"}
      ]
    }]
  }
}`
