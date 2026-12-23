package usage

import "time"

// DayOf returns the calendar date of t in loc as 00:00 UTC of that date, the
// value pgx reads and writes for a date column.
func DayOf(t time.Time, loc *time.Location) time.Time {
	y, m, d := t.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// PeriodStart returns the first of the days calendar days in loc that end
// with today (today included) as a DayOf value, and the instant that day
// begins in loc. Days are stepped as dates, so a DST change inside the period
// does not shift the start.
func PeriodStart(now time.Time, loc *time.Location, days int) (firstDay, from time.Time) {
	firstDay = DayOf(now, loc).AddDate(0, 0, -(days - 1))
	y, m, d := firstDay.Date()
	return firstDay, time.Date(y, m, d, 0, 0, 0, 0, loc)
}

// PeriodDays lists days consecutive dates starting at firstDay (a DayOf value).
func PeriodDays(firstDay time.Time, days int) []time.Time {
	out := make([]time.Time, days)
	for i := range out {
		out[i] = firstDay.AddDate(0, 0, i)
	}
	return out
}

// FormatDay renders a DayOf value as YYYY-MM-DD.
func FormatDay(d time.Time) string {
	return d.Format("2006-01-02")
}
