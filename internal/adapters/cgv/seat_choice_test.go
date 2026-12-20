package cgv

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// cgvSeatRulesPage is one seat row that answers presses the way CGV's seat
// map was observed to on 2026-12-20, with parties of one and three in the
// Yongsan IMAX auditorium:
//
//   - While two or more seats are still to be chosen, a press takes the seat
//     and a neighbour. Which side joins differed between presses (A8 took A9,
//     D7 took D6), so leftFirst sets the side tried first. A seat with no
//     free neighbour is taken alone, and so is the last seat of the party.
//   - A choice that leaves a free seat alone between occupied ones is refused
//     while some seat of the same run of free seats has a choice that does
//     not. A seat left with no choice is disabled: the middle of five free
//     seats for a pair, the middle of three for the last seat. Three free
//     seats stay enabled for a pair, and two for the last seat, because every
//     choice there leaves one.
//   - Pressing a chosen seat releases the set it was chosen in.
//   - A SWEETBOX seat pressed with one seat left raises an alert instead.
//
// In row, "-" is a free seat, "x" a taken one and "s" a free SWEETBOX seat,
// from D1 on. The seat map sits in a sheet CGV keeps hidden, and every change
// lands a moment after the press, as it does after a render on the real page.
func cgvSeatRulesPage(party int, row string, leftFirst bool) string {
	return fmt.Sprintf(`<style>button[data-seatlocno]{width:38px;height:38px}</style>
<div role="dialog" style="visibility:hidden"><div id="map"></div></div>
<div id="alert" class="cgv-modal modal-alert" role="dialog" aria-modal="true" style="display:none">
 <p></p><button onclick="this.parentElement.style.display='none'">확인</button>
</div>
<script>(() => {
const party = %d;
const leftFirst = %t;
const seats = [...%q].map((kind, index) => ({label: 'D' + (index + 1), kind, set: 0}));
let nextSet = 1;
window.presses = [];
window.chosen = () => seats.filter(seat => seat.set).map(seat => seat.label).join(',');
const free = index => !!seats[index] && seats[index].kind !== 'x' && !seats[index].set;
const open = (index, picks) => free(index) && !picks.includes(index);
const alone = (index, picks) => open(index, picks) && !open(index - 1, picks) && !open(index + 1, picks);
const strands = picks => seats.some((_, index) => alone(index, picks) && !alone(index, []));
const left = () => party - seats.filter(seat => seat.set).length;
const possible = index => {
	const pairs = leftFirst ? [[index - 1, index], [index, index + 1]] : [[index, index + 1], [index - 1, index]];
	return (left() === 1 || alone(index, []) ? [[index]] : pairs).filter(picks => picks.every(free));
};
const clean = index => possible(index).find(picks => !strands(picks));
const runOf = index => {
	const run = [index];
	for (let at = index - 1; free(at); at--) run.push(at);
	for (let at = index + 1; free(at); at++) run.push(at);
	return run;
};
const offer = index => {
	if (!free(index) || left() <= 0) return null;
	return clean(index) || (runOf(index).some(clean) ? null : possible(index)[0] || null);
};
const alerts = index => free(index) && seats[index].kind === 's' && left() === 1;
const render = () => {
	const map = document.querySelector('#map');
	map.replaceChildren(...seats.map((seat, index) => {
		const button = document.createElement('button');
		button.dataset.seatlocno = '0040' + String(index + 1).padStart(4, '0');
		button.className = 'seatMap_seatNumber__a' + (seat.set ? ' seatMap_active__c' : '');
		if (seat.set) button.title = '선택됨';
		if (!seat.set && !offer(index) && !alerts(index)) {
			button.disabled = true;
			button.className += ' seatMap_seatDisabled__b';
		}
		button.innerHTML = '<span>' + seat.label + '</span>';
		button.onclick = () => setTimeout(() => press(index), 60);
		return button;
	}));
};
const press = index => {
	window.presses.push(seats[index].label);
	if (seats[index].set) {
		const set = seats[index].set;
		seats.forEach(seat => { if (seat.set === set) seat.set = 0; });
	} else if (alerts(index)) {
		const alert = document.querySelector('#alert');
		alert.querySelector('p').textContent = '선택하신 SWEETBOX는 2인 단위로 인원을 선택해주세요. ' + seats[index].label;
		alert.style.display = 'block';
	} else {
		const picks = offer(index);
		if (picks) {
			const set = nextSet++;
			picks.forEach(pick => { seats[pick].set = set; });
		}
	}
	render();
};
render();
})();</script>`, party, leftFirst, row)
}

func TestSeatChoiceFollowsCGVPairingRules(t *testing.T) {
	root, err := NewAdapter(t.Context(), localBrowserTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	pageState := func(t *testing.T, expression string) string {
		t.Helper()
		value, err := root.page.Evaluate(expression)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(value)
	}

	for name, test := range map[string]struct {
		party     int
		row       string
		leftFirst bool
		before    string // a seat pressed before the request, as an earlier attempt leaves it
		request   []string
		presses   string
	}{
		// D1 takes D2 with it, D3 is then the last seat.
		"three seats take a pair and a single": {3, "-----", false, "", []string{"D1", "D2", "D3"}, "D1,D3"},
		// D3 is the middle of five free seats and disabled, D5 pairs to the left.
		"a disabled end of the run is reached from the other end": {3, "-----", false, "", []string{"d3", " D4", "D5"}, "D5,D3"},
		"three free seats for three":                              {3, "x---x", false, "", []string{"D2", "D3", "D4"}, "D2,D4"},
		"three of four free seats":                                {3, "x----x", false, "", []string{"D2", "D3", "D4"}, "D2,D4"},
		"four seats take two pairs":                               {4, "x----x", false, "", []string{"D2", "D3", "D4", "D5"}, "D2,D4"},
		"one seat":                                                {1, "x---x", false, "", []string{"D4"}, "D4"},
		"a pair of SWEETBOX seats":                                {2, "xssx", false, "", []string{"D2", "D3"}, "D2"},
		// D4 brings in D3, so it is released again and the run entered at D6.
		"a press that brings in a seat outside the request is taken back": {3, "---------", true, "", []string{"D4", "D5", "D6"}, "D4,D3,D6,D4"},
		"seats left chosen by an earlier attempt are released":            {3, "-----x----", false, "D7", []string{"D1", "D2", "D3"}, "D7,D7,D1,D3"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := root.page.SetContent(cgvSeatRulesPage(test.party, test.row, test.leftFirst)); err != nil {
				t.Fatal(err)
			}
			if test.before != "" {
				if state, err := root.pressSeat(test.before, seatChoiceState{}); err != nil || len(state.Selected) == 0 {
					t.Fatalf("pressSeat(%q) = %+v, %v; want seats chosen", test.before, state, err)
				}
			}
			if err := root.selectBookingSeats(test.request); err != nil {
				t.Fatalf("selectBookingSeats(%v) error = %v", test.request, err)
			}
			want := strings.ToUpper(strings.ReplaceAll(strings.Join(test.request, ","), " ", ""))
			if chosen := pageState(t, "window.chosen()"); chosen != want {
				t.Fatalf("CGV shows %q chosen, want %q", chosen, want)
			}
			if presses := pageState(t, "window.presses.join(',')"); presses != test.presses {
				t.Fatalf("presses = %q, want %q", presses, test.presses)
			}
		})
	}

	for name, test := range map[string]struct {
		party   int
		row     string
		request []string
		reason  string
	}{
		// Choosing D2-D4 of five free seats would leave D1 and D5 alone.
		"CGV forbids the combination":      {3, "-----", []string{"D2", "D3", "D4"}, "CGV does not offer D2,D3,D4"},
		"a seat was taken in the meantime": {2, "-x--", []string{"D1", "D2"}, "CGV does not offer D2 with D1 chosen"},
		"CGV raises an alert":              {1, "x-ss", []string{"D3"}, "SWEETBOX는 2인 단위로"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := root.page.SetContent(cgvSeatRulesPage(test.party, test.row, false)); err != nil {
				t.Fatal(err)
			}
			err := root.selectBookingSeats(test.request)
			if err == nil || !strings.Contains(err.Error(), "no longer selectable") || !strings.Contains(err.Error(), test.reason) {
				t.Fatalf("selectBookingSeats(%v) error = %v, want a refusal saying %q", test.request, err, test.reason)
			}
			if chosen := pageState(t, "window.chosen()"); chosen != "" {
				t.Fatalf("CGV still shows %q chosen after the refusal", chosen)
			}
			if answer := root.seatDialogText(); answer != "" {
				t.Fatalf("alert %q still covers the page", answer)
			}
		})
	}

	if err := root.selectBookingSeats([]string{" ", ""}); !errors.Is(err, ErrUIContractChanged) {
		t.Fatalf("empty request error = %v, want a UI contract error", err)
	}
}

func TestNextSeatToPressStartsAtTheEndsOfTheRun(t *testing.T) {
	enabled := []string{"D1", "D2", "D3", "D4"}
	for name, test := range map[string]struct {
		missing  []string
		rejected map[string]bool
		want     string
	}{
		"first seat":                       {[]string{"D1", "D2", "D3"}, nil, "D1"},
		"last seat once the first is out":  {[]string{"D1", "D2", "D3"}, map[string]bool{"D1": true}, "D3"},
		"middle seat last":                 {[]string{"D1", "D2", "D3"}, map[string]bool{"D1": true, "D3": true}, "D2"},
		"a seat CGV disabled is skipped":   {[]string{"D5", "D4"}, nil, "D4"},
		"nothing left that can be pressed": {[]string{"D5"}, nil, ""},
		"nothing missing":                  {nil, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := nextSeatToPress(test.missing, enabled, test.rejected); got != test.want {
				t.Fatalf("nextSeatToPress(%v) = %q, want %q", test.missing, got, test.want)
			}
		})
	}
}
