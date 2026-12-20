package domain

import (
	"testing"
	"time"
)

func TestMinDaysAheadCountsCalendarDaysByTheListedDate(t *testing.T) {
	t.Parallel()
	// 23:50 on Sunday 2026-12-20 in Korea.
	now := time.Date(2026, 12, 20, 14, 50, 0, 0, time.UTC)
	tests := []struct {
		name     string
		minimum  MinDaysAhead
		showtime Showtime
		want     bool
	}{
		{name: "no bound keeps today", minimum: 0, showtime: Showtime{Date: "2026-12-20"}, want: true},
		{name: "a negative bound is no bound", minimum: -1, showtime: Showtime{Date: "2026-12-19"}, want: true},
		{name: "one day leaves out today", minimum: 1, showtime: Showtime{Date: "2026-12-20"}},
		{name: "one day keeps tomorrow", minimum: 1, showtime: Showtime{Date: "2026-12-21"}, want: true},
		{
			name: "a 25:30 showtime counts with the date it is listed under", minimum: 1,
			showtime: Showtime{Date: "2026-12-20", CivilDate: "2026-12-21"},
		},
		{name: "the civil date stands in for a missing listed date", minimum: 2, showtime: Showtime{CivilDate: "2026-12-22"}, want: true},
		{name: "three days leaves out the second day after", minimum: 3, showtime: Showtime{Date: "2026-12-22"}},
		{name: "an unreadable date is never booked", minimum: 1, showtime: Showtime{Date: "12/21"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := test.minimum.Allows(test.showtime, now); got != test.want {
				t.Fatalf("MinDaysAhead(%d).Allows(%+v) = %t, want %t", test.minimum, test.showtime, got, test.want)
			}
		})
	}
}
