package domain

import (
	"slices"
	"testing"
)

func TestSeatRankerPrefersExplicitContiguousGroup(t *testing.T) {
	t.Parallel()

	seatMap := SeatMap{Seats: []Seat{
		{Label: "H9", Row: "H", Number: 9, X: .42, Y: .55, Type: SeatTypeStandard},
		{Label: "H10", Row: "H", Number: 10, X: .48, Y: .55, Type: SeatTypeStandard},
		{Label: "H11", Row: "H", Number: 11, X: .52, Y: .55, Type: SeatTypeStandard},
		{Label: "H12", Row: "H", Number: 12, X: .58, Y: .55, Type: SeatTypeStandard},
	}}
	live := []LiveSeat{
		{Label: "H9", Available: true}, {Label: "H10", Available: true},
		{Label: "H11", Available: true}, {Label: "H12", Available: true},
	}
	groups, err := (SeatRanker{}).Rank(seatMap, live, 2, SeatPreference{
		CandidateSeats: []string{"H11", "H12"}, Adjacency: SeatAdjacencyRequired,
	})
	if err != nil {
		t.Fatalf("Rank() error = %v", err)
	}
	if groups[0].Seats[0].Label != "H11" || groups[0].Seats[1].Label != "H12" {
		t.Fatalf("best group = %+v", groups[0].Seats)
	}
}

func TestSeatRankerRejectsGapForTogetherPreference(t *testing.T) {
	t.Parallel()

	seatMap := SeatMap{Seats: []Seat{
		{Label: "A1", Row: "A", Number: 1, X: .4, Y: .2},
		{Label: "A3", Row: "A", Number: 3, X: .6, Y: .2},
	}}
	live := []LiveSeat{{Label: "A1", Available: true}, {Label: "A3", Available: true}}
	groups, err := (SeatRanker{}).Rank(seatMap, live, 2, SeatPreference{
		CandidateSeats: []string{"A1", "A3"}, Adjacency: SeatAdjacencyRequired,
	})
	if err != nil {
		t.Fatalf("Rank() error = %v", err)
	}
	if len(groups) != 0 {
		t.Fatalf("groups = %+v, want none", groups)
	}
}

func TestSeatRankerDoesNotJoinSeatsAcrossAisle(t *testing.T) {
	t.Parallel()

	seatMap := SeatMap{Seats: []Seat{
		{Label: "J10", Row: "J", Number: 10, X: .45, Y: .6, RightAisle: true},
		{Label: "J11", Row: "J", Number: 11, X: .55, Y: .6, LeftAisle: true},
	}}
	live := []LiveSeat{{Label: "J10", Available: true}, {Label: "J11", Available: true}}
	groups, err := (SeatRanker{}).Rank(seatMap, live, 2, SeatPreference{
		CandidateSeats: []string{"J10", "J11"}, Adjacency: SeatAdjacencyRequired,
	})
	if err != nil {
		t.Fatalf("Rank() error = %v", err)
	}
	if len(groups) != 0 {
		t.Fatalf("groups = %+v, want none across an aisle", groups)
	}
}

func TestSeatRankerRestrictsSelectionToCandidateSeats(t *testing.T) {
	t.Parallel()
	seatMap := SeatMap{Seats: []Seat{
		{Label: "H10", Row: "H", Number: 10},
		{Label: "H11", Row: "H", Number: 11},
	}}
	live := []LiveSeat{{Label: "H10", Available: false}, {Label: "H11", Available: true}}
	groups, err := (SeatRanker{}).Rank(seatMap, live, 1, SeatPreference{
		CandidateSeats: []string{"H10"}, Adjacency: SeatAdjacencyRequired,
	})
	if err != nil {
		t.Fatalf("Rank() error = %v", err)
	}
	if len(groups) != 0 {
		t.Fatalf("groups = %+v, want no fallback outside candidate seats", groups)
	}
}

func TestSeatRankerNeverFallsBackToSplitCandidates(t *testing.T) {
	t.Parallel()
	seatMap := SeatMap{Seats: []Seat{
		{Label: "H10", Row: "H", Number: 10, X: .45},
		{Label: "H11", Row: "H", Number: 11, X: .5},
		{Label: "H12", Row: "H", Number: 12, X: .55},
	}}
	preference := SeatPreference{
		CandidateSeats: []string{"H10", "H12", "H11"}, Adjacency: SeatAdjacencyRequired,
	}
	allAvailable := []LiveSeat{
		{Label: "H10", Available: true}, {Label: "H11", Available: true}, {Label: "H12", Available: true},
	}
	groups, err := (SeatRanker{}).Rank(seatMap, allAvailable, 2, preference)
	if err != nil || len(groups) == 0 || !consecutive(groups[0].Seats) {
		t.Fatalf("preferred consecutive groups = %+v, %v", groups, err)
	}
	separatedAvailable := []LiveSeat{{Label: "H10", Available: true}, {Label: "H12", Available: true}}
	groups, err = (SeatRanker{}).Rank(seatMap, separatedAvailable, 2, preference)
	if err != nil || len(groups) != 0 {
		t.Fatalf("split fallback groups = %+v, %v", groups, err)
	}
}

func TestSeatRankerUsesAllLiveSeatsWithoutCandidatesAndRejectsSplitPolicies(t *testing.T) {
	t.Parallel()
	seatMap := SeatMap{Seats: []Seat{{Label: "H10", Row: "H", Number: 10}}}
	groups, err := (SeatRanker{}).Rank(
		seatMap,
		[]LiveSeat{{Label: "H10", Available: true}},
		1,
		SeatPreference{Adjacency: SeatAdjacencyRequired},
	)
	if err != nil || len(groups) != 1 || groups[0].Seats[0].Label != "H10" {
		t.Fatalf("Rank() without candidates = %+v, %v", groups, err)
	}
	if _, err := (SeatRanker{}).Rank(SeatMap{}, nil, 1, SeatPreference{
		CandidateSeats: []string{"H10"}, Adjacency: SeatAdjacencyNone,
	}); err == nil {
		t.Fatal("Rank() accepted split-seat policy")
	}
}

func TestSortGroupsBreaksEqualScoresBySeatLabel(t *testing.T) {
	t.Parallel()

	groups := []SeatGroup{
		{Seats: []Seat{{Label: "B2"}}, Score: 100},
		{Seats: []Seat{{Label: "A1"}}, Score: 100},
		{Seats: []Seat{{Label: "C3"}}, Score: 200},
	}

	sortGroups(groups)

	got := []string{
		groups[0].Seats[0].Label,
		groups[1].Seats[0].Label,
		groups[2].Seats[0].Label,
	}
	want := []string{"C3", "A1", "B2"}
	if !slices.Equal(got, want) {
		t.Fatalf("sorted labels = %v, want %v", got, want)
	}
}

// seatRow builds one row from a pattern: '-' is a free seat, 'x' a taken
// seat, '|' an aisle and '_' a number the hall skips.
func seatRow(pattern string) (SeatMap, []LiveSeat) {
	seats := make([]Seat, 0, len(pattern))
	live := make([]LiveSeat, 0, len(pattern))
	number := 0
	for _, mark := range pattern {
		switch mark {
		case '|':
			seats[len(seats)-1].RightAisle = true
			continue
		case '_':
			number++
			continue
		}
		number++
		label := "A" + string(rune('0'+number))
		seats = append(seats, Seat{
			Label: label, Row: "A", Number: number, X: float64(number) / 10, Y: .55,
			LeftAisle: len(seats) > 0 && seats[len(seats)-1].RightAisle,
		})
		live = append(live, LiveSeat{Label: label, Available: mark == '-'})
	}
	return SeatMap{Seats: seats}, live
}

func groupLabels(group SeatGroup) string {
	labels := ""
	for _, seat := range group.Seats {
		labels += seat.Label
	}
	return labels
}

func TestSeatRankerPutsGroupsThatStrandASeatLast(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		row        string
		count      int
		candidates []string
		wantOrder  []string
		stranding  []string
	}{
		{
			name: "three seats in a run of five", row: "-----", count: 3,
			wantOrder: []string{"A3A4A5", "A1A2A3", "A2A3A4"}, stranding: []string{"A2A3A4"},
		},
		{
			name: "a run one seat longer than the party has no clean choice", row: "x----x", count: 3,
			wantOrder: []string{"A3A4A5", "A2A3A4"},
		},
		{
			name: "one seat in a run of three", row: "---", count: 1,
			wantOrder: []string{"A3", "A1", "A2"}, stranding: []string{"A2"},
		},
		{
			name: "one seat in a run of two", row: "--x", count: 1,
			wantOrder: []string{"A2", "A1"},
		},
		{
			name: "an aisle ends the run", row: "--|---", count: 2,
			wantOrder: []string{"A4A5", "A3A4", "A1A2"},
		},
		{
			name: "a skipped number ends the run", row: "--_---", count: 2,
			wantOrder: []string{"A4A5", "A5A6", "A1A2"},
		},
		{
			name: "free seats outside the candidates still count", row: "-----", count: 3,
			candidates: []string{"A2", "A3", "A4"},
			wantOrder:  []string{"A2A3A4"}, stranding: []string{"A2A3A4"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			seatMap, live := seatRow(test.row)
			groups, err := (SeatRanker{}).Rank(seatMap, live, test.count, SeatPreference{
				CandidateSeats: test.candidates, Adjacency: SeatAdjacencyRequired,
			})
			if err != nil {
				t.Fatalf("Rank() error = %v", err)
			}
			var order, stranding []string
			for _, group := range groups {
				order = append(order, groupLabels(group))
				if group.LeavesLoneSeat {
					stranding = append(stranding, groupLabels(group))
				}
			}
			if !slices.Equal(order, test.wantOrder) {
				t.Errorf("order = %v, want %v", order, test.wantOrder)
			}
			if !slices.Equal(stranding, test.stranding) {
				t.Errorf("groups that strand a seat = %v, want %v", stranding, test.stranding)
			}
		})
	}
}

func TestSeatRankerPutsGroupsCGVsPairsCannotFormLast(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		row   string
		count int
		last  []string
	}{
		"a pair in a run of eight":  {"--------", 2, []string{"A2A3", "A4A5", "A6A7"}},
		"a pair in a run of seven":  {"-------", 2, []string{"A2A3", "A5A6"}},
		"a pair in a run of three":  {"---", 2, nil},
		"four in a run of eight":    {"--------", 4, []string{"A2A3A4A5", "A4A5A6A7"}},
		"four in a run of six":      {"x------x", 4, []string{"A3A4A5A6"}},
		"three in a run of six":     {"------", 3, []string{"A2A3A4", "A3A4A5"}},
		"pairs counted in each run": {"----x----", 2, []string{"A2A3", "A7A8"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seatMap, live := seatRow(test.row)
			groups, err := (SeatRanker{}).Rank(seatMap, live, test.count, SeatPreference{Adjacency: SeatAdjacencyRequired})
			if err != nil {
				t.Fatal(err)
			}
			var last []string
			for index, group := range groups {
				if group.LikelyRefused() {
					last = append(last, groupLabels(group))
				} else if len(last) > 0 {
					t.Errorf("group %d, %s, ranks behind %v", index, groupLabels(group), last)
				}
			}
			slices.Sort(last)
			if !slices.Equal(last, test.last) {
				t.Errorf("last groups = %v, want %v", last, test.last)
			}
		})
	}
}

func TestSeatGroupsTouchWhenTheyShareASeatOrLieSideBySide(t *testing.T) {
	t.Parallel()
	group := func(row string, first, last int) SeatGroup {
		var seats []Seat
		for number := first; number <= last; number++ {
			seats = append(seats, Seat{Row: row, Number: number})
		}
		return SeatGroup{Seats: seats}
	}
	taken := group("J", 10, 12)
	for _, test := range []struct {
		other SeatGroup
		want  bool
		share bool
	}{
		{group("J", 10, 12), true, true}, {group("J", 12, 14), true, true},
		{group("J", 13, 15), true, false}, {group("J", 7, 9), true, false},
		{group("J", 14, 16), false, false}, {group("J", 6, 8), false, false}, {group("K", 10, 12), false, false},
	} {
		if got := taken.Overlaps(test.other); got != test.share || test.other.Overlaps(taken) != got {
			t.Errorf("Overlaps(%+v) = %t, want %t both ways", test.other.Seats, got, test.share)
		}
		if got := taken.Touches(test.other); got != test.want || test.other.Touches(taken) != got {
			t.Errorf("Touches(%+v) = %t, want %t both ways", test.other.Seats, got, test.want)
		}
	}
}

func TestFreeChosenSeatsCountsSeatsAndTheLongestRun(t *testing.T) {
	seatMap := SeatMap{Seats: []Seat{
		{Label: "J9", Row: "J", Number: 9}, {Label: "J7", Row: "J", Number: 7}, {Label: "J8", Row: "J", Number: 8, RightAisle: true},
		{Label: "K7", Row: "K", Number: 7}, {Label: "K8", Row: "K", Number: 8}, {Label: "A1", Row: "A", Number: 1},
	}}
	live := []LiveSeat{
		{Label: "J7", Available: true}, {Label: "J8", Available: true}, {Label: "J9", Available: true},
		{Label: "K7", Available: true}, {Label: "K8"}, {Label: "A1", Available: true},
	}
	preference := SeatPreference{CandidateSeats: []string{"J7", "J8", "J9", "K7", "K8"}}
	if free, together := FreeChosenSeats(seatMap, live, preference); free != 4 || together != 2 {
		t.Fatalf("free/together = %d/%d, want 4 free and 2 together across the aisle", free, together)
	}
	if free, together := FreeChosenSeats(seatMap, nil, preference); free != 0 || together != 0 {
		t.Fatalf("sold out = %d/%d, want 0/0", free, together)
	}
}
