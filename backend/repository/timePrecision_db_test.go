package repository

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/utils"
	"gorm.io/gorm/clause"
)

// TestTimeCompareAndSwapPrecision checks how a stored time compares with a
// Go time on each engine. postgres keeps microseconds: pgx sends a time.Time
// in binary and drops the nanoseconds, the server rounds a time written as
// text. So a compare and swap matches when the stored value and the compared
// value are both a time.Time, or the compared value was read back from the
// row, and misses when the row was written as nanosecond text and compared
// with the time.Time it was made from.
func TestTimeCompareAndSwapPrecision(t *testing.T) {
	db := newProgramTestDB(t)
	// 999 ns past a whole microsecond: truncating and rounding differ
	at := time.Date(2026, 3, 4, 5, 6, 7, 123456999, time.UTC)
	add := func(value any) *uuid.UUID {
		t.Helper()
		id := uuid.New()
		if err := db.Create(&database.Program{ID: &id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "p " + id.String()}).Error; err != nil {
			t.Fatalf("program: %v", err)
		}
		if err := db.Model(&database.Program{}).Where("id = ?", id).
			UpdateColumn("replan_pending_at", value).Error; err != nil {
			t.Fatalf("mark: %v", err)
		}
		return &id
	}
	matches := func(id *uuid.UUID, value any) bool {
		t.Helper()
		var n int64
		if err := db.Model(&database.Program{}).
			Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).
			Where(clause.Eq{Column: clause.Column{Name: "replan_pending_at"}, Value: value}).
			Count(&n).Error; err != nil {
			t.Fatalf("count: %v", err)
		}
		return n == 1
	}
	readBack := func(id *uuid.UUID) time.Time {
		t.Helper()
		var row database.Program
		if err := db.Where("id = ?", id).First(&row).Error; err != nil {
			t.Fatalf("read: %v", err)
		}
		return *row.ReplanPendingAt
	}

	// a time written and compared as a time.Time
	byTime := add(at)
	if !matches(byTime, at) {
		t.Fatal("a time.Time written and compared does not match")
	}
	if !matches(byTime, readBack(byTime)) {
		t.Fatal("the read back value does not match")
	}
	// text written, compared with the read back value: postgres compares
	// instants and matches, sqlite compares the RFC 3339 text with the text
	// the driver makes of a time.Time and never matches
	byText := add(utils.RFC3339UTC(at))
	if matches(byText, readBack(byText)) != testdb.IsPostgres() {
		t.Fatal("text written, compare with the read back value")
	}
	// text written and compared as the same text matches on both
	if !matches(byText, utils.RFC3339UTC(at)) {
		t.Fatal("text written and compared as text does not match")
	}
	if testdb.IsPostgres() {
		// text is rounded by the server, a time.Time truncated by pgx
		if matches(byText, at) {
			t.Fatal("expected postgres to round text and truncate time.Time")
		}
		if !matches(byText, at.Truncate(time.Microsecond).Add(time.Microsecond)) {
			t.Fatal("expected the text to be rounded up")
		}
	}
	// a value truncated to microseconds and written as text matches the
	// truncated time.Time on postgres
	us := at.Truncate(time.Microsecond)
	byTextUS := add(utils.RFC3339UTC(us))
	if testdb.IsPostgres() && !matches(byTextUS, us) {
		t.Fatal("truncated text does not match the truncated time on postgres")
	}
}
