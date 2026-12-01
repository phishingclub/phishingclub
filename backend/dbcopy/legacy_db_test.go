package dbcopy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
	"gorm.io/gorm"
)

// legacySchemaFile is the schema a fresh v1.9.1 install made on sqlite: the
// gorm AutoMigrate of that release and its startup migration, dumped from
// sqlite_master. It still has the four rate columns of campaign_stats,
// removed in v1.10.0.
const legacySchemaFile = "testdata/v1.9.1_schema.sql"

// loadLegacySchema runs the statements of the v1.9.1 schema
func loadLegacySchema(db *gorm.DB) error {
	b, err := os.ReadFile(legacySchemaFile)
	if err != nil {
		return err
	}
	for _, stmt := range strings.Split(string(b), "\n;") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if err := db.Exec(stmt).Error; err != nil {
			return err
		}
	}
	return nil
}

// TestCopyLegacySchema copies an install made by v1.9.1 and upgraded by the
// schema build of this version, as a server start upgrades it. The columns
// v1.10.0 removed are kept by sqlite with a value in every row; they are
// left out and listed, not refused. A column declared BOOLEAN is read as
// the application reads it: an integer above 0 is true. The startup
// migration adds some columns as BOOLEAN, the schema build of the next
// start turns them into numeric, so the column is made BOOLEAN after it.
func TestCopyLegacySchema(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	srcPath := filepath.Join(t.TempDir(), "legacy.db")
	facts, err := buildFixtureOn(t, srcPath, loadLegacySchema)
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	w := openSQLiteFile(t, srcPath)
	for _, stmt := range []string{
		"ALTER TABLE email_attachments DROP COLUMN is_inline",
		"ALTER TABLE email_attachments ADD COLUMN is_inline BOOLEAN NOT NULL DEFAULT 0",
	} {
		if err := w.Exec(stmt).Error; err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	var declared string
	if err := w.Raw("SELECT type FROM pragma_table_info('email_attachments') WHERE name = 'is_inline'").Scan(&declared).Error; err != nil || declared != "BOOLEAN" {
		t.Fatalf("is_inline declared %q, %v", declared, err)
	}
	for _, stmt := range []string{
		"UPDATE campaign_stats SET open_rate = 0.5, click_rate = 0.25, submission_rate = 0.125, report_rate = 1",
		"UPDATE email_attachments SET is_inline = 2 WHERE rowid = 1",
		"UPDATE email_attachments SET is_inline = 0 WHERE rowid = 2",
	} {
		if err := w.Exec(stmt).Error; err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	closeDB(t, w)

	target := openTarget(t, testdb.NewPostgresDatabase(t, true))
	rep, err := runCopy(t, srcPath, target, nil)
	if err != nil || !rep.Committed {
		t.Fatalf("copy of an upgraded v1.9.1 install: %v", err)
	}
	if len(rep.UnknownColumns) != 0 || len(rep.UnknownTables) != 0 {
		t.Fatalf("unknown data: %+v %+v", rep.UnknownColumns, rep.UnknownTables)
	}
	legacy := map[string]int64{}
	for _, c := range rep.LegacyColumns {
		legacy[c.Table+"."+c.Column] = c.Values
	}
	var stats int64
	for _, tr := range rep.Tables {
		if tr.Name == "campaign_stats" {
			stats = tr.SourceRows
		}
	}
	for _, col := range legacyColumns["campaign_stats"] {
		if n := legacy["campaign_stats."+col]; stats == 0 || n != stats {
			t.Errorf("campaign_stats.%s: %d values listed, %d rows", col, n, stats)
		}
	}
	var out strings.Builder
	rep.Print(&out)
	if !strings.Contains(out.String(), "Left over from earlier versions") || !strings.Contains(out.String(), "campaign_stats.open_rate") {
		t.Fatalf("report:\n%s", out.String())
	}

	src, err := OpenSource(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB(t, src)
	compareCopied(t, src, target, rep, facts)
	var inline []bool
	if err := target.Raw("SELECT is_inline FROM email_attachments ORDER BY email_id, attachment_id").Scan(&inline).Error; err != nil {
		t.Fatal(err)
	}
	var app []database.EmailAttachment
	if err := src.Order("email_id").Order("attachment_id").Find(&app).Error; err != nil {
		t.Fatal(err)
	}
	trues := 0
	for i := range app {
		if app[i].IsInline != inline[i] {
			t.Errorf("email_attachments row %d: sqlite reads %v, postgres has %v", i, app[i].IsInline, inline[i])
		}
		if inline[i] {
			trues++
		}
	}
	if trues == 0 {
		t.Fatal("the BOOLEAN column with 2 was not copied as true")
	}
}
