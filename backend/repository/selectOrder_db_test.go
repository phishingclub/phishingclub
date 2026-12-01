package repository

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// relationColumnsOf returns the part of a select that gorm writes for the
// relation join Company: from the first Company column to FROM
func relationColumnsOf(t *testing.T, sql string) string {
	t.Helper()
	start := strings.Index(sql, "Company`.") - 1
	if testdb.IsPostgres() {
		start = strings.Index(sql, `Company".`) - 1
	}
	end := strings.Index(sql, " FROM ")
	if start < 0 || end < start {
		t.Fatalf("no relation columns in %s", sql)
	}
	return sql[start:end]
}

// TestSelectListRelationJoin checks that a page and a proxy list with Fields
// and WithCompany select the company columns as gorm does for its own
// select, so the company is read, on both engines
func TestSelectListRelationJoin(t *testing.T) {
	db, captured := newBuilderDB(t, &database.Company{}, &database.Page{}, &database.Proxy{})
	ctx := context.Background()
	now := time.Now().UTC()
	companyID := uuid.New()
	if err := db.Create(&database.Company{ID: companyID, CreatedAt: &now, UpdatedAt: &now, Name: "acme"}).Error; err != nil {
		t.Fatal(err)
	}
	pageID, proxyID := uuid.New(), uuid.New()
	if err := db.Create(&database.Page{ID: &pageID, CreatedAt: &now, UpdatedAt: &now, CompanyID: &companyID, Name: "p1", Content: "c"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&database.Proxy{ID: &proxyID, CreatedAt: &now, UpdatedAt: &now, CompanyID: &companyID, Name: "x1", StartURL: "https://a.test", ProxyConfig: "c"}).Error; err != nil {
		t.Fatal(err)
	}
	// the relation columns gorm writes when it builds the select itself
	var full []database.Page
	stmt := db.Session(&gorm.Session{DryRun: true}).Joins("Company").Find(&full).Statement
	want := relationColumnsOf(t, stmt.SQL.String())

	fields := []string{"id", "name", "company_id"}
	// a proxy row needs its start url and config to become a model
	proxyFields := []string{"id", "name", "company_id", "start_url", "proxy_config"}
	pageRepo := &Page{DB: db}
	for name, list := range map[string]func() error{
		"page all": func() error {
			_, err := pageRepo.GetAll(ctx, &companyID, &PageOption{Fields: fields, WithCompany: true, QueryArgs: &vo.QueryArgs{}})
			return err
		},
		"page by company": func() error {
			_, err := pageRepo.GetAllByCompanyID(ctx, &companyID, &PageOption{Fields: fields, WithCompany: true, QueryArgs: &vo.QueryArgs{}})
			return err
		},
		"proxy all": func() error {
			_, err := (&Proxy{DB: db}).GetAll(ctx, &companyID, &ProxyOption{Fields: proxyFields, WithCompany: true, QueryArgs: &vo.QueryArgs{}})
			return err
		},
		"proxy by company": func() error {
			_, err := (&Proxy{DB: db}).GetAllByCompanyID(ctx, &companyID, &ProxyOption{Fields: proxyFields, WithCompany: true, QueryArgs: &vo.QueryArgs{}})
			return err
		},
	} {
		if err := list(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		sql := lastQuery(t, captured).sql
		if got := relationColumnsOf(t, sql); got != want {
			t.Fatalf("%s: relation columns\n%s\nwant\n%s", name, got, want)
		}
		if !containsSQL(sql, "SELECT `") || !containsSQL(sql, "`.`id`,") {
			t.Fatalf("%s: select %s", name, sql)
		}
	}

	// the rows read the company through the same chain the lists build
	var pages []database.Page
	err := selectTableColumns(pageRepo.load(&PageOption{WithCompany: true}, db), database.PAGE_TABLE, fields).Find(&pages).Error
	if err != nil || len(pages) != 1 || pages[0].Company == nil || pages[0].Company.Name != "acme" || pages[0].Content != "" {
		t.Fatalf("page rows %+v, %v", pages, err)
	}
	var proxies []database.Proxy
	err = selectTableColumns((&Proxy{DB: db}).load(&ProxyOption{WithCompany: true}, db), database.PROXY_TABLE, proxyFields).Find(&proxies).Error
	if err != nil || len(proxies) != 1 || proxies[0].Company == nil || proxies[0].Company.ID != companyID {
		t.Fatalf("proxy rows %+v, %v", proxies, err)
	}

	// a join by SQL text adds no columns
	var plain []database.Page
	stmt = selectColumns(db.Session(&gorm.Session{DryRun: true}).
		Joins(LeftJoinOn(database.PAGE_TABLE, "company_id", database.COMPANY_TABLE, "id")),
		selectCol(database.PAGE_TABLE, "id")).Find(&plain).Statement
	if !containsSQL(stmt.SQL.String(), "SELECT `pages`.`id` FROM `pages` LEFT JOIN") {
		t.Fatalf("raw join select %s", stmt.SQL.String())
	}
}

// TestSelectColumnNames checks that the select helpers refuse an item not
// made by the constructors and a name that is no plain identifier, with an
// error of the query and without harm to the connection
func TestSelectColumnNames(t *testing.T) {
	db, _ := newBuilderDB(t, &database.Page{})
	var rows []database.Page
	if err := selectColumns(db, SelectColumn{}).Find(&rows).Error; err == nil {
		t.Fatal("an empty select item must fail the query")
	}
	for _, bad := range [][2]string{
		{database.PAGE_TABLE, "id, content"},
		{database.PAGE_TABLE, "name`"},
		{database.PAGE_TABLE, `name"`},
		{database.PAGE_TABLE, "(SELECT 1)"},
		{database.PAGE_TABLE, ""},
		{"pages p", "id"},
		{"", "id"},
	} {
		if err := selectTableColumns(db, bad[0], []string{bad[1]}).Find(&rows).Error; err == nil {
			t.Errorf("%q.%q must be refused", bad[0], bad[1])
		}
	}
	// the refusal is an error of that query only
	if err := selectTableColumns(db, database.PAGE_TABLE, []string{"id", "name"}).Find(&rows).Error; err != nil {
		t.Fatalf("plain names: %v", err)
	}
	if err := db.Find(&rows).Error; err != nil {
		t.Fatalf("the connection keeps an error: %v", err)
	}
	if _, err := pluckUUIDs(db.Model(&database.Page{}), "COUNT(id)"); err == nil {
		t.Fatal("pluck of a column with SQL must be refused")
	}
}

// TestColumnHelpersRefuseNames checks that the column, select and join
// helpers panic on a name that is no plain identifier
func TestColumnHelpersRefuseNames(t *testing.T) {
	panics := func(name string, fn func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Errorf("%s must panic", name)
			}
		}()
		fn()
	}
	for _, bad := range []string{"", "a b", "a.b", "a`b", `a"b`, "a;--", "a)", "é", "a\n"} {
		panics("col name "+bad, func() { col("t", bad) })
		if bad != "" {
			panics("col table "+bad, func() { col(bad, "c") })
		}
		panics("selectAll "+bad, func() { selectAll(bad) })
		panics("selectColAs "+bad, func() { selectColAs("t", "c", bad) })
		panics("LeftJoinOn "+bad, func() { LeftJoinOn("t", "c", bad, "id") })
		panics("LeftJoinOnWithAlias "+bad, func() { LeftJoinOnWithAlias("t", "c", "u", "id", bad) })
		if bad != "" {
			panics("companyColumn "+bad, func() { companyColumn(bad) })
		}
	}
	if c := col("", "name"); c != (clause.Column{Name: "name"}) {
		t.Fatalf("a column without a table: %+v", c)
	}
}

// TestOrderTermKeepsOtherOrders checks that an order term keeps the orders
// of Order calls before and after it, in place, and that the SQL is the
// order list gorm writes for columns with the term's expression at its
// place; an order expression of gorm still replaces the list
func TestOrderTermKeepsOtherOrders(t *testing.T) {
	for _, db := range openDialectDBs(t) {
		engine := db.Dialector.Name()
		name := col("dialect_rows", "name")
		ref := col("dialect_rows", "ref")
		id := col("dialect_rows", "id")
		build := func(q *gorm.DB) string {
			t.Helper()
			stmt := q.Session(&gorm.Session{DryRun: true}).Find(&[]dialectRow{}).Statement
			if stmt.Error != nil {
				t.Fatalf("%s: %v", engine, stmt.Error)
			}
			sql := stmt.SQL.String()
			return sql[strings.Index(sql, "ORDER BY"):]
		}
		// the text of an expression and a quoted column in this engine
		text := func(v any) string {
			stmt := &gorm.Statement{DB: db}
			stmt.AddVar(stmt, v)
			return stmt.SQL.String()
		}
		d := dialectOf(db)
		nameDesc := text(clause.Expr{SQL: d.orderBySQL(columnText, true), Vars: []any{name}})
		idAsc := text(clause.Expr{SQL: d.orderBySQL(columnOther, false), Vars: []any{id}})

		// a session, so each chain below starts from its own copy
		base := db.Table("dialect_rows").Session(&gorm.Session{})
		q := base.Order(clause.OrderByColumn{Column: ref}).
			Clauses(orderByTerm(name, true)).
			Order(clause.OrderByColumn{Column: id, Desc: true}).
			Session(&gorm.Session{})
		want := "ORDER BY " + text(ref) + "," + nameDesc + "," + text(id) + " DESC"
		if got := build(q); got != want {
			t.Fatalf("%s: %s\nwant %s", engine, got, want)
		}
		// two terms, and a copy of the statement that takes another term
		// does not change the first
		two := base.Clauses(orderByTerm(name, true)).Session(&gorm.Session{})
		other := two.Clauses(orderByTerm(id, false))
		third := two.Order(clause.OrderByColumn{Column: ref})
		if got, want := build(other), "ORDER BY "+nameDesc+","+idAsc; got != want {
			t.Fatalf("%s: %s\nwant %s", engine, got, want)
		}
		if got, want := build(third), "ORDER BY "+nameDesc+","+text(ref); got != want {
			t.Fatalf("%s: %s\nwant %s", engine, got, want)
		}
		if got, want := build(two), "ORDER BY "+nameDesc; got != want {
			t.Fatalf("%s: %s\nwant %s", engine, got, want)
		}
		// an order expression of gorm is written alone, as gorm does
		replaced := q.Order(clause.OrderBy{Expression: clause.Expr{SQL: "?", Vars: []any{ref}}})
		if got, want := build(replaced), "ORDER BY "+text(ref); got != want {
			t.Fatalf("%s: %s\nwant %s", engine, got, want)
		}
		// the query runs, sorts and counts
		ids := []int{}
		if err := q.Pluck("id", &ids).Error; err != nil || len(ids) != 7 {
			t.Fatalf("%s: %v %v", engine, ids, err)
		}
		var n int64
		if err := q.Count(&n).Error; err != nil || n != 7 {
			t.Fatalf("%s: count %d %v", engine, n, err)
		}
		// nulls first on both engines
		var refs []sql.NullString
		if err := base.Clauses(nullsFirst(ref)).Pluck("ref", &refs).Error; err != nil || len(refs) == 0 {
			t.Fatalf("%s: %v", engine, err)
		}
		for i := 1; i < len(refs); i++ {
			if !refs[i].Valid && refs[i-1].Valid {
				t.Fatalf("%s: a null after a value", engine)
			}
		}
		// a stand in written without the builder fails the query
		bare := base.Clauses(setClause{clause.Clause{
			Name: orderByClause,
			Expression: clause.OrderBy{Columns: []clause.OrderByColumn{{
				Column: clause.Column{Table: orderTermTable, Name: "0"},
			}}},
			BeforeExpression: orderTerms{clause.Expr{SQL: "?", Vars: []any{ref}}},
		}})
		if err := bare.Pluck("id", &ids).Error; err == nil {
			t.Fatalf("%s: order terms without their builder must fail", engine)
		}
	}
}

// setClause puts a clause into a statement as it is
type setClause struct{ c clause.Clause }

func (s setClause) ModifyStatement(stmt *gorm.Statement) { stmt.Clauses[s.c.Name] = s.c }
func (s setClause) Build(clause.Builder)                 {}

// TestGetOrphanedPageWalk checks that walking the orphaned recipients page
// by page with equal sort values returns each row once on both engines, and
// that only postgres adds the id as a tie break
func TestGetOrphanedPageWalk(t *testing.T) {
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "orphanwalk.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.Recipient{}, &database.RecipientGroup{}, &database.RecipientGroupRecipient{}); err != nil {
		t.Fatal(err)
	}
	var sqls []string
	if err := db.Callback().Query().After("gorm:query").Register("test:orphan", func(tx *gorm.DB) {
		sqls = append(sqls, tx.Statement.SQL.String())
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	all := []string{}
	for i := 0; i < 25; i++ {
		id := uuid.New()
		email := fmt.Sprintf("r%02d-%s@corp.com", i, id)
		// a few names and one creation time, so most sort values are equal
		name := []string{"same", "Same", "other"}[i%3]
		if err := db.Create(&database.Recipient{ID: &id, CreatedAt: &now, UpdatedAt: &now, Email: &email, FirstName: name}).Error; err != nil {
			t.Fatal(err)
		}
		all = append(all, id.String())
	}
	slices.Sort(all)
	repo := &Recipient{DB: db}
	for _, sort := range []string{"first_name", "created_at", ""} {
		for _, limit := range []int{1, 2, 7} {
			for _, desc := range []bool{false, true} {
				seen := []string{}
				orderBy := ""
				if sort != "" {
					orderBy = ColumnRef(database.RECIPIENT_TABLE, sort)
				}
				for offset := 0; ; offset += limit {
					res, err := repo.GetOrphaned(context.Background(), nil, &RecipientOption{
						QueryArgs: &vo.QueryArgs{OrderBy: orderBy, Desc: desc, Limit: limit, Offset: offset},
					})
					if err != nil {
						t.Fatal(err)
					}
					for _, r := range res.Rows {
						seen = append(seen, r.ID.MustGet().String())
					}
					if !res.HasNextPage {
						break
					}
				}
				slices.Sort(seen)
				if !slices.Equal(seen, all) {
					t.Fatalf("sort %q limit %d desc %v: %d rows, want each of %d once", sort, limit, desc, len(seen), len(all))
				}
			}
		}
	}
	var page string
	for _, sql := range sqls {
		if strings.Contains(sql, "ORDER BY") && strings.Contains(sql, "first_name") {
			page = sql
			break
		}
	}
	if testdb.IsPostgres() {
		if !strings.Contains(page, `ASC NULLS FIRST,"recipients"."id" LIMIT`) {
			t.Fatalf("postgres page without the id tie break: %s", page)
		}
	} else if !strings.Contains(page, "ORDER BY `recipients`.`first_name` ASC LIMIT") {
		t.Fatalf("sqlite page changed: %s", page)
	}
}
