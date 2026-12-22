package domain

import (
	"errors"
	"math"
	"slices"
	"sort"
)

type SeatGroup struct {
	Seats []Seat
	Score float64
	// LeavesLoneSeat reports that taking the group leaves exactly one free
	// seat beside it, although its run of free seats has a place for the party
	// that leaves none. CGV refuses such a choice, so these groups rank last.
	LeavesLoneSeat bool
	// SplitsPairs reports that CGV's paired presses cannot form the group. It
	// is refused like one that leaves a lone seat and ranks last as well.
	SplitsPairs bool
}

// LikelyRefused reports whether CGV's own rules are expected to refuse the
// group although its seats are free.
func (group SeatGroup) LikelyRefused() bool { return group.LeavesLoneSeat || group.SplitsPairs }

// Overlaps reports whether two groups share a seat.
func (group SeatGroup) Overlaps(other SeatGroup) bool { return group.within(other, 0) }

// Touches reports whether two groups share a seat or lie side by side.
func (group SeatGroup) Touches(other SeatGroup) bool { return group.within(other, 1) }

// within reports whether two groups lie in one row at most distance numbers
// apart. The seats of a group are in number order.
func (group SeatGroup) within(other SeatGroup, distance int) bool {
	first, last := group.Seats[0], group.Seats[len(group.Seats)-1]
	otherFirst, otherLast := other.Seats[0], other.Seats[len(other.Seats)-1]
	return first.Row == otherFirst.Row &&
		first.Number <= otherLast.Number+distance && otherFirst.Number <= last.Number+distance
}

type SeatRanker struct{}

func (SeatRanker) Rank(
	seatMap SeatMap,
	liveSeats []LiveSeat,
	count int,
	preference SeatPreference,
) ([]SeatGroup, error) {
	if count < 1 {
		return nil, errors.New("seat count must be positive")
	}
	if !preference.Adjacency.Valid() {
		return nil, errors.New("seat adjacency policy must require adjacent seats")
	}
	rows, eligible, available := seatRows(seatMap, liveSeats, preference)

	var groups []SeatGroup
	for name, row := range eligible {
		whole := rows[name]
		sortByNumber(row)
		sortByNumber(whole)
		for start := 0; start+count <= len(row); start++ {
			candidate := row[start : start+count]
			if !consecutive(candidate) {
				continue
			}
			left, right := freeSeatsBeside(whole, available, candidate)
			groups = append(groups, SeatGroup{
				Seats:          append([]Seat(nil), candidate...),
				Score:          scoreGroup(candidate, preference),
				LeavesLoneSeat: leavesLoneSeat(left, right),
				SplitsPairs:    splitsPairs(left, right, count),
			})
		}
	}
	sortGroups(groups)
	return groups, nil
}

// seatRows groups the seats by row: every seat, and the free seats the
// preference allows.
func seatRows(
	seatMap SeatMap,
	liveSeats []LiveSeat,
	preference SeatPreference,
) (rows, eligible map[string][]Seat, available map[string]bool) {
	available = make(map[string]bool, len(liveSeats))
	for _, live := range liveSeats {
		available[live.Label] = live.Available
	}
	candidates := make(map[string]struct{}, len(preference.CandidateSeats))
	for _, label := range preference.CandidateSeats {
		candidates[label] = struct{}{}
	}
	rows, eligible = make(map[string][]Seat), make(map[string][]Seat)
	for _, seat := range seatMap.Seats {
		rows[seat.Row] = append(rows[seat.Row], seat)
		_, candidate := candidates[seat.Label]
		if available[seat.Label] && (len(candidates) == 0 || candidate) {
			eligible[seat.Row] = append(eligible[seat.Row], seat)
		}
	}
	return rows, eligible, available
}

// FreeChosenSeats counts the free seats the preference allows and the most of
// them that sit next to each other.
func FreeChosenSeats(seatMap SeatMap, liveSeats []LiveSeat, preference SeatPreference) (free, together int) {
	_, eligible, _ := seatRows(seatMap, liveSeats, preference)
	for _, row := range eligible {
		sortByNumber(row)
		run := 0
		for index := range row {
			if index == 0 || !adjacent(row[index-1], row[index]) {
				run = 0
			}
			run++
			together = max(together, run)
		}
		free += len(row)
	}
	return free, together
}

func sortByNumber(seats []Seat) {
	sort.Slice(seats, func(i, j int) bool { return seats[i].Number < seats[j].Number })
}

func sortGroups(groups []SeatGroup) {
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].LikelyRefused() != groups[j].LikelyRefused() {
			return groups[j].LikelyRefused()
		}
		if groups[i].Score == groups[j].Score {
			return groups[i].Seats[0].Label < groups[j].Seats[0].Label
		}
		return groups[i].Score > groups[j].Score
	})
}

func consecutive(seats []Seat) bool {
	for index := 1; index < len(seats); index++ {
		if !adjacent(seats[index-1], seats[index]) {
			return false
		}
	}
	return true
}

func adjacent(previous, current Seat) bool {
	return current.Number == previous.Number+1 && !previous.RightAisle && !current.LeftAisle
}

// freeSeatsBeside counts the free seats that continue the group on each side
// of its row, up to the first taken seat, aisle or gap in the numbering. The
// row holds every seat of the row in number order.
func freeSeatsBeside(row []Seat, available map[string]bool, group []Seat) (left, right int) {
	first := slices.IndexFunc(row, func(seat Seat) bool { return seat.Label == group[0].Label })
	last := first + len(group) - 1
	for index := first; index > 0 && available[row[index-1].Label] && adjacent(row[index-1], row[index]); index-- {
		left++
	}
	for index := last; index+1 < len(row) && available[row[index+1].Label] && adjacent(row[index], row[index+1]); index++ {
		right++
	}
	return left, right
}

// leavesLoneSeat applies CGV's rule against stranding a seat. Measured on the
// Yongsan IMAX hall on 2026-12-20: CGV blocks a choice that leaves one free
// seat between the chosen seats and a taken seat or an aisle, but only while
// the same run of free seats has a choice that leaves none. A run one seat
// longer than the party has no such choice, so every group in it is allowed.
func leavesLoneSeat(left, right int) bool {
	return (left == 1 || right == 1) && left+right != 1
}

// splitsPairs applies how CGV's seat page takes seats: two at a time, paired
// by their position in the run of free seats. In a run of even length the
// pairs are fixed from its start, so an even party that starts on the second
// seat of a pair is never what the presses choose. A run of odd length has no
// such fixed pairs, and an odd party takes its last seat alone. Checked
// against the page's script for runs of up to 20 free seats.
func splitsPairs(left, right, count int) bool {
	return count%2 == 0 && left%2 == 1 && right%2 == 1
}

func scoreGroup(seats []Seat, preference SeatPreference) float64 {
	score := 0.0
	for _, seat := range seats {
		score += scoreSeat(seat, preference)
	}
	return score / float64(len(seats))
}

func scoreSeat(seat Seat, preference SeatPreference) float64 {
	score := 100.0
	if candidateRank := slices.Index(preference.CandidateSeats, seat.Label); candidateRank >= 0 {
		score += 10_000 - float64(candidateRank*100)
	}
	if rowRank := slices.Index(preference.PreferredRows, seat.Row); rowRank >= 0 {
		score += 2_000 - float64(rowRank*100)
	}
	for _, zone := range preference.PreferredZones {
		if zone.Contains(seat.X, seat.Y) {
			score += float64(zone.Weight) * 10
		}
	}
	if typeRank := slices.Index(preference.PreferredTypes, seat.Type); typeRank >= 0 {
		score += 500 - float64(typeRank*25)
	}
	score -= math.Hypot(seat.X-0.5, seat.Y-0.55) * 100
	if preference.AvoidEdges && (seat.X < 0.08 || seat.X > 0.92) {
		score -= 500
	}
	return score
}
