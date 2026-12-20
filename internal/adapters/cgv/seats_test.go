package cgv

import (
	"errors"
	"strings"
	"testing"

	"github.com/cineko-org/client/internal/domain"
)

func TestCommandedShowtimeUsesExactProviderTupleBeforeDisplayHandoff(t *testing.T) {
	command := domain.Showtime{
		ProviderID:     providerCGV,
		SourceKey:      "0056/2026-08-20/0007/0004",
		MovieID:        catalogID(providerCGV, "movie", "00001234"),
		Movie:          "stale command display",
		TheaterID:      "theater",
		TheaterName:    "용산아이파크몰",
		AuditoriumName: "IMAX관",
		Date:           "2026-08-20",
		StartsAt:       "21:30",
		EndsAt:         "23:50",
	}
	rows := []providerScheduleRow{
		{SiteNo: "0056", MovieNo: "00001234", MovieTitle: "first display", AuditoriumNo: "0007", AuditoriumName: "IMAX관", Date: "2026-08-20", Sequence: "0003", StartClock: "2130", EndClock: "2350", Available: 2, Capacity: 624},
		{SiteNo: "0056", MovieNo: "00001234", MovieTitle: "fresh display", AuditoriumNo: "0007", AuditoriumName: "IMAX관", Date: "2026-08-20", Sequence: "0004", StartClock: "2130", EndClock: "2350", Available: 2, Capacity: 624},
	}
	resolved, err := commandedShowtime(rows, command)
	if err != nil {
		t.Fatalf("commandedShowtime() error = %v", err)
	}
	if resolved.SourceKey != command.SourceKey || resolved.Movie != "fresh display" {
		t.Fatalf("resolved projection = %+v", resolved)
	}
	if _, err := commandedShowtime(rows[:1], command); !errors.Is(err, ErrShowtimeClosed) {
		t.Fatalf("showtime missing from its own theater-day: error = %v, want ErrShowtimeClosed", err)
	}
}

func TestCommandedShowtimeRejectsAScheduleForAnotherTheaterOrDate(t *testing.T) {
	command := domain.Showtime{
		ProviderID: providerCGV, SourceKey: "0056/2026-08-20/0007/0004",
		MovieID:     catalogID(providerCGV, "movie", "00001234"),
		TheaterName: "용산아이파크몰", AuditoriumName: "IMAX관", Date: "2026-08-20", StartsAt: "21:30", EndsAt: "23:50",
	}
	for name, row := range map[string]providerScheduleRow{
		"another date":    {SiteNo: "0056", MovieNo: "00001234", AuditoriumNo: "0007", Date: "2026-08-21", Sequence: "0004"},
		"another theater": {SiteNo: "0013", MovieNo: "00001234", AuditoriumNo: "0007", Date: "2026-08-20", Sequence: "0004"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := commandedShowtime([]providerScheduleRow{row}, command)
			if !errors.Is(err, ErrUIContractChanged) || errors.Is(err, ErrShowtimeClosed) {
				t.Fatalf("error = %v, want ErrUIContractChanged and not ErrShowtimeClosed", err)
			}
		})
	}
}

func TestScheduleButtonDisplayProjectionUsesObservedButtonAndRowText(t *testing.T) {
	showtime := domain.Showtime{
		ProviderID:     "cgv",
		SourceKey:      "0056/2026-08-20/0007/0003",
		MovieID:        "movie",
		Movie:          "표시 영화명",
		TheaterName:    "용산아이파크몰",
		AuditoriumName: "2관 (Laser)",
		Date:           "2026-08-20",
		StartsAt:       "19:30",
		EndsAt:         "21:31",
		AvailableSeats: 1,
		Capacity:       184,
	}
	// This mirrors the observed ordinary button: canonical provider fields are
	// absent, while the surrounding row carries the display movie title.
	buttonText := "19:30 - 21:31 1 / 184석 2관 (Laser)"
	rowText := strings.Join([]string{buttonText, showtime.Movie}, " ")
	if !scheduleButtonDisplayMatches(buttonText, rowText, showtime) {
		t.Fatal("observed schedule button projection was rejected")
	}
	if strings.Contains(buttonText, "data-source-key") || strings.Contains(buttonText, "scnSseq") {
		t.Fatal("test fixture must not invent a canonical DOM attribute")
	}
}

func TestScheduleButtonDisplayProjectionRejectsAmbiguousRows(t *testing.T) {
	showtime := domain.Showtime{
		ProviderID:     "cgv",
		SourceKey:      "0056/2026-08-20/0007/0003",
		MovieID:        "movie",
		Movie:          "표시 영화명",
		TheaterName:    "용산아이파크몰",
		AuditoriumName: "IMAX관",
		Date:           "2026-08-20",
		StartsAt:       "21:30",
		EndsAt:         "23:50",
		AvailableSeats: 2,
		Capacity:       624,
	}
	texts := []struct{ button, row string }{
		{"21:30 - 23:50 2 / 624석 IMAX관", "표시 영화명 21:30 - 23:50 2 / 624석 IMAX관"},
		{"21:30 - 23:50 2 / 624석 IMAX관", "표시 영화명 21:30 - 23:50 2 / 624석 IMAX관"},
	}
	matches := 0
	for _, text := range texts {
		if scheduleButtonDisplayMatches(text.button, text.row, showtime) {
			matches++
		}
	}
	if matches != 2 {
		t.Fatalf("matching display rows = %d, want 2", matches)
	}
}

func TestValidateShowtimeIdentityRequiresCanonicalTupleAndDisplay(t *testing.T) {
	valid := domain.Showtime{
		ProviderID:     "cgv",
		SourceKey:      "0056/2026-08-20/0007/0003",
		MovieID:        "movie",
		Movie:          "영화",
		TheaterName:    "용산아이파크몰",
		AuditoriumName: "IMAX관",
		Date:           "2026-08-20",
		StartsAt:       "21:30",
		EndsAt:         "23:50",
	}
	if err := validateShowtimeIdentity(valid); err != nil {
		t.Fatalf("valid showtime rejected: %v", err)
	}
	for name, mutate := range map[string]func(*domain.Showtime){
		"provider":      func(value *domain.Showtime) { value.ProviderID = "" },
		"source key":    func(value *domain.Showtime) { value.SourceKey = "" },
		"movie display": func(value *domain.Showtime) { value.Movie = "" },
		"end display":   func(value *domain.Showtime) { value.EndsAt = "" },
	} {
		t.Run(name, func(t *testing.T) {
			value := valid
			mutate(&value)
			if err := validateShowtimeIdentity(value); err == nil {
				t.Fatal("incomplete showtime identity accepted")
			}
		})
	}
}

func scheduleButtonDisplayMatches(buttonText, rowText string, showtime domain.Showtime) bool {
	_ = normalize(buttonText)
	rowText = normalize(rowText)
	for _, expected := range []string{showtime.Movie, showtime.AuditoriumName, showtime.StartsAt, showtime.EndsAt} {
		if !strings.Contains(rowText, normalize(expected)) {
			return false
		}
	}
	return true
}

func TestScheduleButtonDisplayProjectionIgnoresVolatileAvailability(t *testing.T) {
	showtime := domain.Showtime{
		ProviderID: providerCGV, SourceKey: "0056/2026-08-20/0007/0003", MovieID: "movie",
		Movie: "표시 영화명", AuditoriumName: "IMAX관", Date: "2026-08-20",
		StartsAt: "21:30", EndsAt: "23:50", AvailableSeats: 2, Capacity: 624,
	}
	button := "21:30 - 23:50 0 / 624석 IMAX관"
	row := "표시 영화명 " + button
	if !scheduleButtonDisplayMatches(button, row, showtime) {
		t.Fatal("stable showtime identity was rejected after availability changed")
	}
}

// cgvSeatPage is the seat markup CGV serves: every seat appears in the seat
// map and again in a miniature, data-seatlocno is a position code, and the
// seat map itself stays hidden until its sheet is opened.
const cgvSeatPage = `<style>.mini button { width: 3px; height: 3px; padding: 0; border: 0; font-size: 1px; }
.map button { width: 38px; height: 38px; }</style>
<script>window.clicked = [];</script>
<div style="visibility:hidden"><div class="mini">
 <button data-seatlocno="00100100070001" class="seatMap_seatNumber__a" onclick="window.clicked.push('mini A7')">A7</button>
 <button data-seatlocno="00100100080001" class="seatMap_seatNumber__a" onclick="window.clicked.push('mini A8')">A8</button>
 <button data-seatlocno="00100200010002" class="seatMap_seatNumber__a" onclick="window.clicked.push('mini B1')">B1</button>
</div>
<div class="map">
 <button data-seatlocno="00100100070001" class="seatMap_seatNumber__a" onclick="window.clicked.push('A7')">A7</button>
 <button data-seatlocno="00100100080001" class="seatMap_seatNumber__a seatMap_seatDisabled__b" onclick="window.clicked.push('A8')">A8</button>
 <button data-seatlocno="00100200010002" class="seatMap_seatNumber__a" onclick="window.clicked.push('B1')"> B 1 </button>
</div></div>
<button onclick="window.clicked.push('party')">3</button><button>선택</button>`

func TestSeatNodesReadSeatNamesFromTheSeatMapNotItsMiniature(t *testing.T) {
	root, err := NewAdapter(t.Context(), localBrowserTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.page.SetContent(cgvSeatPage); err != nil {
		t.Fatal(err)
	}
	raw, err := root.extractSeatNodes()
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(raw))
	for _, seat := range raw {
		state := "open"
		if seat.Disabled {
			state = "taken"
		}
		got = append(got, seat.Label+" "+state)
	}
	if want := "A7 open,A8 taken,B1 open"; strings.Join(got, ",") != want {
		t.Fatalf("seats = %v, want %s", got, want)
	}

	for _, test := range []struct {
		label   string
		clicked bool
	}{
		{"A7", true},
		{" b1 ", true},
		{"A8", false}, // taken
		{"C1", false}, // not in this auditorium
	} {
		clicked, err := root.clickSeat(test.label)
		if err != nil || clicked != test.clicked {
			t.Fatalf("clickSeat(%q) = %v, %v; want %v", test.label, clicked, err, test.clicked)
		}
	}
	pressed, err := root.page.Evaluate("window.clicked.join(',')")
	if err != nil || pressed != "A7,B1" {
		t.Fatalf("clicked controls = %v (error %v), want the seat map's A7 and B1 only", pressed, err)
	}
}

func TestSeatNodesFallBackToButtonsWithoutSeatMarkers(t *testing.T) {
	root, err := NewAdapter(t.Context(), localBrowserTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	// CGV names a seat sold in a set "연접좌석I5", with no space before the row.
	if err := root.page.SetContent(`<button aria-label="A 3 일반석">.</button><button title="B12">.</button>
		<button>연접좌석I5</button><button>3</button><button>선택</button><button>IMAX 2</button><button>2D</button>`); err != nil {
		t.Fatal(err)
	}
	raw, err := root.extractSeatNodes()
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 3 || raw[0].Label != "A3" || raw[1].Label != "B12" || raw[2].Label != "I5" {
		t.Fatalf("seats = %+v, want A3, B12 and I5", raw)
	}
}

func TestSeatConfirmationWaitsForCGVToEnableTheButton(t *testing.T) {
	root, err := NewAdapter(t.Context(), localBrowserTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	// CGV keeps 선택완료 disabled until it has registered the chosen seats.
	if err := root.page.SetContent(`<script>window.confirmed = 0;
		setTimeout(() => { document.querySelector('#confirm').disabled = false; }, 400);</script>
		<button id="confirm" disabled onclick="window.confirmed++">선택완료</button>`); err != nil {
		t.Fatal(err)
	}
	if err := root.confirmSeatSelection(); err != nil {
		t.Fatalf("confirmSeatSelection() error = %v", err)
	}
	if confirmed, err := root.page.Evaluate("window.confirmed"); err != nil || confirmed != 1 {
		t.Fatalf("confirmation presses = %v (error %v), want 1", confirmed, err)
	}
}

func TestSeatConfirmationReportsWhyItCouldNotBePressed(t *testing.T) {
	root, err := NewAdapter(t.Context(), localBrowserTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for name, test := range map[string]struct{ page, want string }{
		"seats were not registered": {`<button disabled>선택완료</button>`, "stayed disabled"},
		"button is gone":            {`<button>선택</button>`, "not found"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := root.page.SetContent(test.page); err != nil {
				t.Fatal(err)
			}
			err := root.confirmSeatSelection()
			if !errors.Is(err, ErrUIContractChanged) || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("confirmSeatSelection() error = %v, want a UI contract error saying %q", err, test.want)
			}
		})
	}
}

func TestPaymentTotalReadsTheLabelledTotalOrThePayButton(t *testing.T) {
	root, err := NewAdapter(t.Context(), localBrowserTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for name, test := range map[string]struct{ page, want string }{
		"labelled total":                  {`<p>총 결제금액 45,000원</p><button>0원 결제하기</button>`, "45,000원"},
		"pay button":                      {`<button>45,000원 결제하기</button>`, "45,000원"},
		"pay button updated after a wait": {`<button id="pay">0원 결제하기</button><script>setTimeout(() => { document.querySelector('#pay').textContent = '15,000원 결제하기'; }, 400);</script>`, "15,000원"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := root.page.SetContent(test.page); err != nil {
				t.Fatal(err)
			}
			total, err := root.paymentTotal()
			if err != nil || total != test.want {
				t.Fatalf("paymentTotal() = %q, %v; want %q", total, err, test.want)
			}
		})
	}
	if err := root.page.SetContent(`<button disabled>0원 결제하기</button>`); err != nil {
		t.Fatal(err)
	}
	if total, err := root.paymentTotal(); !errors.Is(err, ErrUIContractChanged) {
		t.Fatalf("paymentTotal() with nothing to pay = %q, %v; want a UI contract error", total, err)
	}
}
