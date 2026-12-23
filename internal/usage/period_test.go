package usage

import (
	"testing"
	"time"
)

func warsaw(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Warsaw")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	return loc
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("time.Parse(%q): %v", s, err)
	}
	return v
}

func TestDayOfWarsaw(t *testing.T) {
	loc := warsaw(t)
	cases := []struct{ at, day string }{
		{"2026-12-07T22:59:59Z", "2026-12-07"},
		{"2026-12-07T23:00:00Z", "2026-12-08"},
		{"2026-07-01T21:59:59Z", "2026-07-01"},
		{"2026-07-01T22:00:00Z", "2026-07-02"},
	}
	for _, tc := range cases {
		got := DayOf(mustTime(t, tc.at), loc)
		if FormatDay(got) != tc.day {
			t.Errorf("DayOf(%s) = %s, want %s", tc.at, FormatDay(got), tc.day)
		}
		if got.Location() != time.UTC {
			t.Errorf("DayOf(%s).Location() = %v, want UTC", tc.at, got.Location())
		}
		if h, m, s := got.Clock(); h != 0 || m != 0 || s != 0 || got.Nanosecond() != 0 {
			t.Errorf("DayOf(%s) = %v, want midnight", tc.at, got)
		}
	}
}

func checkPeriodStart(t *testing.T, now string, days int, wantFirst, wantFrom string) {
	t.Helper()
	first, from := PeriodStart(mustTime(t, now), warsaw(t), days)
	if FormatDay(first) != wantFirst || first.Location() != time.UTC || first.Hour() != 0 {
		t.Errorf("PeriodStart(%s, %d) firstDay = %v, want %s 00:00 UTC", now, days, first, wantFirst)
	}
	if !from.Equal(mustTime(t, wantFrom)) {
		t.Errorf("PeriodStart(%s, %d) from = %v, want %s", now, days, from.UTC(), wantFrom)
	}
}

func TestPeriodStart(t *testing.T) {
	const now = "2026-12-08T12:00:00Z"
	checkPeriodStart(t, now, 30, "2026-11-09", "2026-11-08T23:00:00Z")
	checkPeriodStart(t, now, 7, "2026-12-02", "2026-12-01T23:00:00Z")
	checkPeriodStart(t, now, 90, "2026-09-10", "2026-09-09T22:00:00Z")
}

func TestPeriodStartAcrossDST(t *testing.T) {
	checkPeriodStart(t, "2026-10-25T23:30:00Z", 7, "2026-10-20", "2026-10-19T22:00:00Z")
	checkPeriodStart(t, "2026-03-30T12:00:00Z", 2, "2026-03-29", "2026-03-28T23:00:00Z")
}

func TestPeriodDays(t *testing.T) {
	first := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	want := []string{"2026-10-20", "2026-10-21", "2026-10-22", "2026-10-23", "2026-10-24", "2026-10-25", "2026-10-26"}
	got := PeriodDays(first, 7)
	if len(got) != len(want) {
		t.Fatalf("PeriodDays returned %d days, want %d", len(got), len(want))
	}
	for i, d := range got {
		if FormatDay(d) != want[i] {
			t.Errorf("PeriodDays[%d] = %s, want %s", i, FormatDay(d), want[i])
		}
	}
}
