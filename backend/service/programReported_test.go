package service

import (
	"testing"
	"time"
)

func TestParseProgramReportedDate(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("no time zone data")
	}
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		in   string
		want time.Time
	}{
		// a date is the end of that day in the program zone
		{"2026-02-01", time.Date(2026, 2, 1, 23, 59, 59, 999999999, loc)},
		{"02/01/2026", time.Date(2026, 2, 1, 23, 59, 59, 999999999, loc)},
		// a time without a zone is read in the program zone
		{"2026-02-01 09:30:00", time.Date(2026, 2, 1, 9, 30, 0, 0, loc)},
		{"2026-02-01T09:30:00", time.Date(2026, 2, 1, 9, 30, 0, 0, loc)},
		// a zone in the value is kept
		{"2026-02-01T09:30:00Z", time.Date(2026, 2, 1, 9, 30, 0, 0, time.UTC)},
		{"2026-02-01T09:30:00+02:00", time.Date(2026, 2, 1, 7, 30, 0, 0, time.UTC)},
		// the end of today is never later than now
		{"2026-03-01", now},
		// a future time is never later than now
		{"2026-03-02 09:30:00", now},
		{"2027-01-01T09:30:00Z", now},
	}
	for _, c := range cases {
		got, ok := parseProgramReportedDate(c.in, loc, now)
		if !ok || !got.Equal(c.want) {
			t.Fatalf("parse %q = %v %v, want %v", c.in, got, ok, c.want)
		}
	}
	if _, ok := parseProgramReportedDate("not a date", loc, now); ok {
		t.Fatal("expected a bad value to fail")
	}
}

func TestReportedDayEnd(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("no zone data")
	}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	got := reportedDayEnd(time.Date(2026, 5, 20, 8, 15, 3, 0, time.UTC), loc, now)
	want := time.Date(2026, 5, 21, 0, 0, 0, 0, loc).Add(-time.Nanosecond)
	if !got.Equal(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	// today never goes past now
	if got := reportedDayEnd(now, loc, now); !got.Equal(now) {
		t.Fatalf("expected now, got %v", got)
	}
}
