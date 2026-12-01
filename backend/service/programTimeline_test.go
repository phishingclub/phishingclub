package service

import (
	"errors"
	"testing"
	"time"

	"github.com/phishingclub/phishingclub/errs"
)

// TestProgramTimelineRange checks the range is read strictly and bounded
func TestProgramTimelineRange(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, loc)
	r, err := parseProgramTimelineRange("", "", now, loc)
	if err != nil || r.fromKey != "2026-10-16" || r.toKey != "2026-12-15" || len(r.days) != 61 {
		t.Fatalf("default range: %+v %v", r, err)
	}
	if _, err := parseProgramTimelineRange("2026-08-16", "2027-02-13", now, loc); err != nil {
		t.Fatalf("91 days each way must be allowed: %v", err)
	}
	bad := [][2]string{
		{"2026-08-15", "2026-11-15"}, // too far back
		{"2026-11-15", "2027-02-15"}, // too far ahead
		{"2026-11-20", "2026-11-10"}, // backwards
		{"2026-11-1", "2026-11-20"},  // not a date
		{"2026-11-10", ""},           // one end only
		{"", "2026-11-10"},           // one end only
		{"2026-11-10T00:00", "2026-11-20"},
		{"2026-02-30", "2026-11-20"},
	}
	for _, b := range bad {
		if _, err := parseProgramTimelineRange(b[0], b[1], now, loc); err == nil {
			t.Fatalf("%v must be refused", b)
		} else if !errors.As(err, new(errs.ValidationError)) {
			t.Fatalf("%v must be a validation error, got %T", b, err)
		}
	}
}

// TestProgramTimelineSpans checks a range over a daylight saving change is
// split where the offset changes
func TestProgramTimelineSpans(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Copenhagen")
	if err != nil {
		t.Skip("no zone data")
	}
	start := time.Date(2026, 3, 27, 0, 0, 0, 0, loc)
	end := time.Date(2026, 3, 31, 0, 0, 0, 0, loc)
	spans := programTimelineSpans(start, end, loc)
	if len(spans) != 2 {
		t.Fatalf("want 2 spans, got %+v", spans)
	}
	change := time.Date(2026, 3, 29, 1, 0, 0, 0, time.UTC)
	if spans[0].Offset != 3600 || spans[1].Offset != 7200 || !spans[0].To.Equal(change) || !spans[1].From.Equal(change) {
		t.Fatalf("spans: %+v", spans)
	}
	if !spans[0].From.Equal(start) || !spans[1].To.Equal(end) {
		t.Fatalf("spans do not cover the range: %+v", spans)
	}
	if got := programTimelineSpans(end, start, loc); len(got) != 0 {
		t.Fatalf("an empty range has no spans: %+v", got)
	}
}
