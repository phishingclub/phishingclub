package seed

import (
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/app"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// TestInstallTwice runs the startup install and migration twice on an empty
// database with foreign keys on, the way the server opens it. The second run
// must work and, on postgres, must keep the indexes the first run made.
func TestInstallTwice(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "install.db") + "?_foreign_keys=ON"
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	repos := app.NewRepositories(db)
	log := zap.NewNop().Sugar()
	if err := initialInstallAndSeed(db, repos, log, false); err != nil {
		t.Fatalf("first install: %v", err)
	}
	before := postgresIndexOIDs(t, db)
	capture := &captureSQL{}
	capture.register(t, db)
	if err := initialInstallAndSeed(db, repos, log, false); err != nil {
		t.Fatalf("second install: %v", err)
	}
	// varchar columns are text on postgres from the first install on, the
	// second start changes no column type
	if alters := alterTypes(capture.take()); testdb.IsPostgres() && len(alters) != 0 {
		t.Errorf("the second install changed column types: %v", alters)
	}
	after := postgresIndexOIDs(t, db)
	for name, oid := range before {
		if after[name] != oid {
			t.Errorf("index %s was rebuilt on the second run", name)
		}
	}
	if testdb.IsPostgres() {
		if len(before) == 0 {
			t.Fatal("no indexes made by ensureIndex found")
		}
		var definition string
		if err := db.Raw(`SELECT indexdef FROM pg_indexes WHERE schemaname = current_schema() AND indexname = 'idx_campaign_recipients_lure_code_custom'`).Scan(&definition).Error; err != nil {
			t.Fatalf("index definition: %v", err)
		}
		if definition == "" {
			t.Fatal("custom lure code index missing")
		}
		// postgres has no integer to boolean compare, the predicate is = true
		if !strings.Contains(definition, "lure_code_custom = true") {
			t.Fatalf("custom lure code index definition %q, want lure_code_custom = true", definition)
		}

		// a changed ddl rebuilds the index once, the next start keeps it
		const name = "idx_campaign_recipients_unsent"
		if err := db.Model(&database.SchemaIndexVersion{}).
			Where(&database.SchemaIndexVersion{Name: name}).
			Update("ddl_sha256", "0000").Error; err != nil {
			t.Fatalf("change record: %v", err)
		}
		if err := initialInstallAndSeed(db, repos, log, false); err != nil {
			t.Fatalf("third install: %v", err)
		}
		rebuilt := postgresIndexOIDs(t, db)
		if rebuilt[name] == after[name] {
			t.Errorf("index %s with a changed ddl record was not rebuilt", name)
		}
		for n, oid := range after {
			if n != name && rebuilt[n] != oid {
				t.Errorf("index %s was rebuilt although its ddl did not change", n)
			}
		}
		if err := initialInstallAndSeed(db, repos, log, false); err != nil {
			t.Fatalf("fourth install: %v", err)
		}
		again := postgresIndexOIDs(t, db)
		if again[name] != rebuilt[name] {
			t.Errorf("index %s was rebuilt a second time", name)
		}

		// an index of the recorded name on other keys or another table is
		// not the index of the record, the next start makes the real one
		for _, decoy := range []string{
			`CREATE INDEX idx_campaign_recipients_lure_code ON campaign_recipients (campaign_id)`,
			`CREATE TABLE pc_decoy (lure_code text)`,
			`CREATE INDEX idx_campaign_recipients_lure_code ON pc_decoy (lure_code)`,
		} {
			if strings.HasPrefix(decoy, "CREATE INDEX") {
				if err := db.Exec(`DROP INDEX idx_campaign_recipients_lure_code`).Error; err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Exec(decoy).Error; err != nil {
				t.Fatalf("%s: %v", decoy, err)
			}
			if !strings.HasPrefix(decoy, "CREATE INDEX") {
				continue
			}
			if err := initialInstallAndSeed(db, repos, log, false); err != nil {
				t.Fatalf("install after a decoy index: %v", err)
			}
			var definition string
			if err := db.Raw(`SELECT indexdef FROM pg_indexes WHERE schemaname = current_schema() AND indexname = 'idx_campaign_recipients_lure_code'`).Scan(&definition).Error; err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(definition, "UNIQUE INDEX") || !strings.Contains(definition, "campaign_recipients USING btree (lure_code)") {
				t.Errorf("after the decoy %q the index is %q", decoy, definition)
			}
		}
	}
}

// postgresIndexOIDs returns the oid of every index that ensureIndex recorded,
// empty on sqlite
func postgresIndexOIDs(t *testing.T, db *gorm.DB) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	if !testdb.IsPostgres() {
		return out
	}
	var rows []struct {
		Name     string `gorm:"column:index_name"`
		IndexOID int64  `gorm:"column:index_oid"`
	}
	if err := db.Raw(`SELECT c.relname::text AS index_name, c.oid::bigint AS index_oid FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN schema_index_versions v ON v.name = c.relname
		WHERE c.relkind = 'i' AND n.nspname = current_schema()`).Scan(&rows).Error; err != nil {
		t.Fatalf("indexes: %v", err)
	}
	for _, r := range rows {
		if r.IndexOID == 0 {
			t.Fatalf("index %s read without its oid", r.Name)
		}
		out[r.Name] = r.IndexOID
	}
	return out
}

// TestLureCodeDuplicatesReleased checks the migration keeps a duplicated lure
// code on the first row only, when the unique index has to be built over
// rows that already hold the same code
func TestLureCodeDuplicatesReleased(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "lure.db")
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := initialInstallAndSeed(db, app.NewRepositories(db), zap.NewNop().Sugar(), false); err != nil {
		t.Fatalf("install: %v", err)
	}
	// the rows below have no campaign, the install turns foreign keys on
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := testdb.SetForeignKeys(db, false); err != nil {
		t.Fatalf("foreign keys: %v", err)
	}
	if err := db.Exec(`DROP INDEX idx_campaign_recipients_lure_code`).Error; err != nil {
		t.Fatalf("drop index: %v", err)
	}
	code := "DUPLICATE1"
	start := time.Now().UTC().Add(-time.Hour)
	ids := []uuid.UUID{}
	for i := 0; i < 3; i++ {
		id, campaignID := uuid.New(), uuid.New()
		at := start.Add(time.Duration(i) * time.Minute)
		if err := db.Create(&database.CampaignRecipient{
			ID: &id, CreatedAt: &at, UpdatedAt: &at, CampaignID: &campaignID, LureCode: &code,
		}).Error; err != nil {
			t.Fatalf("insert: %v", err)
		}
		ids = append(ids, id)
	}
	if err := (database.CampaignRecipient{}).Migrate(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var holders []uuid.UUID
	if err := db.Model(&database.CampaignRecipient{}).Where("lure_code = ?", code).Pluck("id", &holders).Error; err != nil {
		t.Fatalf("holders: %v", err)
	}
	if len(holders) != 1 || holders[0] != ids[0] {
		t.Fatalf("holders %v, want only the first row %v", holders, ids[0])
	}
	if ok, err := testdb.HasIndex(db, "idx_campaign_recipients_lure_code"); err != nil || !ok {
		t.Fatalf("unique index must exist again: %v %v", ok, err)
	}
}

// recipientIndexes returns the definition of every index of the recipients
// table by name
func recipientIndexes(t *testing.T, db *gorm.DB) map[string]string {
	t.Helper()
	var rows []struct {
		Name string `gorm:"column:name"`
		Def  string `gorm:"column:def"`
	}
	query := `SELECT name, COALESCE(sql, '') AS def FROM sqlite_master WHERE type = 'index' AND tbl_name = 'recipients'`
	if testdb.IsPostgres() {
		query = `SELECT indexname AS name, indexdef AS def FROM pg_indexes WHERE schemaname = current_schema() AND tablename = 'recipients'`
	}
	if err := db.Raw(query).Scan(&rows).Error; err != nil {
		t.Fatalf("indexes: %v", err)
	}
	out := map[string]string{}
	for _, r := range rows {
		out[r.Name] = r.Def
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// TestRecipientEmailIndexUpgrade starts from the schema where the email was
// unique across every company, with data, and runs the migration. The old
// index is gone, the per company and the shared indexes exist, the indexes
// are exactly those of a new install, and the rows keep their rules.
func TestRecipientEmailIndexUpgrade(t *testing.T) {
	log := zap.NewNop().Sugar()

	fresh, err := testdb.Open(t, filepath.Join(t.TempDir(), "fresh.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(fresh, log); err != nil {
		t.Fatalf("fresh migrate: %v", err)
	}
	want := recipientIndexes(t, fresh)

	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateSchema(db, log); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// the schema before: one unique index on the email, named by gorm
	for _, stmt := range []string{
		`DROP INDEX idx_recipients_company_id_email`,
		`DROP INDEX idx_recipients_email_shared`,
		`CREATE UNIQUE INDEX idx_recipients_email ON recipients (email)`,
	} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if testdb.IsPostgres() {
		if err := db.Exec(`DELETE FROM schema_index_versions WHERE name = ?`, "idx_recipients_email_shared").Error; err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	a, b := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{a, b} {
		if err := db.Create(&database.Company{ID: id, CreatedAt: &now, UpdatedAt: &now, Name: id.String(), AssetsKey: id.String()}).Error; err != nil {
			t.Fatalf("company: %v", err)
		}
	}
	insert := func(email *string, companyID *uuid.UUID) error {
		id := uuid.New()
		return db.Create(&database.Recipient{ID: &id, CreatedAt: &now, UpdatedAt: &now, Email: email, CompanyID: companyID}).Error
	}
	str := func(s string) *string { return &s }
	for _, r := range []struct {
		email     *string
		companyID *uuid.UUID
	}{
		{str("kate@corp.test"), &a},
		{str("Bob@corp.test"), &b},
		{str("bob@corp.test"), &a},
		{str("shared@corp.test"), nil},
		{nil, nil},
		{nil, nil},
		{nil, &a},
		{nil, &a},
	} {
		if err := insert(r.email, r.companyID); err != nil {
			t.Fatalf("old data: %v", err)
		}
	}
	if err := insert(str("kate@corp.test"), &b); !repository.IsUniqueViolation(err, repository.AnyUniqueKey) {
		t.Fatalf("the old index must refuse the email in another company, got %v", err)
	}

	if err := MigrateSchema(db, log); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	got := recipientIndexes(t, db)
	if strings.Join(sortedKeys(got), ",") != strings.Join(sortedKeys(want), ",") {
		t.Fatalf("indexes after the upgrade\n%v\nwant those of a new install\n%v", sortedKeys(got), sortedKeys(want))
	}
	if _, ok := got["idx_recipients_email"]; ok {
		t.Fatal("the old unique index is still there")
	}
	perCompany := got["idx_recipients_company_id_email"]
	if !strings.Contains(perCompany, "UNIQUE") || !strings.Contains(perCompany, "company_id") || !strings.Contains(perCompany, "email") {
		t.Fatalf("per company index %q", perCompany)
	}
	shared := got["idx_recipients_email_shared"]
	if !strings.Contains(shared, "UNIQUE") || !strings.Contains(shared, "company_id IS NULL") {
		t.Fatalf("shared index %q", shared)
	}
	if testdb.IsPostgres() {
		var n int64
		if err := db.Raw(`SELECT COUNT(*) FROM schema_index_versions WHERE name = ?`, "idx_recipients_email_shared").Scan(&n).Error; err != nil || n != 1 {
			t.Fatalf("shared index record %d %v", n, err)
		}
	}

	// the rules after the upgrade
	if err := insert(str("kate@corp.test"), &b); err != nil {
		t.Fatalf("the email in another company: %v", err)
	}
	if err := insert(str("kate@corp.test"), &a); !repository.IsUniqueViolation(err, repository.AnyUniqueKey) {
		t.Fatalf("the email twice in a company: want a unique violation, got %v", err)
	}
	if err := insert(str("shared@corp.test"), nil); !repository.IsUniqueViolation(err, repository.AnyUniqueKey) {
		t.Fatalf("two shared recipients with one email: want a unique violation, got %v", err)
	}
	if err := insert(nil, nil); err != nil {
		t.Fatalf("recipients without an email: %v", err)
	}

	// a second start keeps the indexes as they are
	if err := MigrateSchema(db, log); err != nil {
		t.Fatalf("second start: %v", err)
	}
	again := recipientIndexes(t, db)
	for name, def := range got {
		if again[name] != def {
			t.Errorf("index %s changed on the second start: %q, was %q", name, again[name], def)
		}
	}
}
