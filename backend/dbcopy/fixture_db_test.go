package dbcopy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/config"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/seed"
	"github.com/phishingclub/phishingclub/testdb"
	"go.uber.org/zap"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

// The copy tests build a sqlite database in a test process whose engine is
// postgres, so the fixture never uses testdb.Open or a repository: plain
// gorm.Open on the file, seed.MigrateSchema (database package code only,
// engine read per handle) and gorm writes on that handle.

// fixture rows per table, more for the tables with a seq column so rowids
// can have gaps
const (
	fixtureRows    = 3
	fixtureSeqRows = 12
)

// fixtureBase is the time the generated rows start at
var fixtureBase = time.Date(2025, 3, 4, 5, 6, 7, 123456789, time.UTC)

// latin1Page is page content with a Latin-1 byte and a NUL, as a Bait Box
// package with a Latin-1 file installed it on sqlite
const latin1Page = "<html><body>caf\xe9 \x00 menu</body></html>"

var (
	fixtureOnce sync.Once
	fixtureFile string
	fixtureInfo *fixtureFacts
	fixtureErr  error
)

// fixtureFacts are values of the fixture the tests check
type fixtureFacts struct {
	// unedited and edited are the page ids of the two installed Bait Box
	// pages with cleaned text, the second edited after its install
	unedited, edited string
	// uneditedResource and editedResource are their installed_resources ids
	uneditedResource, editedResource string
	editedBaseline                   string
	// cleanedText is a column with cleaned text
	cleanedTable, cleanedColumn string
	// varcharTable and varcharColumn hold a value of exactly its limit
	varcharTable, varcharColumn string
}

// openSQLiteFile opens a sqlite file for writing with plain gorm
func openSQLiteFile(t testing.TB, path string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:"+path+"?_foreign_keys=ON"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

// newSource returns the path of a copy of the fixture sqlite file
func newSource(t testing.TB) (string, *fixtureFacts) {
	t.Helper()
	testdb.SkipUnlessPostgres(t)
	fixtureOnce.Do(func() {
		dir, err := os.MkdirTemp("", "pccopy")
		if err != nil {
			fixtureErr = err
			return
		}
		fixtureFile = filepath.Join(dir, "fixture.db")
		fixtureInfo, fixtureErr = buildFixture(t, fixtureFile)
	})
	if fixtureErr != nil {
		t.Fatalf("fixture: %v", fixtureErr)
	}
	b, err := os.ReadFile(fixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "source.db")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, fixtureInfo
}

// scratchPlan builds the schema in a new postgres database and returns the
// copy plan of it
func scratchPlan(t testing.TB) []*table {
	t.Helper()
	testdb.SkipUnlessPostgres(t)
	db := openTarget(t, testdb.NewPostgresDatabase(t, true))
	if err := seed.MigrateSchema(db, zap.NewNop().Sugar()); err != nil {
		t.Fatalf("schema: %v", err)
	}
	plan, err := buildPlan(db)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	return plan
}

// openTarget opens a postgres test database the way the command does
func openTarget(t testing.TB, dsn string) *gorm.DB {
	t.Helper()
	conf := config.NewProductionDefaultConfig()
	conf.SetDatabaseEngine(config.DatabaseEnginePostgres)
	conf.SetDatabaseDSN(dsn)
	db, err := database.FromConfig(*conf)
	if err != nil {
		t.Fatalf("open target: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

// fixtureValue makes the value of row i of a column
func fixtureValue(t *table, c *column, i int, parents map[string][]map[string]any) any {
	for _, fk := range t.fks {
		if fk.column == c.name {
			rows := parents[fk.parent]
			return rows[i%len(rows)][fk.parentColumn]
		}
	}
	// a reference without a constraint, such as campaigns.webhook_id, points
	// at a real row as the application writes it
	if c.kind == kindUUID && strings.HasSuffix(c.name, "_id") {
		base := strings.TrimSuffix(c.name, "_id")
		for _, name := range []string{base + "s", strings.TrimSuffix(base, "y") + "ies", base + "es"} {
			if rows := parents[name]; len(rows) > 0 {
				if id, ok := rows[i%len(rows)]["id"]; ok {
					return id
				}
			}
		}
	}
	switch c.kind {
	case kindUUID:
		return uuid.NewString()
	case kindTime:
		return fixtureBase.Add(time.Duration(i) * time.Minute)
	case kindBool:
		return i%2 == 1
	case kindInt:
		return int64(i + 1)
	case kindFloat:
		return float64(i) + 0.5
	case kindBytes:
		return []byte{byte(i), 0, 0xff}
	}
	s := fmt.Sprintf("%s %s %d", t.name, c.name, i)
	if c.maxLen > 0 && len(s) > c.maxLen {
		s = fmt.Sprintf("%s%d", c.name, i)
		if len(s) > c.maxLen {
			s = s[len(s)-c.maxLen:]
		}
	}
	return s
}

// buildFixture writes a sqlite database with rows in every table of the
// application, and the edge values the copy must handle
func buildFixture(t testing.TB, path string) (*fixtureFacts, error) {
	return buildFixtureOn(t, path, nil)
}

// buildFixtureOn is buildFixture on a database that before has set up
// first, such as the schema of an older release that the schema build of
// this version then upgrades, as a server start does
func buildFixtureOn(t testing.TB, path string, before func(*gorm.DB) error) (*fixtureFacts, error) {
	plan := scratchPlan(t)
	src := openSQLiteFile(t, path)
	// write ahead log as the application opens it
	if err := src.Exec("PRAGMA journal_mode=WAL").Error; err != nil {
		return nil, err
	}
	if before != nil {
		if err := before(src); err != nil {
			return nil, err
		}
	}
	if err := seed.MigrateSchema(src, zap.NewNop().Sugar()); err != nil {
		return nil, fmt.Errorf("sqlite schema: %w", err)
	}
	// the options, events and roles the startup seeds, so the startup after
	// the copy adds nothing to these
	if err := seed.SeedSettings(src, false); err != nil {
		return nil, err
	}
	facts := &fixtureFacts{}
	rows := map[string][]map[string]any{}
	for _, t := range plan {
		var batch []map[string]any
		switch t.name {
		case database.EVENT_TABLE:
			for _, name := range data.Events {
				batch = append(batch, map[string]any{"id": uuid.NewString(), "name": name})
			}
		case "roles":
			for _, name := range []string{data.RoleSuperAdministrator, data.RoleCompanyUser} {
				batch = append(batch, map[string]any{"id": uuid.NewString(), "name": name})
			}
		case "options":
			batch = append(batch, map[string]any{"id": uuid.NewString(), "key": data.OptionKeyDevelopmentSeeded, "value": data.OptionValueSeeded})
		default:
			n := fixtureRows
			if t.seq {
				n = fixtureSeqRows
			}
			for i := 0; i < n; i++ {
				row := map[string]any{}
				for _, c := range t.read {
					row[c.name] = fixtureValue(t, c, i, rows)
				}
				batch = append(batch, row)
			}
		}
		for _, row := range batch {
			for _, c := range t.read {
				if _, ok := row[c.name]; !ok {
					row[c.name] = fixtureValue(t, c, 0, rows)
				}
			}
		}
		if err := src.Table(t.name).Create(&batch).Error; err != nil {
			return nil, fmt.Errorf("fixture rows of %s: %w", t.name, err)
		}
		if t.name == "options" {
			// the options SeedSettings made
			var all []map[string]any
			if err := src.Table(t.name).Find(&all).Error; err != nil {
				return nil, err
			}
			batch = all
		}
		rows[t.name] = batch
	}
	if err := fixtureEdges(src, plan, rows, facts); err != nil {
		return nil, err
	}
	// the file is copied per test, so everything must be in the main file
	if err := src.Exec("PRAGMA wal_checkpoint(TRUNCATE)").Error; err != nil {
		return nil, err
	}
	sqlDB, err := src.DB()
	if err != nil {
		return nil, err
	}
	if err := sqlDB.Close(); err != nil {
		return nil, err
	}
	return facts, nil
}

// sqliteFingerprint is the Bait Box page fingerprint as sqlite computes it
func sqliteFingerprint(name, content string) string {
	h := sha256.Sum256([]byte(strings.TrimSpace(name) + "\x00" + strings.TrimSpace(content)))
	return hex.EncodeToString(h[:])
}

// fixtureEdges writes the values that need care: every time format mattn
// reads, integer times, NULLs, text postgres cleans, a varchar at its
// limit, rowid gaps, a soft deleted user and installed Bait Box pages
func fixtureEdges(src *gorm.DB, plan []*table, rows map[string][]map[string]any, facts *fixtureFacts) error {
	exec := func(sql string, args ...any) error {
		if err := src.Exec(sql, args...).Error; err != nil {
			return fmt.Errorf("%s: %w", sql, err)
		}
		return nil
	}
	// every time form the dev database holds, and integer seconds and
	// milliseconds, so created_at order differs from rowid order
	times := []any{
		"2025-01-02T03:04:05.123456789Z",
		"2025-01-02T03:04:05Z",
		"2025-01-02 03:04:05.5+02:00",
		"2025-01-02 03:04:05.25-07:00",
		"2025-01-02 03:04:05+07:00",
		"2025-01-02 03:04:05",
		int64(1735787045),
		int64(1735787045123),
		"2024-12-31T23:59:59.1Z",
	}
	for i, v := range times {
		if err := exec("UPDATE campaign_events SET created_at = ? WHERE rowid = ?", v, i+1); err != nil {
			return err
		}
	}
	// gaps in the rowids
	if err := exec("DELETE FROM campaign_events WHERE rowid IN (2, 5)"); err != nil {
		return err
	}
	// a recipient deleted for a gap, with the rows under it
	var gone string
	if err := src.Raw("SELECT id FROM recipients WHERE rowid = 10").Scan(&gone).Error; err != nil {
		return err
	}
	if err := deleteCascade(src, plan, database.RECIPIENT_TABLE, "id", gone); err != nil {
		return err
	}
	// a soft deleted user
	if err := exec("UPDATE users SET deleted_at = ? WHERE rowid = 2", fixtureBase); err != nil {
		return err
	}
	// NULL in every nullable column that the entity reads as a pointer, on
	// the last row of each table
	for _, m := range seed.SchemaTables() {
		s, err := schema.Parse(m, &sync.Map{}, src.NamingStrategy)
		if err != nil {
			return err
		}
		var t *table
		for _, pt := range plan {
			if pt.name == s.Table {
				t = pt
			}
		}
		if t == nil {
			return fmt.Errorf("no plan table %s", s.Table)
		}
		for _, f := range s.Fields {
			if f.DBName == "" || f.PrimaryKey || f.FieldType.Kind() != reflect.Ptr {
				continue
			}
			var c *column
			for _, tc := range t.read {
				if tc.name == f.DBName {
					c = tc
				}
			}
			if c == nil || !c.nullable || isForeignKey(t, c.name) {
				continue
			}
			err := src.Exec(
				"UPDATE ? SET ? = NULL WHERE rowid = (SELECT MAX(rowid) FROM ?)",
				clauseTable(t.name), clauseColumn(c.name), clauseTable(t.name),
			).Error
			if err != nil {
				return fmt.Errorf("null %s.%s: %w", t.name, c.name, err)
			}
		}
	}
	// text postgres cleans: Bait Box pages, one not edited since its install
	// and one edited, both with a Latin-1 byte and a NUL
	pages := rows[database.PAGE_TABLE]
	facts.unedited = pages[0]["id"].(string)
	facts.edited = pages[1]["id"].(string)
	facts.cleanedTable, facts.cleanedColumn = database.PAGE_TABLE, "content"
	if err := exec("UPDATE pages SET name = ?, content = ? WHERE id = ?", "Login", latin1Page, facts.unedited); err != nil {
		return err
	}
	if err := exec("UPDATE pages SET name = ?, content = ? WHERE id = ?", "Edited", latin1Page+" edited", facts.edited); err != nil {
		return err
	}
	res := rows[database.INSTALLED_RESOURCE_TABLE]
	facts.uneditedResource = res[0]["id"].(string)
	facts.editedResource = res[1]["id"].(string)
	facts.editedBaseline = sqliteFingerprint("Edited", latin1Page)
	if err := exec(
		"UPDATE installed_resources SET resource_type = 'page', resource_id = ?, installed_content_hash = ? WHERE id = ?",
		facts.unedited, sqliteFingerprint("Login", latin1Page), facts.uneditedResource,
	); err != nil {
		return err
	}
	if err := exec(
		"UPDATE installed_resources SET resource_type = 'page', resource_id = ?, installed_content_hash = ? WHERE id = ?",
		facts.edited, facts.editedBaseline, facts.editedResource,
	); err != nil {
		return err
	}
	// a NUL and invalid UTF-8 in a plain text column too
	if err := exec("UPDATE campaign_events SET user_agent = ? WHERE rowid = 3", "agent \x00 \xff\xfe"); err != nil {
		return err
	}
	// a multibyte value of exactly the limit of a varchar column
	for _, t := range plan {
		for _, c := range t.read {
			if c.kind != kindText || c.maxLen == 0 || c.maxLen > 255 || isForeignKey(t, c.name) {
				continue
			}
			v := strings.Repeat("é", c.maxLen)
			err := src.Exec("UPDATE ? SET ? = ? WHERE rowid = 1", clauseTable(t.name), clauseColumn(c.name), v).Error
			if err != nil {
				continue
			}
			facts.varcharTable, facts.varcharColumn = t.name, c.name
			return nil
		}
	}
	return nil
}

// deleteCascade deletes the rows of table whose column holds value, and
// first every row that points at them
func deleteCascade(src *gorm.DB, plan []*table, name, col string, value any) error {
	var ids []string
	if err := src.Raw("SELECT ? FROM ? WHERE ? = ?", clauseColumn("id"), clauseTable(name), clauseColumn(col), value).Scan(&ids).Error; err != nil {
		// a table without an id column has no children
		ids = nil
	}
	for _, t := range plan {
		for _, fk := range t.fks {
			if fk.parent != name {
				continue
			}
			for _, id := range ids {
				if err := deleteCascade(src, plan, t.name, fk.column, id); err != nil {
					return err
				}
			}
		}
	}
	return src.Exec("DELETE FROM ? WHERE ? = ?", clauseTable(name), clauseColumn(col), value).Error
}

// clauseTable and clauseColumn name a table and a column in test SQL
func clauseTable(name string) clause.Table   { return clause.Table{Name: name} }
func clauseColumn(name string) clause.Column { return clause.Column{Name: name} }

// isForeignKey is true when the column is the child side of a foreign key
func isForeignKey(t *table, col string) bool {
	for _, fk := range t.fks {
		if fk.column == col {
			return true
		}
	}
	return false
}

// silentOut collects the output of a run
type silentOut struct {
	strings.Builder
}

var _ io.Writer = &silentOut{}

// runCopy runs the copy from the sqlite file into the target
func runCopy(t testing.TB, srcPath string, target *gorm.DB, mod func(*Options)) (*Report, error) {
	t.Helper()
	return runCopyCtx(t, context.Background(), srcPath, target, mod)
}

// runCopyCtx is runCopy with a context
func runCopyCtx(t testing.TB, ctx context.Context, srcPath string, target *gorm.DB, mod func(*Options)) (*Report, error) {
	t.Helper()
	src, err := OpenSource(srcPath)
	if err != nil {
		t.Fatalf("open source: %v", err)
	}
	sqlDB, _ := src.DB()
	defer sqlDB.Close()
	lock, err := database.AcquireInstanceLock(target)
	if err != nil {
		t.Fatalf("lock: %v", err)
	}
	defer func() { _ = lock.Release() }()
	opts := Options{
		Source: src,
		Target: target,
		Lock:   lock,
		Out:    &silentOut{},
		Logger: zap.NewNop().Sugar(),
	}
	if mod != nil {
		mod(&opts)
	}
	return Run(ctx, opts)
}
