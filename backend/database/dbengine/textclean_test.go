package dbengine

import (
	"database/sql"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// TestCleanText checks the cleaning rules: a NUL and each run of invalid
// bytes become one replacement, valid text stays, nothing gets longer
func TestCleanText(t *testing.T) {
	r := Replacement
	cases := []struct{ in, want string }{
		{"", ""},
		{"plain ascii", "plain ascii"},
		{"æøå 日本 😀", "æøå 日本 😀"},
		{"keeps � as it is", "keeps � as it is"},
		{"keeps " + r + " as it is", "keeps " + r + " as it is"},
		{"a\x00b", "a" + r + "b"},
		{"\x00\x00", r + r},
		{"lone \xff byte", "lone " + r + " byte"},
		{"run \xff\xfe\xfd of three", "run " + r + " of three"},
		{"cut rune \xe2\x82", "cut rune " + r},
		{"cut rune \xc3(", "cut rune " + r + "("},
		{"caf\xe9 latin1", "caf" + r + " latin1"},
		{"surrogate \xed\xa0\x80", "surrogate " + r},
		{"nul then bad \x00\xff", "nul then bad " + r + r},
		{"Mozilla\x00/5.0 \xff\xfe", "Mozilla" + r + "/5.0 " + r},
	}
	for _, c := range cases {
		got := CleanText(c.in)
		if got != c.want {
			t.Errorf("CleanText(%q) = %q, want %q", c.in, got, c.want)
		}
		if !utf8.ValidString(got) || strings.IndexByte(got, 0) >= 0 {
			t.Errorf("CleanText(%q) = %q is not clean", c.in, got)
		}
		if len(got) > len(c.in) {
			t.Errorf("CleanText(%q) grew from %d to %d bytes", c.in, len(c.in), len(got))
		}
		if utf8.RuneCountInString(got) > utf8.RuneCountInString(c.in) {
			t.Errorf("CleanText(%q) added characters", c.in)
		}
		if CleanText(got) != got {
			t.Errorf("CleanText is not stable for %q", got)
		}
	}
	// a value cut at a byte limit inside a rune stays within the limit
	cut := strings.Repeat("a", 253) + "\xe2\x82"
	if got := CleanText(cut); len(got) > 255 {
		t.Errorf("a cut rune at 255 bytes grew to %d bytes", len(got))
	}
}

type namedText string

// TestCleanValue checks which bound values are cleaned and that the memory
// of the caller is never changed
func TestCleanValue(t *testing.T) {
	r := Replacement
	dirty := "a\x00b\xff"
	clean := "a" + r + "b" + r

	if got, changed := CleanValue(dirty); !changed || got != clean {
		t.Errorf("string: %q %v", got, changed)
	}
	if got, changed := CleanValue("fine"); changed || got != "fine" {
		t.Errorf("clean string: %q %v", got, changed)
	}

	p := dirty
	got, changed := CleanValue(&p)
	gp, ok := got.(*string)
	if !changed || !ok || gp == &p || *gp != clean || p != dirty {
		t.Errorf("*string: %v %v, pointee %q", got, changed, p)
	}
	fine := "fine"
	if got, changed := CleanValue(&fine); changed || got.(*string) != &fine {
		t.Errorf("clean *string must be the same pointer")
	}
	var nilString *string
	if got, changed := CleanValue(nilString); changed || got.(*string) != nil {
		t.Errorf("nil *string: %v %v", got, changed)
	}

	if got, changed := CleanValue(sql.NullString{String: dirty, Valid: true}); !changed ||
		got != (sql.NullString{String: clean, Valid: true}) {
		t.Errorf("sql.NullString: %v %v", got, changed)
	}
	if _, changed := CleanValue(sql.NullString{String: dirty}); changed {
		t.Errorf("a NULL sql.NullString is not changed")
	}

	if got, changed := CleanValue(namedText(dirty)); !changed || got != namedText(clean) {
		t.Errorf("named string type: %#v %v", got, changed)
	}

	// a driver valuer with a string value
	if got, changed := CleanValue(sql.Null[string]{V: dirty, Valid: true}); !changed || got != clean {
		t.Errorf("valuer: %#v %v", got, changed)
	}

	arr := NewArrayParam([]any{"x", dirty, &p, 7, nil})
	got, changed = CleanValue(arr)
	ga, ok := got.(ArrayParam)
	if !changed || !ok {
		t.Fatalf("ArrayParam: %#v %v", got, changed)
	}
	if ga.FlatArray[0] != "x" || ga.FlatArray[1] != clean || *(ga.FlatArray[2].(*string)) != clean ||
		ga.FlatArray[3] != 7 || ga.FlatArray[4] != nil {
		t.Errorf("ArrayParam elements: %#v", ga.FlatArray)
	}
	if arr.FlatArray[1] != dirty || p != dirty {
		t.Errorf("the array of the caller changed: %#v", arr.FlatArray)
	}
	cleanArr := NewArrayParam([]any{"x", "y"})
	if got, changed := CleanValue(cleanArr); changed || !sameVar(got, cleanArr) {
		t.Errorf("a clean ArrayParam must be the same array")
	}

	raw := []byte(dirty)
	if got, changed := CleanValue(raw); changed || string(got.([]byte)) != dirty {
		t.Errorf("[]byte must not be touched")
	}
	id := uuid.New()
	if got, changed := CleanValue(id); changed || got != id {
		t.Errorf("uuid must not be touched")
	}
	var nilID *uuid.UUID
	if got, changed := CleanValue(nilID); changed || got.(*uuid.UUID) != nil {
		t.Errorf("nil *uuid.UUID must not be touched")
	}
	for _, v := range []any{nil, 1, int64(2), 3.5, true} {
		if got, changed := CleanValue(v); changed || got != v {
			t.Errorf("%#v must not be touched", v)
		}
	}
}

// dryRunPostgres returns a postgres db with the application dialector that
// builds statements without a server
func dryRunPostgres(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(NewPostgres(postgres.Config{DSN: "host=localhost user=none dbname=none"}), &gorm.Config{
		DryRun:                 true,
		SkipDefaultTransaction: true,
		DisableAutomaticPing:   true,
		Logger:                 logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	return db
}

type cleanRow struct {
	ID   uuid.UUID `gorm:"primaryKey"`
	Name string
	Note *string
	Raw  []byte
	Ref  *uuid.UUID
}

// TestBindVarToCleans checks the postgres dialector cleans the values a
// statement binds, in writes, WHERE values, IN lists and raw SQL, and leaves
// the values of the caller and every other type as they are
func TestBindVarToCleans(t *testing.T) {
	db := dryRunPostgres(t)
	r := Replacement
	dirty := "a\x00b\xff"
	clean := "a" + r + "b" + r
	note := dirty
	raw := []byte(dirty)
	id := uuid.New()
	row := cleanRow{ID: id, Name: dirty, Note: &note, Raw: raw}

	res := db.Create(&row)
	if res.Error != nil {
		t.Fatalf("create: %v", res.Error)
	}
	stmt := res.Statement
	want := []any{id, clean, clean, raw, nil}
	if len(stmt.Vars) != len(want) {
		t.Fatalf("create vars: %#v", stmt.Vars)
	}
	if stmt.Vars[0] != id || stmt.Vars[1] != clean || *(stmt.Vars[2].(*string)) != clean ||
		string(stmt.Vars[3].([]byte)) != dirty {
		t.Errorf("create vars: %#v", stmt.Vars)
	}
	if row.Name != dirty || note != dirty || *row.Note != dirty || string(raw) != dirty {
		t.Errorf("the row of the caller changed")
	}

	// WHERE value, IN list, map update, raw exec, named string
	cases := []struct {
		name string
		run  func(tx *gorm.DB) *gorm.DB
		want []any
	}{
		{"where", func(tx *gorm.DB) *gorm.DB { return tx.Where("name = ?", dirty).Find(&[]cleanRow{}) }, []any{clean}},
		{"in", func(tx *gorm.DB) *gorm.DB {
			return tx.Where("name IN ?", []string{"x", dirty}).Find(&[]cleanRow{})
		}, []any{"x", clean}},
		{"map updates", func(tx *gorm.DB) *gorm.DB {
			return tx.Model(&cleanRow{}).Where("id = ?", id).Updates(map[string]any{"name": dirty})
		}, []any{clean, id}},
		{"exec", func(tx *gorm.DB) *gorm.DB {
			return tx.Exec("UPDATE clean_rows SET name = ? WHERE name = ?", dirty, namedText(dirty))
		}, []any{clean, namedText(clean)}},
		{"expr", func(tx *gorm.DB) *gorm.DB {
			return tx.Model(&cleanRow{}).Where("id = ?", id).Update("name", gorm.Expr("? || ?", dirty, "x"))
		}, []any{clean, "x", id}},
		{"eq", func(tx *gorm.DB) *gorm.DB {
			return tx.Where(clause.Eq{Column: clause.Column{Name: "name"}, Value: dirty}).Find(&[]cleanRow{})
		}, []any{clean}},
	}
	for _, c := range cases {
		st := c.run(db.Session(&gorm.Session{NewDB: true})).Statement
		if len(st.Vars) < len(c.want) {
			t.Errorf("%s: vars %#v", c.name, st.Vars)
			continue
		}
		for i, w := range c.want {
			if !sameVar(st.Vars[i], w) {
				t.Errorf("%s: var %d is %#v, want %#v", c.name, i, st.Vars[i], w)
			}
		}
	}

	// an array parameter
	tx := db.Session(&gorm.Session{NewDB: true})
	st := tx.Where(AnyOf(clause.Column{Name: "name"}, []any{"x", dirty})).Find(&[]cleanRow{}).Statement
	ga, ok := st.Vars[len(st.Vars)-1].(ArrayParam)
	if !ok || ga.FlatArray[0] != "x" || ga.FlatArray[1] != clean {
		t.Errorf("array param: %#v", st.Vars)
	}

	// a nil pointer and a uuid stay as gorm bound them
	st = db.Session(&gorm.Session{NewDB: true}).Where("ref = ? AND id = ?", (*uuid.UUID)(nil), id).
		Find(&[]cleanRow{}).Statement
	if len(st.Vars) != 2 || st.Vars[0].(*uuid.UUID) != nil || st.Vars[1] != id {
		t.Errorf("nil pointer and uuid: %#v", st.Vars)
	}
}

// TestBindVarToPlaceholders checks the placeholders are numbered as the gorm
// postgres dialector numbers them, the exec mode first value included
func TestBindVarToPlaceholders(t *testing.T) {
	db := dryRunPostgres(t)
	st := db.Where("name = ? AND note = ?", "a\x00", "b").Find(&[]cleanRow{}).Statement
	if sql := st.SQL.String(); !strings.Contains(sql, "name = $1 AND note = $2") {
		t.Errorf("sql: %s", sql)
	}
	st = db.Session(&gorm.Session{NewDB: true}).Scopes(func(d *gorm.DB) *gorm.DB {
		d.Statement.Vars = append(d.Statement.Vars, pgx.QueryExecModeSimpleProtocol)
		return d
	}).Where("name = ?", "a\x00").Find(&[]cleanRow{}).Statement
	if sql := st.SQL.String(); !strings.Contains(sql, "name = $1") || st.Vars[1] != "a"+Replacement {
		t.Errorf("exec mode first: %s %#v", sql, st.Vars)
	}
}

// directPoolPatterns find code that reaches the database without gorm, so
// its bound values would not be cleaned (see BindVarTo): the pool or a
// connection of it, a new connection, or raw SQL with $n placeholders, whose
// trailing values gorm binds without the dialector
var directPoolPatterns = []*regexp.Regexp{
	regexp.MustCompile(`\.DB\(\)`),
	regexp.MustCompile(`\.ConnPool\b`),
	regexp.MustCompile(`pgx\.Connect|pgxpool\.|stdlib\.OpenDB|sql\.Open\(`),
	regexp.MustCompile(`\.Conn\(`),
	regexp.MustCompile(`\$[1-9]`),
}

// directPoolAllowed is how often each file may match directPoolPatterns.
// Each of these binds only constants or names from code, or runs on sqlite
// only, or only reads pool settings.
var directPoolAllowed = map[string]int{
	"main.go":                        1, // pool settings
	"cli/copycmd/copycmd.go":         2, // close of the copy pools
	"dbcopy/source.go":               3, // sqlite source only: pool size, data version probe
	"database/factory.go":            4, // pool settings and close
	"database/campaignRecipient.go":  1, // sqlite_master read, index name from code
	"database/indexPostgres.go":      2, // index lookup, index name from code
	"database/instanceLock.go":       7, // advisory lock, constant key, idle timeout from code
	"database/dbengine/eventLock.go": 3, // advisory lock, constant key
	"service/backup.go":              2, // sqlite checkpoint and file list
	"repository/tx.go":               1, // transaction check only
	"repository/programResults.go":   1, // pool identity only
	"install/database.go":            1, // server version only
	"utils/stringutils.go":           1, // regexp replace text, not SQL
	"testdb/testdb.go":               2, // test helper
	"testdb/template.go":             2, // test helper
}

// TestNoDirectPoolCalls scans the source of the application, tests left
// out, for database access that skips the gorm dialector and so the text
// cleaning of BindVarTo. A new place must bind only values from code, or
// clean its text with CleanText, and then be added to directPoolAllowed.
func TestNoDirectPoolCalls(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("backend root not found at %s: %v", root, err)
	}
	skipDirs := map[string]bool{"vendor": true, "frontend": true, "node_modules": true, ".dev": true, ".dev-air": true, ".git": true}
	found := map[string]int{}
	scanned := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		scanned++
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		for _, re := range directPoolPatterns {
			found[rel] += len(re.FindAllIndex(src, -1))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 100 {
		t.Fatalf("only %d source files scanned, the walk did not find the code", scanned)
	}
	for file, n := range found {
		if n > directPoolAllowed[file] {
			t.Errorf("%s: %d direct database calls, %d allowed; bound text skips the postgres cleaning", file, n, directPoolAllowed[file])
		}
	}
}
