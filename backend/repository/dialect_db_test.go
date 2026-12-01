package repository

import (
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/phishingclub/phishingclub/testdb"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// dialectRow is a row of the table the dialect tests read
type dialectRow struct {
	ID     int `gorm:"primaryKey;autoIncrement:false"`
	SeenAt *time.Time
	Name   *string
	Ref    *string
}

func (dialectRow) TableName() string { return "dialect_rows" }

// dialectTimes are the stored times of the dialect rows, some close to a day,
// week and month edge. Rows 1 to 3 are written as time values by the driver,
// rows 4 to 6 as RFC3339 text, the two forms sqlite holds.
var dialectTimes = map[int]time.Time{
	1: time.Date(2026, 11, 29, 23, 30, 0, 0, time.UTC),          // a Sunday
	2: time.Date(2026, 11, 30, 0, 15, 0, 123000000, time.UTC),   // a Monday
	3: time.Date(2026, 12, 31, 23, 59, 59, 999000000, time.UTC), // end of a year
	4: time.Date(2026, 3, 1, 0, 30, 0, 0, time.UTC),
	5: time.Date(2026, 2, 28, 22, 0, 0, 500000000, time.UTC),
	6: time.Date(2027, 1, 4, 4, 0, 0, 0, time.UTC),
}

// dialectNames are the names of the rows, nil is null
var dialectNames = map[int]*string{
	1: strPtr("beta"), 2: strPtr("Alpha"), 3: nil, 4: strPtr("alpha2"), 5: strPtr("Gamma"), 6: nil,
}

func strPtr(s string) *string { return &s }

// openDialectDBs opens the test database, and on a postgres run also a sqlite
// database, both filled with the same rows, so a test can read the same data
// through both engines
func openDialectDBs(t *testing.T) []*gorm.DB {
	t.Helper()
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "dialect.db"))
	if err != nil {
		t.Fatal(err)
	}
	dbs := []*gorm.DB{db}
	if testdb.IsPostgres() {
		// a second engine for the comparison, opened without testdb so the
		// engine of the process stays postgres. The expressions here pick
		// their SQL and quoting from the statement.
		other, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "dialect_sqlite.db")), &gorm.Config{
			Logger: logger.Default.LogMode(logger.Silent),
		})
		if err != nil {
			t.Fatal(err)
		}
		dbs = append(dbs, other)
	}
	for _, d := range dbs {
		if err := d.AutoMigrate(&dialectRow{}); err != nil {
			t.Fatal(err)
		}
		for id := 1; id <= 6; id++ {
			at := dialectTimes[id]
			if id <= 3 {
				if err := d.Create(&dialectRow{ID: id, SeenAt: &at, Name: dialectNames[id]}).Error; err != nil {
					t.Fatal(err)
				}
				continue
			}
			if err := d.Exec("INSERT INTO dialect_rows (id, seen_at, name) VALUES (?, ?, ?)",
				id, at.Format(time.RFC3339Nano), dialectNames[id]).Error; err != nil {
				t.Fatal(err)
			}
		}
		if err := d.Exec("INSERT INTO dialect_rows (id, seen_at, name) VALUES (?, ?, ?)", 7, nil, "null time").Error; err != nil {
			t.Fatal(err)
		}
	}
	return dbs
}

// TestDialectJulianDay checks the julian day of a time reads back as the
// stored time to the millisecond on each engine
func TestDialectJulianDay(t *testing.T) {
	for _, db := range openDialectDBs(t) {
		var rows []struct {
			ID     int
			Julian *float64
		}
		err := db.Table("dialect_rows").
			Select("id, ? AS julian", julianDay(clause.Column{Name: "seen_at"})).
			Order("id").Scan(&rows).Error
		if err != nil {
			t.Fatalf("%s: %v", db.Dialector.Name(), err)
		}
		if len(rows) != 7 {
			t.Fatalf("%s: rows %d", db.Dialector.Name(), len(rows))
		}
		for _, r := range rows {
			want, ok := dialectTimes[r.ID]
			if !ok {
				if r.Julian != nil {
					t.Fatalf("%s: null time gave %v", db.Dialector.Name(), *r.Julian)
				}
				continue
			}
			got := julianToTime(*r.Julian)
			if d := got.Sub(want.Truncate(time.Millisecond)); d < -time.Millisecond || d > time.Millisecond {
				t.Fatalf("%s row %d: julian time %v, want %v", db.Dialector.Name(), r.ID, got, want)
			}
		}
	}
}

// TestDialectTimeBefore checks the time compare of two columns and of a
// column and a value on each engine
func TestDialectTimeBefore(t *testing.T) {
	edge := time.Date(2026, 11, 30, 0, 15, 0, 123000000, time.UTC)
	for _, db := range openDialectDBs(t) {
		ids := []int{}
		err := db.Table("dialect_rows").
			Where(timeBefore(clause.Column{Name: "seen_at"}, edge)).
			Order("id").Pluck("id", &ids).Error
		if err != nil {
			t.Fatalf("%s: %v", db.Dialector.Name(), err)
		}
		if want := []int{1, 4, 5}; !reflect.DeepEqual(ids, want) {
			t.Fatalf("%s: before %v, want %v", db.Dialector.Name(), ids, want)
		}
		// queuedBefore and columnAfter bind the value in the layout of the
		// engine
		n := int64(0)
		if err := db.Table("dialect_rows AS campaign_recipients").
			Select("COUNT(*)").
			Where(clause.Expr{SQL: "? IS NOT NULL", Vars: []any{clause.Column{Table: "campaign_recipients", Name: "seen_at"}}}).
			Where(columnAfter("seen_at", edge.Add(-time.Second))).
			Scan(&n).Error; err != nil {
			t.Fatalf("%s: %v", db.Dialector.Name(), err)
		}
		if n != 3 {
			t.Fatalf("%s: after count %d, want 3", db.Dialector.Name(), n)
		}
	}
}

// TestDialectTimelineDay checks the day and week of a stored UTC time moved
// by an offset are the same on each engine and as computed in Go
func TestDialectTimelineDay(t *testing.T) {
	offsets := []int{0, 3600, -18000, 45 * 60}
	at := clause.Column{Name: "seen_at"}
	for _, db := range openDialectDBs(t) {
		for _, offset := range offsets {
			for _, week := range []bool{false, true} {
				var rows []struct {
					ID  int
					Day *string
				}
				move := func(d Dialect) any { return d.timelineOffset(offset) }
				err := db.Table("dialect_rows").
					Select("id, ? AS day", timelineDay(at, move, week)).
					Order("id").Scan(&rows).Error
				if err != nil {
					t.Fatalf("%s: %v", db.Dialector.Name(), err)
				}
				for _, r := range rows {
					stored, ok := dialectTimes[r.ID]
					if !ok {
						if r.Day != nil {
							t.Fatalf("%s: null time gave %q", db.Dialector.Name(), *r.Day)
						}
						continue
					}
					local := stored.Add(time.Duration(offset) * time.Second)
					if week {
						back := (int(local.Weekday()) + 6) % 7
						local = local.AddDate(0, 0, -back)
					}
					want := local.Format("2006-01-02")
					if r.Day == nil || *r.Day != want {
						t.Fatalf("%s row %d offset %d week %v: day %v, want %s", db.Dialector.Name(), r.ID, offset, week, r.Day, want)
					}
				}
			}
		}
		// the offset picked per span by a CASE, as the outcome counts do
		spans := []ProgramTimelineSpan{
			{From: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Offset: 3600},
			{From: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC), Offset: 7200},
		}
		var rows []struct {
			ID  int
			Day string
		}
		err := db.Table("dialect_rows").
			Select("id, ? AS day", timelineDay(at, timelineModifier(at, spans), false)).
			Where(clause.Expr{SQL: "? IS NOT NULL", Vars: []any{at}}).
			Order("id").Scan(&rows).Error
		if err != nil {
			t.Fatalf("%s: %v", db.Dialector.Name(), err)
		}
		for _, r := range rows {
			stored := dialectTimes[r.ID]
			offset := 7200
			if stored.Before(spans[0].To) {
				offset = 3600
			}
			want := stored.Add(time.Duration(offset) * time.Second).Format("2006-01-02")
			if r.Day != want {
				t.Fatalf("%s row %d spans: day %s, want %s", db.Dialector.Name(), r.ID, r.Day, want)
			}
		}
	}
}

// TestDialectMonthStart checks an update to the start of the month of a
// stored time on each engine
func TestDialectMonthStart(t *testing.T) {
	for _, db := range openDialectDBs(t) {
		if err := db.Table("dialect_rows").Where("id IN ?", []int{3, 5}).
			Updates(map[string]any{"seen_at": monthStart(clause.Column{Name: "seen_at"})}).Error; err != nil {
			t.Fatalf("%s: %v", db.Dialector.Name(), err)
		}
		var rows []dialectRow
		if err := db.Where("id IN ?", []int{3, 5}).Order("id").Find(&rows).Error; err != nil {
			t.Fatalf("%s: %v", db.Dialector.Name(), err)
		}
		want := []time.Time{
			time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
			time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
		}
		for i, r := range rows {
			if r.SeenAt == nil || !r.SeenAt.Equal(want[i]) {
				t.Fatalf("%s row %d: %v, want %v", db.Dialector.Name(), r.ID, r.SeenAt, want[i])
			}
		}
	}
}

// TestDialectNullSafeAndLike checks the null safe compares and the case
// insensitive LIKE on each engine
func TestDialectNullSafeAndLike(t *testing.T) {
	for _, db := range openDialectDBs(t) {
		name := clause.Column{Name: "name"}
		pick := func(cond clause.Expression) []int {
			ids := []int{}
			if err := db.Table("dialect_rows").Where(cond).Order("id").Pluck("id", &ids).Error; err != nil {
				t.Fatalf("%s: %v", db.Dialector.Name(), err)
			}
			return ids
		}
		if got, want := pick(nullSafeEqual(name, nil)), []int{3, 6}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: is null %v, want %v", db.Dialector.Name(), got, want)
		}
		if got, want := pick(nullSafeEqual(name, "beta")), []int{1}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: is beta %v, want %v", db.Dialector.Name(), got, want)
		}
		if got, want := pick(nullSafeNotEqual(name, "beta")), []int{2, 3, 4, 5, 6, 7}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: is not beta %v, want %v", db.Dialector.Name(), got, want)
		}
		if got, want := pick(nullSafeNotEqual(name, clause.Column{Name: "ref"})), []int{1, 2, 4, 5, 7}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: is not ref %v, want %v", db.Dialector.Name(), got, want)
		}
		if got, want := pick(like(name, "%ALPHA%")), []int{2, 4}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: like %v, want %v", db.Dialector.Name(), got, want)
		}
		// the underscore is escaped, alpha2 has no a_ in it
		if got := pick(likeEscape(name, `%a\_%`, `\`)); len(got) != 0 {
			t.Fatalf("%s: like escape %v, want none", db.Dialector.Name(), got)
		}
		if got, want := pick(likeEscape(name, `%h_2%`, `\`)), []int{4}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: like underscore %v, want %v", db.Dialector.Name(), got, want)
		}
	}
}

// TestDialectOrderBy checks a sort of the allowlist kind ignores letter case
// and puts nulls first ascending and last descending on each engine, and a
// search matches text and time columns without letter case
func TestDialectOrderBy(t *testing.T) {
	name := col("dialect_rows", "name")
	at := col("dialect_rows", "seen_at")
	nameRef := ColumnRef("dialect_rows", "name")
	atRef := ColumnRef("dialect_rows", "seen_at")
	for _, db := range openDialectDBs(t) {
		order := func(column string, desc bool) []int {
			q, err := WithOrderBy(db.Table("dialect_rows"), column, desc, name, at)
			if err != nil {
				t.Fatalf("%s: %v", db.Dialector.Name(), err)
			}
			ids := []int{}
			if err := q.Order("id").Pluck("id", &ids).Error; err != nil {
				t.Fatalf("%s: %v", db.Dialector.Name(), err)
			}
			return ids
		}
		if got, want := order(nameRef, false), []int{3, 6, 2, 4, 1, 5, 7}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: name asc %v, want %v", db.Dialector.Name(), got, want)
		}
		if got, want := order(nameRef, true), []int{7, 5, 1, 4, 2, 3, 6}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: name desc %v, want %v", db.Dialector.Name(), got, want)
		}
		if got, want := order(atRef, false), []int{7, 5, 4, 1, 2, 3, 6}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: at asc %v, want %v", db.Dialector.Name(), got, want)
		}
		if got, want := order(atRef, true), []int{6, 3, 2, 1, 4, 5, 7}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: at desc %v, want %v", db.Dialector.Name(), got, want)
		}
		// a name is compared by its table and column, however it is quoted
		for _, quoted := range []string{`"dialect_rows"."seen_at"`, "`dialect_rows`.`seen_at`"} {
			if got, want := order(quoted, true), []int{6, 3, 2, 1, 4, 5, 7}; !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: quoted at desc %v, want %v", db.Dialector.Name(), got, want)
			}
		}
		if _, err := WithOrderBy(db, ColumnRef("dialect_rows", "ref"), false, name, at); err == nil {
			t.Fatalf("%s: a column off the allowlist must be refused", db.Dialector.Name())
		}
		search := func(text string) []int {
			ids := []int{}
			q := db.Table("dialect_rows").Where(searchCondition(dialectOf(db), []clause.Column{name}, "%"+text+"%"))
			if err := q.Order("id").Pluck("id", &ids).Error; err != nil {
				t.Fatalf("%s: %v", db.Dialector.Name(), err)
			}
			sort.Ints(ids)
			return ids
		}
		if got, want := search("ALPHA"), []int{2, 4}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: search %v, want %v", db.Dialector.Name(), got, want)
		}
		ids := []int{}
		q := db.Table("dialect_rows").Where(searchCondition(dialectOf(db), []clause.Column{at}, "%2026-12-31%"))
		if err := q.Pluck("id", &ids).Error; err != nil {
			t.Fatalf("%s: %v", db.Dialector.Name(), err)
		}
		if !reflect.DeepEqual(ids, []int{3}) {
			t.Fatalf("%s: time search %v, want [3]", db.Dialector.Name(), ids)
		}
	}
}

// TestParseColumnToken checks the column forms the allowlists hold
func TestParseColumnToken(t *testing.T) {
	cases := map[string]clause.Column{
		"`campaigns`.`name`":      {Table: "campaigns", Name: "name"},
		`"campaigns"."name"`:      {Table: "campaigns", Name: "name"},
		"campaign_recipients.id":  {Table: "campaign_recipients", Name: "id"},
		"is_repeat_offender":      {Name: "is_repeat_offender"},
		"`before_landing_page`.x": {},
	}
	for in, want := range cases {
		got, ok := parseColumnToken(in)
		if want == (clause.Column{}) {
			if ok {
				t.Fatalf("%q: want refused, got %v", in, got)
			}
			continue
		}
		if !ok || got != want {
			t.Fatalf("%q: got %v %v, want %v", in, got, ok, want)
		}
	}
	for _, bad := range []string{"name; DROP TABLE x", "`a`.`b` DESC", "\"a\".`b`", "a.b.c", "LOWER(name)", ""} {
		if _, ok := parseColumnToken(bad); ok {
			t.Fatalf("%q must not parse", bad)
		}
	}
}
