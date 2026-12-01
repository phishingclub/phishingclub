package repository

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// kelvin is U+212A KELVIN SIGN, which a postgres language collation lowers
// to k while sqlite LOWER keeps it
const kelvin = "K"

// parityRow is a row of the table the parity tests read on both engines
type parityRow struct {
	ID   int `gorm:"primaryKey;autoIncrement:false"`
	Name string
	// IsTest is a boolean of a name the kind map knows
	IsTest bool
	SeenAt *time.Time
}

func (parityRow) TableName() string { return "parity_rows" }

// parityNames are the names of the parity rows by id, chosen so that a
// language collation, a Unicode case fold or the postgres LIKE escape would
// give another result than sqlite
var parityNames = map[int]string{
	1: `CORP\jdoe`,
	2: "CORPjdoe",
	3: "a b",
	4: "ab",
	5: "a-c",
	6: "Ölund",
	7: "ölund",
	8: "B",
	9: kelvin + "ate",
}

// parityTimes are the stored times, written as the RFC 3339 text the
// application writes to sqlite
var parityTimes = map[int]time.Time{
	1: time.Date(2026, 11, 29, 10, 30, 50, 0, time.UTC),
	2: time.Date(2026, 11, 29, 10, 30, 0, 500000000, time.UTC),
	3: time.Date(2026, 11, 30, 0, 0, 0, 120300000, time.UTC),
}

// openParityDBs opens the test database, and on a postgres run also a sqlite
// database, both with the parity rows
func openParityDBs(t *testing.T) []*gorm.DB {
	t.Helper()
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "parity.db"))
	if err != nil {
		t.Fatal(err)
	}
	dbs := []*gorm.DB{db}
	if testdb.IsPostgres() {
		// the expressions pick their SQL from the statement, the engine the
		// process quotes for stays postgres
		other, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "parity_sqlite.db")), &gorm.Config{
			Logger: logger.Default.LogMode(logger.Silent),
		})
		if err != nil {
			t.Fatal(err)
		}
		dbs = append(dbs, other)
	}
	for _, d := range dbs {
		if err := d.AutoMigrate(&parityRow{}); err != nil {
			t.Fatal(err)
		}
		for id := 1; id <= len(parityNames); id++ {
			var seen any
			if at, ok := parityTimes[id]; ok {
				seen = at.Format(time.RFC3339Nano)
			}
			if err := d.Exec("INSERT INTO parity_rows (id, name, is_test, seen_at) VALUES (?, ?, ?, ?)",
				id, parityNames[id], id%2 == 1, seen).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	return dbs
}

// TestDialectParitySearch checks that a search finds the same rows on both
// engines: a backslash is a plain character, a boolean reads as 1 or 0 and a
// time as the RFC 3339 text sqlite holds
func TestDialectParitySearch(t *testing.T) {
	name := col("parity_rows", "name")
	flag := col("parity_rows", "is_test")
	at := col("parity_rows", "seen_at")
	for _, db := range openParityDBs(t) {
		engine := db.Dialector.Name()
		search := func(column clause.Column, text string) []int {
			ids := []int{}
			q := db.Table("parity_rows").Where(searchCondition(dialectOf(db), []clause.Column{column}, "%"+text+"%"))
			if err := q.Order("id").Pluck("id", &ids).Error; err != nil {
				t.Fatalf("%s: %v", engine, err)
			}
			return ids
		}
		cases := []struct {
			column clause.Column
			text   string
			want   []int
		}{
			{name, `CORP\jdoe`, []int{1}},
			{name, `corp\j`, []int{1}},
			{name, `\`, []int{1}},
			{name, "corpj", []int{2}},
			{flag, "1", []int{1, 3, 5, 7, 9}},
			{flag, "0", []int{2, 4, 6, 8}},
			{at, "2026-11-29T10:30:50Z", []int{1}},
			{at, "T10:30:00.5Z", []int{2}},
			{at, "2026-11-30T00:00:00.1203Z", []int{3}},
			{at, "2026-11-29", []int{1, 2}},
		}
		for _, c := range cases {
			if got := search(c.column, c.text); !reflect.DeepEqual(got, c.want) {
				t.Errorf("%s: search %v for %q gave %v, want %v", engine, c.column, c.text, got, c.want)
			}
		}
		// the audience search builds its own pattern through like
		ids := []int{}
		if err := db.Table("parity_rows").Where(like(clause.Column{Name: "name"}, `%P\j%`)).Pluck("id", &ids).Error; err != nil {
			t.Fatalf("%s: %v", engine, err)
		}
		if !reflect.DeepEqual(ids, []int{1}) {
			t.Errorf("%s: like with a backslash gave %v, want [1]", engine, ids)
		}
	}
}

// TestDialectParitySort checks that both engines sort text in the same
// order: the case insensitive sort as sqlite NOCASE, ASCII letters folded and
// then bytes, and the stored sort in byte order
func TestDialectParitySort(t *testing.T) {
	name := col("parity_rows", "name")
	for _, db := range openParityDBs(t) {
		engine := db.Dialector.Name()
		q, err := WithOrderBy(db.Table("parity_rows"), ColumnRef("parity_rows", "name"), false, name)
		if err != nil {
			t.Fatalf("%s: %v", engine, err)
		}
		ids := []int{}
		if err := q.Order("id").Pluck("id", &ids).Error; err != nil {
			t.Fatalf("%s: %v", engine, err)
		}
		if want := []int{3, 5, 4, 8, 1, 2, 6, 7, 9}; !reflect.DeepEqual(ids, want) {
			t.Errorf("%s: case insensitive sort %v, want %v", engine, ids, want)
		}
		term := orderByColumnTerm(dialectOf(db), name, true)
		ids = []int{}
		if err := db.Raw("SELECT id FROM parity_rows ORDER BY ?", term).Scan(&ids).Error; err != nil {
			t.Fatalf("%s: %v", engine, err)
		}
		if want := []int{9, 7, 6, 4, 5, 3, 2, 1, 8}; !reflect.DeepEqual(ids, want) {
			t.Errorf("%s: stored sort desc %v, want %v", engine, ids, want)
		}
		if _, err := WithOrderBy(db, "LOWER(name)", false, name); err == nil {
			t.Errorf("%s: a term that is no plain column must be refused", engine)
		}
	}
}

// TestDialectParityLowerASCII checks that the case insensitive compare used
// for addresses and names folds the ASCII letters only on both engines
func TestDialectParityLowerASCII(t *testing.T) {
	for _, db := range openParityDBs(t) {
		engine := db.Dialector.Name()
		pick := func(value string) []int {
			ids := []int{}
			if err := db.Table("parity_rows").
				Where(equalIgnoringASCIICase(clause.Column{Name: "name"}, value)).
				Order("id").Pluck("id", &ids).Error; err != nil {
				t.Fatalf("%s: %v", engine, err)
			}
			return ids
		}
		if got := pick("kate"); len(got) != 0 {
			t.Errorf("%s: the Kelvin sign matched k: %v", engine, got)
		}
		if got := pick("ÖLUND"); !reflect.DeepEqual(got, []int{6}) {
			t.Errorf("%s: only ASCII letters fold, got %v, want [6]", engine, got)
		}
		if got := pick("corp\\JDOE"); !reflect.DeepEqual(got, []int{1}) {
			t.Errorf("%s: ASCII letters fold, got %v, want [1]", engine, got)
		}
	}
}

// TestIdentityMatchASCIIOnly checks the repository lookups that pick a user
// or a recipient by address: other casing of ASCII letters matches, a
// letter that only a Unicode case fold makes equal does not, on both engines
func TestIdentityMatchASCIIOnly(t *testing.T) {
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "identity.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.User{}, &database.Recipient{}, &database.Domain{}); err != nil {
		t.Fatal(err)
	}
	if err := (database.Recipient{}).Migrate(db); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	userID, roleID, recipientID, companyID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	if err := db.Create(&database.User{
		ID: &userID, CreatedAt: &now, UpdatedAt: &now, Name: "Kate", Username: "kate",
		Email: "kate@corp.com", RoleID: &roleID,
	}).Error; err != nil {
		t.Fatal(err)
	}
	email := "kate@corp.com"
	if err := db.Create(&database.Recipient{
		ID: &recipientID, CreatedAt: &now, UpdatedAt: &now, Email: &email, CompanyID: &companyID,
	}).Error; err != nil {
		t.Fatal(err)
	}
	domainID := uuid.New()
	if err := db.Create(&database.Domain{
		ID: domainID, CreatedAt: &now, UpdatedAt: &now, Name: "kelvin.example", CompanyID: &companyID,
	}).Error; err != nil {
		t.Fatal(err)
	}
	users := &User{DB: db}
	recipients := &Recipient{DB: db}
	companies := &Company{DB: db}

	for _, c := range []struct {
		address string
		found   bool
	}{
		{"KATE@Corp.COM", true},
		{kelvin + "ate@corp.com", false},
	} {
		_, err := users.GetByEmail(ctx, vo.NewEmailMust(c.address), &UserOption{})
		if got := err == nil; got != c.found {
			t.Errorf("user %q found %v, want %v (%v)", c.address, got, c.found, err)
		}
		_, err = recipients.GetByEmailLowerInCompanyContext(ctx, vo.NewEmailMust(c.address), &companyID)
		if got := err == nil; got != c.found {
			t.Errorf("recipient %q found %v, want %v (%v)", c.address, got, c.found, err)
		}
		// a new recipient is stored with its email lowered by strings.ToLower,
		// which makes the Kelvin sign a k, so that address is taken as well
		taken, err := recipients.IsEmailTaken(ctx, vo.NewEmailMust(c.address), nil)
		if err != nil || !taken {
			t.Errorf("email %q taken %v, want true (%v)", c.address, taken, err)
		}
		_, err = recipients.GetByEmailLowerAndCompanyID(ctx, vo.NewEmailMust(c.address), &companyID)
		if got := err == nil; got != c.found {
			t.Errorf("company recipient %q found %v, want %v (%v)", c.address, got, c.found, err)
		}
	}
	for _, c := range []struct {
		name  string
		found bool
	}{
		{"KELVIN.example", true},
		{kelvin + "elvin.example", false},
	} {
		found, err := companies.HasDomainNamed(ctx, &companyID, c.name)
		if err != nil || found != c.found {
			t.Errorf("domain %q found %v, want %v (%v)", c.name, found, c.found, err)
		}
	}
	inbox := &ReportInbox{DB: db}
	emails, err := inbox.SampleRecipientEmails(ctx, &companyID, "reports@CORP.com", 10)
	if err != nil || !reflect.DeepEqual(emails, []string{"kate@corp.com"}) {
		t.Errorf("sample %v %v", emails, err)
	}
	emails, err = inbox.SampleRecipientEmails(ctx, &companyID, "kate@corp.com", 10)
	if err != nil || len(emails) != 0 {
		t.Errorf("the mailbox itself must be left out: %v %v", emails, err)
	}

	if !testdb.IsPostgres() {
		return
	}
	// the postgres lookup must use the index of its own expression, not
	// read the whole table
	sqlText := db.ToSQL(func(tx *gorm.DB) *gorm.DB {
		return tx.Model(&database.Recipient{}).
			Where(equalIgnoringASCIICase(clause.Column{Table: database.RECIPIENT_TABLE, Name: "email"}, "kate@corp.com")).
			Find(&[]database.Recipient{})
	})
	var plan []string
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := conn.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer pinned.Close()
	if _, err := pinned.ExecContext(ctx, "SET enable_seqscan = off"); err != nil {
		t.Fatal(err)
	}
	rows, err := pinned.QueryContext(ctx, "EXPLAIN "+sqlText)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, line)
	}
	if !strings.Contains(strings.Join(plan, "\n"), "idx_recipients_email_lower_ascii") {
		t.Errorf("the lookup does not use idx_recipients_email_lower_ascii:\n%s", strings.Join(plan, "\n"))
	}
}

// TestLeftJoinOnWithAlias checks the join helpers build a join gorm quotes
// for the engine of the statement and that it runs on both engines
func TestLeftJoinOnWithAlias(t *testing.T) {
	for _, db := range openParityDBs(t) {
		engine := db.Dialector.Name()
		q := func(tx *gorm.DB) *gorm.DB {
			return tx.Table("parity_rows").
				Joins(LeftJoinOnWithAlias("parity_rows", "id", "parity_rows", "id", "other")).
				Joins(LeftJoinOn("parity_rows", "id", "dialect_none", "id")).
				Select("? AS name", clause.Column{Table: "other", Name: "name"}).
				Where(clause.Eq{Column: clause.Column{Table: "parity_rows", Name: "id"}, Value: 1})
		}
		text := db.ToSQL(func(tx *gorm.DB) *gorm.DB { return q(tx).Scan(&[]struct{ Name string }{}) })
		want := "LEFT JOIN `parity_rows` `other` on `parity_rows`.`id` = `other`.`id` LEFT JOIN `dialect_none` on `parity_rows`.`id` = `dialect_none`.`id`"
		if engine == "postgres" {
			want = `LEFT JOIN "parity_rows" "other" on "parity_rows"."id" = "other"."id" LEFT JOIN "dialect_none" on "parity_rows"."id" = "dialect_none"."id"`
		}
		if !strings.Contains(text, want) {
			t.Fatalf("%s: join %s, want %s", engine, text, want)
		}
		if err := db.Exec("CREATE TABLE dialect_none (id INTEGER)").Error; err != nil {
			t.Fatal(err)
		}
		var names []string
		if err := q(db).Pluck("other.name", &names).Error; err != nil {
			t.Fatalf("%s: %v", engine, err)
		}
		if !reflect.DeepEqual(names, []string{`CORP\jdoe`}) {
			t.Fatalf("%s: joined %v", engine, names)
		}
	}
}

// TestGetOrphanedSort checks the sort of the orphaned recipients on both
// engines: by the stored text in byte order, the nulls where sqlite puts
// them, and a column off the allowlist refused
func TestGetOrphanedSort(t *testing.T) {
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "orphaned.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.Recipient{}, &database.RecipientGroup{}, &database.RecipientGroupRecipient{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, name := range []string{"bob", "Bob", "alice", "Zed"} {
		id := uuid.New()
		email := name + "-" + id.String() + "@corp.com"
		if err := db.Create(&database.Recipient{ID: &id, CreatedAt: &now, UpdatedAt: &now, Email: &email, FirstName: name}).Error; err != nil {
			t.Fatal(err)
		}
	}
	repo := &Recipient{DB: db}
	names := func(desc bool) []string {
		res, err := repo.GetOrphaned(context.Background(), nil, &RecipientOption{
			QueryArgs: &vo.QueryArgs{OrderBy: ColumnRef(database.RECIPIENT_TABLE, "first_name"), Desc: desc, Limit: 10},
		})
		if err != nil {
			t.Fatalf("orphaned: %v", err)
		}
		out := []string{}
		for _, r := range res.Rows {
			out = append(out, r.FirstName.MustGet().String())
		}
		return out
	}
	if got, want := names(false), []string{"Bob", "Zed", "alice", "bob"}; !reflect.DeepEqual(got, want) {
		t.Errorf("asc %v, want %v", got, want)
	}
	if got, want := names(true), []string{"bob", "alice", "Zed", "Bob"}; !reflect.DeepEqual(got, want) {
		t.Errorf("desc %v, want %v", got, want)
	}
	_, err = repo.GetOrphaned(context.Background(), nil, &RecipientOption{
		QueryArgs: &vo.QueryArgs{OrderBy: "first_name; DROP TABLE recipients"},
	})
	if err == nil {
		t.Fatalf("a sort off the allowlist must be refused")
	}
}
