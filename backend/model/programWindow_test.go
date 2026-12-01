package model

import (
	"strings"
	"testing"
	"time"

	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/vo"
)

// TestProgramWallTimeDayBoundaries checks the end of a day is the first
// instant of the next day, and minute 0 of a day is the same instant as the
// end of the day before, also in zones where a clock change skips midnight
func TestProgramWallTimeDayBoundaries(t *testing.T) {
	for _, zone := range []string{"America/Santiago", "America/Havana", "Asia/Beirut", "Africa/Cairo", "Europe/Copenhagen", "UTC"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		for i := 0; i < 2*366; i++ {
			y, mo, d := day.AddDate(0, 0, i).Date()
			end, ok := ProgramWallTime(y, mo, d, 24*60, loc)
			if !ok {
				t.Fatalf("%s %d-%d-%d: end refused", zone, y, mo, d)
			}
			ny, nmo, nd := day.AddDate(0, 0, i+1).Date()
			if ly, lmo, ld := end.In(loc).Date(); ly != ny || lmo != nmo || ld != nd {
				t.Fatalf("%s %d-%d-%d: end %v not on next day", zone, y, mo, d, end.In(loc))
			}
			if before := end.Add(-time.Minute).In(loc); before.Day() == nd && before.Month() == nmo {
				t.Fatalf("%s %d-%d-%d: end %v is not the first instant", zone, y, mo, d, end.In(loc))
			}
			start, ok := ProgramWallTime(ny, nmo, nd, 0, loc)
			if !ok {
				t.Fatalf("%s %d-%d-%d: start of day refused", zone, ny, nmo, nd)
			}
			if !start.Equal(end) {
				t.Fatalf("%s %d-%d-%d: start %v differs from the end of the day before %v", zone, ny, nmo, nd, start.In(loc), end.In(loc))
			}
			if ly, lmo, ld := start.In(loc).Date(); ly != ny || lmo != nmo || ld != nd {
				t.Fatalf("%s %d-%d-%d: start %v is not on the day", zone, ny, nmo, nd, start.In(loc))
			}
		}
	}
}

// windowProgram is a program sending every day between start and end in zone
func windowProgram(zone, start, end string) *Program {
	p := validProgram()
	p.TimeZone = nullable.NewNullableWithValue(zone)
	p.ConstraintWeekDays = nullable.NewNullableWithValue(*vo.NewCampaignWeekDaysMust(127))
	p.ConstraintStartTime = nullable.NewNullableWithValue(*vo.NewCampaignTimeConstraintMust(start))
	p.ConstraintEndTime = nullable.NewNullableWithValue(*vo.NewCampaignTimeConstraintMust(end))
	return p
}

// TestProgramWindowClockChange checks a window bound that does not exist or
// exists twice on a sending day is refused, like Daily Slots, and that the
// end of day and normal hours are kept
func TestProgramWindowClockChange(t *testing.T) {
	if _, err := time.LoadLocation("Europe/Copenhagen"); err != nil {
		t.Skip("no zone data")
	}
	// Copenhagen jumps from 02:00 to 03:00 in spring and back from 03:00 to
	// 02:00 in autumn, so 02:30 is missing once and doubled once a year
	for _, c := range []struct {
		start, end string
		ok         bool
	}{
		{"09:00", "17:00", true},
		{"00:00", "23:59", true},
		{"02:30", "17:00", false},
		{"01:00", "02:30", false},
	} {
		err := windowProgram("Europe/Copenhagen", c.start, c.end).Validate()
		if (err == nil) != c.ok {
			t.Fatalf("%s to %s: accepted %v, want %v (%v)", c.start, c.end, err == nil, c.ok, err)
		}
		if err != nil && !strings.Contains(err.Error(), "clock change") {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	// UTC has no clock change
	if err := windowProgram("UTC", "02:30", "17:00").Validate(); err != nil {
		t.Fatalf("UTC: %v", err)
	}
	// a sending day without a clock change is fine: Copenhagen changes on
	// Sundays, so a Monday to Friday window at 02:30 is allowed
	weekdays := windowProgram("Europe/Copenhagen", "02:30", "17:00")
	weekdays.ConstraintWeekDays = nullable.NewNullableWithValue(*vo.NewCampaignWeekDaysMust(0b0111110))
	if err := weekdays.Validate(); err != nil {
		t.Fatalf("weekdays: %v", err)
	}
	// an update that only changes the zone is checked with the stored window
	existing := windowProgram("UTC", "02:30", "17:00")
	update := validProgram()
	update.TimeZone = nullable.NewNullableWithValue("Europe/Copenhagen")
	if err := update.ValidateUpdate(existing, time.Now()); err == nil {
		t.Fatal("a zone change that puts the window in a clock change must be refused")
	}
	// an update that sends only the start time is checked with the stored days
	// and end time
	stored := windowProgram("Europe/Copenhagen", "09:00", "17:00")
	startOnly := &Program{
		ConstraintStartTime: nullable.NewNullableWithValue(*vo.NewCampaignTimeConstraintMust("02:30")),
	}
	if err := startOnly.ValidateUpdate(stored, time.Now()); err == nil {
		t.Fatal("a start time inside a clock change must be refused when only the start is sent")
	}
	// clearing only one window field would leave a half window
	clearStart := &Program{ConstraintStartTime: nullable.NewNullNullable[vo.CampaignTimeConstraint]()}
	if err := clearStart.ValidateUpdate(stored, time.Now()); err == nil {
		t.Fatal("clearing only the start time must be refused")
	}
	clearAll := &Program{
		ConstraintWeekDays:  nullable.NewNullNullable[vo.CampaignWeekDays](),
		ConstraintStartTime: nullable.NewNullNullable[vo.CampaignTimeConstraint](),
		ConstraintEndTime:   nullable.NewNullNullable[vo.CampaignTimeConstraint](),
	}
	if err := clearAll.ValidateUpdate(stored, time.Now()); err != nil {
		t.Fatalf("clearing the whole window must be allowed: %v", err)
	}
}
