package domain

import "time"

// MinDaysAhead is the fewest calendar days between today and a showtime's
// date for the showtime to be booked, both in Korea time. Zero or less sets
// no bound. The date is the one CGV lists the showtime under, so a 25:30
// showtime counts with the day before, as it appears on the booking page.
type MinDaysAhead int

// Allows reports whether showtime lies far enough after the day of now.
func (minimum MinDaysAhead) Allows(showtime Showtime, now time.Time) bool {
	if minimum <= 0 {
		return true
	}
	date := showtime.Date
	if date == "" {
		date = showtime.CivilDate
	}
	day, err := time.ParseInLocation(time.DateOnly, date, KoreaLocation)
	if err != nil {
		return false
	}
	local := now.In(KoreaLocation)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, KoreaLocation)
	return !day.Before(today.AddDate(0, 0, int(minimum)))
}
