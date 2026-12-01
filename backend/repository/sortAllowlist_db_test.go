package repository

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// TestSortNameAllowlist checks that a sort name reaches the SQL only through
// an allowlist on each engine: a listed column sorts however its name is
// quoted, and the column gorm writes is the allowlist entry; any other name
// is refused before a query is built
func TestSortNameAllowlist(t *testing.T) {
	allowed := assignTableToColumns("dialect_rows", []string{"name"})
	for _, db := range openDialectDBs(t) {
		engine := db.Dialector.Name()
		for _, name := range []string{"name", "dialect_rows.name", "`dialect_rows`.`name`", `"dialect_rows"."name"`} {
			q, err := useQuery(db.Table("dialect_rows"), "dialect_rows", &vo.QueryArgs{OrderBy: name}, allowed...)
			if err != nil {
				t.Fatalf("%s: %q: %v", engine, name, err)
			}
			ids := []int{}
			if err := q.Pluck("id", &ids).Error; err != nil || len(ids) != 7 {
				t.Fatalf("%s: %q: %v %v", engine, name, ids, err)
			}
			stmt := q.Session(&gorm.Session{DryRun: true}).Find(&[]dialectRow{}).Statement
			var quoted strings.Builder
			stmt.QuoteTo(&quoted, clause.Column{Table: "dialect_rows", Name: "name"})
			if sql := stmt.SQL.String(); !strings.Contains(sql, "ORDER BY "+quoted.String()) &&
				!strings.Contains(sql, "ORDER BY LOWER("+quoted.String()) {
				t.Fatalf("%s: %q sorts by %s", engine, name, sql)
			}
		}
		refused := []string{
			"ref",
			"dialect_rows.ref",
			"other.name",
			"`other`.`name`",
			"name DESC",
			"name; DROP TABLE dialect_rows",
			"LOWER(name)",
			"1",
			"(SELECT 1)",
			"`dialect_rows`.`name` --",
			"dialect_rows.name.x",
			"\"dialect_rows\".`name`",
			"*",
			"dialect_rows.*",
			" name",
		}
		for _, name := range refused {
			if _, err := useQuery(db.Table("dialect_rows"), "dialect_rows", &vo.QueryArgs{OrderBy: name}, allowed...); err == nil {
				t.Errorf("%s: %q must be refused", engine, name)
			}
			if _, err := WithOrderBy(db.Table("dialect_rows"), name, false, allowed...); err == nil {
				t.Errorf("%s: %q must be refused by WithOrderBy", engine, name)
			}
		}
		// a bare name needs the table of the list, WithOrderBy has none
		if _, err := WithOrderBy(db.Table("dialect_rows"), "name", false, allowed...); err == nil {
			t.Errorf("%s: a bare name without a table must be refused", engine)
		}
		// a list without an allowlist sorts by nothing
		if _, err := useQuery(db.Table("dialect_rows"), "dialect_rows", &vo.QueryArgs{OrderBy: "name"}); err == nil {
			t.Errorf("%s: a sort without an allowlist must be refused", engine)
		}
		// the grouped stats group on an allowlisted column only
		id := uuid.New()
		for _, group := range []string{"email", "position; DROP TABLE campaigns", "cr.position", "`position`"} {
			if _, err := (&Campaign{DB: db}).GetGroupedResultStats(context.Background(), &id, group); err == nil {
				t.Errorf("%s: group %q must be refused", engine, group)
			}
		}
	}
}

// TestAllowedColumnTable checks the column a sort name refers to is the
// allowlist entry with its table, never a column made from the name
func TestAllowedColumnTable(t *testing.T) {
	allowed := []clause.Column{
		{Table: "recipients", Name: "email"},
		{Table: "Recipient", Name: "first_name"},
	}
	cases := map[string]clause.Column{
		"email":                    {Table: "recipients", Name: "email"},
		"recipients.email":         {Table: "recipients", Name: "email"},
		"`recipients`.`email`":     {Table: "recipients", Name: "email"},
		"Recipient.first_name":     {Table: "Recipient", Name: "first_name"},
		`"Recipient"."first_name"`: {Table: "Recipient", Name: "first_name"},
	}
	for name, want := range cases {
		got, ok := allowedColumn(allowed, "recipients", name)
		if !ok || got != want {
			t.Errorf("%q: got %v %v, want %v", name, got, ok, want)
		}
	}
	for _, name := range []string{"first_name", "recipient.first_name", "RECIPIENTS.email", "recipients.Email", "campaigns.email"} {
		if got, ok := allowedColumn(allowed, "recipients", name); ok {
			t.Errorf("%q: must be refused, got %v", name, got)
		}
	}
}
