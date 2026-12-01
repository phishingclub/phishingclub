package repository

import (
	"errors"
	"regexp"
	"strconv"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Dialect holds every SQL construct that sqlite and postgres write
// differently. The postgres SQL gives the results the sqlite SQL gives.
//
// Every SQL text a dialect returns is a constant. Columns and tables are
// vars of the expression the text is used in, written quoted by gorm for
// the engine of the statement. No input reaches the text.
type Dialect interface {
	// Name is the gorm dialector name, sqlite or postgres
	Name() string
	// IsPostgres is true for postgres
	IsPostgres() bool
	// notIndexedSQL keeps a column off its index. sqlite reads +column as a
	// value, so the planner does not pick the index of the column. postgres
	// has no unary plus for most types and plans by statistics, so the
	// column is written as it is.
	notIndexedSQL() string
	// orderBySQL is the ORDER BY term of a sort that ignores the case of
	// ASCII letters, with one ? for the column of the kind
	orderBySQL(kind columnKind, desc bool) string
	// orderByStoredSQL is the ORDER BY term of a sort by the stored value,
	// text in byte order, with one ? for the column of the kind
	orderByStoredSQL(kind columnKind, desc bool) string
	// nullsFirstSQL is the ascending ORDER BY term with the nulls first,
	// with one ? for the column
	nullsFirstSQL() string
	// search matches the column against a LIKE pattern without an escape
	// character, ignoring letter case: the ASCII letters on sqlite, every
	// letter on postgres (ILIKE). A column that is not text is read in the
	// text form sqlite stores it in.
	search(column clause.Column, kind columnKind, pattern any) clause.Expression
	// likeSQL matches a value against a LIKE pattern without an escape
	// character, ignoring letter case as search does
	likeSQL() string
	// lowerASCIISQL is the value with the ASCII letters in lower case and
	// every other letter as it is, the way sqlite LOWER works. Addresses
	// and names that identify a row are compared in this form.
	lowerASCIISQL() string
	// likeEscapeSQL is likeSQL with an escape character
	likeEscapeSQL() string
	// nullSafeEqualSQL compares two values where two nulls are equal
	nullSafeEqualSQL() string
	// nullSafeNotEqualSQL is the negation of nullSafeEqualSQL
	nullSafeNotEqualSQL() string
	// timeBeforeSQL is true when the first time is before the second. sqlite
	// stores times as text in more than one layout and compares them as
	// julian days, postgres compares the time values.
	timeBeforeSQL() string
	// julianDaySQL is the julian day of a time column as a float, the value
	// sqlite julianday gives, read with julianToTime
	julianDaySQL() string
	// timelineDaySQL is the YYYY-MM-DD date of a UTC time column moved by an
	// offset, see timelineOffset
	timelineDaySQL() string
	// timelineWeekSQL is the YYYY-MM-DD date of the Monday on or before the
	// date of timelineDaySQL
	timelineWeekSQL() string
	// timelineOffset is the bound value that moves a UTC time by seconds in
	// timelineDaySQL and timelineWeekSQL
	timelineOffset(seconds int) any
	// monthStartSQL is the first instant of the month of a UTC time column
	monthStartSQL() string
	// trueSQL is the literal true of a boolean column. A partial index
	// predicate holds the literal and the query must repeat it.
	trueSQL() string
	// rowOrderColumn is the column that numbers the rows of a table in the
	// order they were added: the sqlite rowid, the postgres seq column. table
	// may be empty for a column without a table.
	rowOrderColumn(table string) clause.Column
	// pageTieBreak is the column a paged sort adds last, so rows with equal
	// sort values come in one order on every page. sqlite reads them in the
	// same order each time for the same query and adds none, postgres may
	// read them in another order each time and adds the primary key.
	pageTieBreak(table string) (clause.Column, bool)
}

// dialectOf returns the dialect of a connection, picked by the name of its
// gorm dialector
func dialectOf(db *gorm.DB) Dialect {
	if db != nil && db.Dialector != nil && db.Dialector.Name() == "postgres" {
		return postgresDialect{}
	}
	return sqliteDialect{}
}

// builderDialect returns the dialect of the statement being built. gorm
// builds every expression into a *gorm.Statement; any other builder gets
// the sqlite dialect, the default engine.
func builderDialect(builder clause.Builder) Dialect {
	if stmt, ok := builder.(*gorm.Statement); ok {
		return dialectOf(stmt.DB)
	}
	return sqliteDialect{}
}

// sqliteDialect writes the sqlite SQL
type sqliteDialect struct{}

func (sqliteDialect) Name() string     { return "sqlite" }
func (sqliteDialect) IsPostgres() bool { return false }

func (sqliteDialect) notIndexedSQL() string { return "+?" }

// orderBySQL sorts every kind with NOCASE, which only changes text
func (sqliteDialect) orderBySQL(_ columnKind, desc bool) string {
	if desc {
		return "? COLLATE NOCASE DESC"
	}
	return "? COLLATE NOCASE ASC"
}

// orderByStoredSQL sorts text by its bytes, the default sqlite collation
func (sqliteDialect) orderByStoredSQL(_ columnKind, desc bool) string {
	if desc {
		return "? DESC"
	}
	return "? ASC"
}

// nullsFirstSQL is the plain column, sqlite puts nulls first ascending
func (sqliteDialect) nullsFirstSQL() string { return "?" }

func (sqliteDialect) search(column clause.Column, _ columnKind, pattern any) clause.Expression {
	return clause.Expr{SQL: "? LIKE ?", Vars: []any{column, pattern}}
}

// likeSQL has no escape character, sqlite LIKE has none by default
func (sqliteDialect) likeSQL() string             { return "? LIKE ?" }
func (sqliteDialect) likeEscapeSQL() string       { return "? LIKE ? ESCAPE ?" }
func (sqliteDialect) nullSafeEqualSQL() string    { return "? IS ?" }
func (sqliteDialect) nullSafeNotEqualSQL() string { return "? IS NOT ?" }
func (sqliteDialect) timeBeforeSQL() string       { return "julianday(?) < julianday(?)" }
func (sqliteDialect) julianDaySQL() string        { return "julianday(?)" }
func (sqliteDialect) timelineDaySQL() string      { return "strftime('%Y-%m-%d', ?, ?)" }

// timelineWeekSQL goes six days back, then forward to the next Monday, which
// is the same day when it is one
func (sqliteDialect) timelineWeekSQL() string {
	return "strftime('%Y-%m-%d', ?, ?, '-6 days', 'weekday 1')"
}

// timelineOffset is a date modifier such as "+3600 seconds"
func (sqliteDialect) timelineOffset(seconds int) any {
	return sqliteSecondsModifier(seconds)
}

func (sqliteDialect) monthStartSQL() string { return "strftime('%Y-%m-01 00:00:00', ?)" }
func (sqliteDialect) lowerASCIISQL() string { return "LOWER(?)" }
func (sqliteDialect) trueSQL() string       { return "1" }

func (sqliteDialect) rowOrderColumn(table string) clause.Column {
	return col(table, "rowid")
}

func (sqliteDialect) pageTieBreak(string) (clause.Column, bool) {
	return clause.Column{}, false
}

// postgresDialect writes the postgres SQL that gives the same results as the
// sqlite SQL
type postgresDialect struct{}

func (postgresDialect) Name() string     { return "postgres" }
func (postgresDialect) IsPostgres() bool { return true }

func (postgresDialect) notIndexedSQL() string { return "?" }

// orderBySQL sorts text by its form with ASCII letters in lower case, in
// byte order under the C collation, which is the sqlite NOCASE order. Other
// kinds sort by value. sqlite puts nulls first in an ascending sort and last
// in a descending one, postgres the other way, so the null place is written
// out.
func (postgresDialect) orderBySQL(kind columnKind, desc bool) string {
	switch {
	case kind == columnText && desc:
		return `LOWER(? COLLATE "C") DESC NULLS LAST`
	case kind == columnText:
		return `LOWER(? COLLATE "C") ASC NULLS FIRST`
	case desc:
		return "? DESC NULLS LAST"
	default:
		return "? ASC NULLS FIRST"
	}
}

// orderByStoredSQL sorts text in byte order under the C collation, the
// order of the sqlite default collation, and other kinds by value, the nulls
// where sqlite puts them
func (postgresDialect) orderByStoredSQL(kind columnKind, desc bool) string {
	switch {
	case kind == columnText && desc:
		return `? COLLATE "C" DESC NULLS LAST`
	case kind == columnText:
		return `? COLLATE "C" ASC NULLS FIRST`
	case desc:
		return "? DESC NULLS LAST"
	default:
		return "? ASC NULLS FIRST"
	}
}

func (postgresDialect) nullsFirstSQL() string { return "? NULLS FIRST" }

// search reads a column that is not text in the text form sqlite stores:
// a boolean as 1 or 0, a time in UTC as RFC 3339 with the fraction digits
// that are not trailing zeros, whatever zone the postgres session has.
// postgres keeps microseconds, so a time sqlite holds with nanoseconds
// differs in the digits after the sixth. ESCAPE ” turns off the backslash
// escape postgres has by default, sqlite LIKE has no escape character.
func (postgresDialect) search(column clause.Column, kind columnKind, pattern any) clause.Expression {
	switch kind {
	case columnText:
		return clause.Expr{SQL: "? ILIKE ? ESCAPE ''", Vars: []any{column, pattern}}
	case columnTime:
		return clause.Expr{
			SQL:  `(rtrim(rtrim(to_char(? AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US'), '0'), '.') || 'Z') ILIKE ? ESCAPE ''`,
			Vars: []any{column, pattern},
		}
	case columnBool:
		return clause.Expr{SQL: "CAST(CAST(? AS INTEGER) AS TEXT) ILIKE ? ESCAPE ''", Vars: []any{column, pattern}}
	default:
		return clause.Expr{SQL: "CAST(? AS TEXT) ILIKE ? ESCAPE ''", Vars: []any{column, pattern}}
	}
}

// likeSQL has no escape character, as sqlite LIKE
func (postgresDialect) likeSQL() string             { return "? ILIKE ? ESCAPE ''" }
func (postgresDialect) likeEscapeSQL() string       { return "? ILIKE ? ESCAPE ?" }
func (postgresDialect) nullSafeEqualSQL() string    { return "? IS NOT DISTINCT FROM ?" }
func (postgresDialect) nullSafeNotEqualSQL() string { return "? IS DISTINCT FROM ?" }
func (postgresDialect) timeBeforeSQL() string       { return "? < ?" }

// julianDaySQL is computed as sqlite does: the time in whole milliseconds,
// rounded, counted from the julian epoch and divided by the milliseconds of
// a day as a double, so both engines give the same float
func (postgresDialect) julianDaySQL() string {
	return "CAST(ROUND(EXTRACT(EPOCH FROM ?) * 1000) + 210866760000000 AS DOUBLE PRECISION) / 86400000.0"
}

func (postgresDialect) timelineDaySQL() string {
	return "to_char((? AT TIME ZONE 'UTC') + make_interval(secs => ?), 'YYYY-MM-DD')"
}

// timelineWeekSQL truncates to the ISO week, which starts on Monday
func (postgresDialect) timelineWeekSQL() string {
	return "to_char(date_trunc('week', (? AT TIME ZONE 'UTC') + make_interval(secs => ?)), 'YYYY-MM-DD')"
}

// timelineOffset is the seconds, typed so a CASE of offsets is an integer
func (postgresDialect) timelineOffset(seconds int) any {
	return clause.Expr{SQL: "CAST(? AS INTEGER)", Vars: []any{seconds}}
}

func (postgresDialect) monthStartSQL() string {
	return "(date_trunc('month', ? AT TIME ZONE 'UTC') AT TIME ZONE 'UTC')"
}

func (postgresDialect) trueSQL() string { return "true" }

// rowOrderColumn is the identity column seq that postgres only tables get in
// their migration, see database.ROW_ORDER_COLUMN
func (postgresDialect) rowOrderColumn(table string) clause.Column {
	return col(table, "seq")
}

func (postgresDialect) pageTieBreak(table string) (clause.Column, bool) {
	return idCol(table), true
}

// lowerASCIISQL lowers under the C collation, where postgres changes only
// the ASCII letters. Under a language collation lower() changes other
// letters too, such as the Kelvin sign to k, so two addresses sqlite keeps
// apart would match.
func (postgresDialect) lowerASCIISQL() string { return `LOWER(? COLLATE "C")` }

// sqliteSecondsModifier is the sqlite date modifier that moves a time by
// seconds, such as "+3600 seconds"
func sqliteSecondsModifier(seconds int) string {
	if seconds < 0 {
		return "-" + strconv.Itoa(-seconds) + " seconds"
	}
	return "+" + strconv.Itoa(seconds) + " seconds"
}

// dialectExpr is an expression whose SQL is picked by the engine of the
// statement it is built into, for helpers that have no connection at hand.
// It must not hold a top level AND or OR: gorm puts parentheses around such
// a raw clause.Expr among other conditions, but not around this type.
type dialectExpr struct {
	pick func(d Dialect) clause.Expression
}

// Build builds the expression of the statement engine
func (e dialectExpr) Build(builder clause.Builder) {
	e.pick(builderDialect(builder)).Build(builder)
}

// notIndexed keeps a column off its index on sqlite, which steers the
// planner to a better index when the statistics are missing. It is the
// column as it is on postgres, see Dialect.notIndexedSQL.
func notIndexed(column any) clause.Expression {
	return dialectExpr{pick: func(d Dialect) clause.Expression {
		return clause.Expr{SQL: d.notIndexedSQL(), Vars: []any{column}}
	}}
}

// nullSafeEqual matches when a equals b or both are null
func nullSafeEqual(a, b any) clause.Expression {
	return dialectExpr{pick: func(d Dialect) clause.Expression {
		return clause.Expr{SQL: d.nullSafeEqualSQL(), Vars: []any{a, b}}
	}}
}

// nullSafeNotEqual matches when a and b differ, a null differing from a value
func nullSafeNotEqual(a, b any) clause.Expression {
	return dialectExpr{pick: func(d Dialect) clause.Expression {
		return clause.Expr{SQL: d.nullSafeNotEqualSQL(), Vars: []any{a, b}}
	}}
}

// timeBefore matches when the time a is before the time b. Both are time
// columns, or one is a time value.
func timeBefore(a, b any) clause.Expression {
	return dialectExpr{pick: func(d Dialect) clause.Expression {
		return clause.Expr{SQL: d.timeBeforeSQL(), Vars: []any{a, b}}
	}}
}

// julianDay is the julian day of a time column, see Dialect.julianDaySQL
func julianDay(column any) clause.Expression {
	return dialectExpr{pick: func(d Dialect) clause.Expression {
		return clause.Expr{SQL: d.julianDaySQL(), Vars: []any{column}}
	}}
}

// like matches a column against a LIKE pattern, ignoring the case of letters
func like(column clause.Column, pattern string) clause.Expression {
	return dialectExpr{pick: func(d Dialect) clause.Expression {
		return clause.Expr{SQL: d.likeSQL(), Vars: []any{column, pattern}}
	}}
}

// likeEscape is like with an escape character in the pattern
func likeEscape(column clause.Column, pattern string, escape string) clause.Expression {
	return dialectExpr{pick: func(d Dialect) clause.Expression {
		return clause.Expr{SQL: d.likeEscapeSQL(), Vars: []any{column, pattern, escape}}
	}}
}

// monthStart is the first instant of the month of a time column, as a value
// to store in it
func monthStart(column clause.Column) clause.Expression {
	return dialectExpr{pick: func(d Dialect) clause.Expression {
		return clause.Expr{SQL: d.monthStartSQL(), Vars: []any{column}}
	}}
}

// isTrue matches a boolean column that is true, written with the literal of
// the engine so a partial index with that predicate is used
func isTrue(column clause.Column) clause.Expression {
	return dialectExpr{pick: func(d Dialect) clause.Expression {
		if d.trueSQL() == "true" {
			return clause.Expr{SQL: "? = true", Vars: []any{column}}
		}
		return clause.Expr{SQL: "? = 1", Vars: []any{column}}
	}}
}

// lowerASCII is a value with its ASCII letters in lower case, see
// Dialect.lowerASCIISQL
func lowerASCII(value any) clause.Expression {
	return dialectExpr{pick: func(d Dialect) clause.Expression {
		return clause.Expr{SQL: d.lowerASCIISQL(), Vars: []any{value}}
	}}
}

// equalIgnoringASCIICase matches when a and b are equal apart from the case
// of ASCII letters, the way sqlite LOWER(a) = LOWER(b) does
func equalIgnoringASCIICase(a, b any) clause.Expression {
	return clause.Expr{SQL: "? = ?", Vars: []any{lowerASCII(a), lowerASCII(b)}}
}

// nullsFirst is the ascending ORDER BY term of a column with the nulls
// first, where sqlite puts them in an ascending sort
func nullsFirst(column clause.Column) orderTerm {
	return orderTerm{expr: dialectExpr{pick: func(d Dialect) clause.Expression {
		return clause.Expr{SQL: d.nullsFirstSQL(), Vars: []any{column}}
	}}}
}

// orderByClause is the name of the ORDER BY clause of a gorm statement
const orderByClause = "ORDER BY"

// orderTermTable is the table of the stand in columns that mark where an
// order term sits in the column list of the ORDER BY clause. It is no
// table name, a stand in written as a column fails the query.
const orderTermTable = "order term"

// orderTerm is one term of the ORDER BY list that is an expression, such as
// a column with a collation, given to gorm with db.Clauses(term).
//
// gorm keeps the ORDER BY list as columns: an Order call with a column adds
// it to the columns of the earlier calls, and an order expression
// (clause.OrderBy.Expression) is written alone, without the columns of
// earlier calls, and is dropped by a later call with a column. A term must
// keep the orders given before and after it, so it is added to the column
// list as a stand in column, and the clause gets a builder that writes the
// term's expression in place of its stand in. The expressions are kept with
// the clause, see orderTerms, so a copy of the statement keeps them.
type orderTerm struct {
	expr clause.Expression
}

// ModifyStatement adds the term to the ORDER BY clause of the statement
func (t orderTerm) ModifyStatement(stmt *gorm.Statement) {
	c := stmt.Clauses[orderByClause]
	c.Name = orderByClause
	terms, _ := c.BeforeExpression.(orderTerms)
	next := make(orderTerms, len(terms), len(terms)+1)
	copy(next, terms)
	next = append(next, t.expr)
	clause.OrderBy{Columns: []clause.OrderByColumn{{
		Column: clause.Column{Table: orderTermTable, Name: strconv.Itoa(len(terms))},
	}}}.MergeClause(&c)
	c.BeforeExpression = next
	c.Builder = buildOrderBy
	stmt.Clauses[orderByClause] = c
}

// Build writes the expression of the term
func (t orderTerm) Build(builder clause.Builder) {
	t.expr.Build(builder)
}

// errOrderTerms is the error of order terms written without their builder
var errOrderTerms = errors.New("order terms written without their builder")

// orderTerms are the expressions of the order terms of an ORDER BY clause,
// kept in the BeforeExpression of the clause, which buildOrderBy reads and
// never writes. The stand in column of term i has the name i.
type orderTerms []clause.Expression

// Build fails the query, buildOrderBy writes the terms
func (orderTerms) Build(builder clause.Builder) {
	if stmt, ok := builder.(*gorm.Statement); ok {
		_ = stmt.AddError(errOrderTerms)
	}
}

// term returns the expression a stand in column stands for
func (t orderTerms) term(column clause.Column) (clause.Expression, bool) {
	if column.Table != orderTermTable || column.Raw || column.Alias != "" {
		return nil, false
	}
	i, err := strconv.Atoi(column.Name)
	if err != nil || i < 0 || i >= len(t) {
		return nil, false
	}
	return t[i], true
}

// buildOrderBy writes an ORDER BY clause that holds order terms the way
// gorm writes the clause (clause.Clause.Build, clause.OrderBy.Build), with
// the expression of each term in place of its stand in column. A clause
// whose order is an expression of gorm is written by gorm, without terms.
func buildOrderBy(c clause.Clause, builder clause.Builder) {
	orderBy, ok := c.Expression.(clause.OrderBy)
	if !ok || orderBy.Expression != nil {
		c.Builder = nil
		c.BeforeExpression = nil
		c.Build(builder)
		return
	}
	terms, _ := c.BeforeExpression.(orderTerms)
	builder.WriteString(c.Name)
	builder.WriteByte(' ')
	for i, column := range orderBy.Columns {
		if i > 0 {
			builder.WriteByte(',')
		}
		if term, ok := terms.term(column.Column); ok {
			term.Build(builder)
		} else {
			builder.WriteQuoted(column.Column)
		}
		if column.Desc {
			builder.WriteString(" DESC")
		}
	}
}

// columnTokenPattern is a sort name: table.column as ColumnRef writes it,
// the same quoted with backticks or double quotes, or a bare column name.
// Only identifiers match.
var columnTokenPattern = regexp.MustCompile("^(?:`([A-Za-z0-9_]+)`\\.`([A-Za-z0-9_]+)`" +
	`|"([A-Za-z0-9_]+)"\."([A-Za-z0-9_]+)"` +
	`|([A-Za-z0-9_]+)\.([A-Za-z0-9_]+)` +
	`|([A-Za-z0-9_]+))$`)

// parseColumnToken reads the table and column of a sort name such as
// campaigns.name, `campaigns`.`name`, "campaigns"."name" or name. The result
// is only compared with allowlist entries, see allowedColumn. ok is false
// for anything else.
func parseColumnToken(token string) (clause.Column, bool) {
	m := columnTokenPattern.FindStringSubmatch(token)
	if m == nil {
		return clause.Column{}, false
	}
	switch {
	case m[1] != "":
		return clause.Column{Table: m[1], Name: m[2]}, true
	case m[3] != "":
		return clause.Column{Table: m[3], Name: m[4]}, true
	case m[5] != "":
		return clause.Column{Table: m[5], Name: m[6]}, true
	default:
		return clause.Column{Name: m[7]}, true
	}
}

// columnKind tells how postgres sorts and searches an allowlisted column
type columnKind int

const (
	columnText columnKind = iota
	columnTime
	columnBool
	columnOther
)

// timeColumns are the sortable and searchable time columns whose name does
// not end in _at
var timeColumns = map[string]struct{}{
	"missing_since": {},
}

// boolColumns are the sortable and searchable boolean columns by name
var boolColumns = map[string]struct{}{
	"host_website":       {},
	"embedded_content":   {},
	"send_as_calendar":   {},
	"add_tracking_pixel": {},
	"allowed":            {},
	"is_usable":          {},
	"is_authorized":      {},
	"is_test":            {},
	"is_repeat_offender": {},
}

// nonTextColumns are the sortable and searchable columns that hold no text,
// no time and no boolean, by column name. postgres sorts them by value and
// casts them to text for a search, see Dialect.orderBySQL and
// Dialect.search. TestSortColumnKinds checks every allowlisted column
// against the postgres schema.
var nonTextColumns = map[string]struct{}{
	"id":               {},
	"recipient_id":     {},
	"anonymized_id":    {},
	"notable_event_id": {},
	"last_step_id":     {},
	"port":             {},
	"loop_count":       {},
	"advance_failures": {},
	"recipient_count":  {},
}

// kindOfColumn returns the kind of an allowlisted column by its name
func kindOfColumn(name string) columnKind {
	if _, ok := timeColumns[name]; ok || strings.HasSuffix(name, "_at") {
		return columnTime
	}
	if _, ok := boolColumns[name]; ok {
		return columnBool
	}
	if _, ok := nonTextColumns[name]; ok {
		return columnOther
	}
	return columnText
}
