package repository

import (
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/phishingclub/phishingclub/database/dbengine"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Dialect holds every SQL construct that sqlite and postgres write
// differently. The postgres SQL gives the results the sqlite SQL gives.
//
// Every SQL text a dialect returns is a constant or is made of identifiers
// quoted by the gorm dialector of the connection. No input reaches it: the
// identifiers are code constants or come from an allowlist.
type Dialect interface {
	// Name is the gorm dialector name, sqlite or postgres
	Name() string
	// IsPostgres is true for postgres
	IsPostgres() bool
	// Quote quotes a table or column name
	Quote(name string) string
	// QuoteColumn quotes table.column, or column alone when table is empty
	QuoteColumn(table, column string) string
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
}

// dialectOf returns the dialect of a connection
func dialectOf(db *gorm.DB) Dialect {
	if db == nil || db.Dialector == nil {
		return activeDialect()
	}
	return dialectFor(db.Dialector)
}

// activeDialect returns the dialect of the database the process opened, see
// dbengine. It is used where no connection is at hand.
func activeDialect() Dialect {
	return dialectFor(dbengine.Active())
}

func dialectFor(d gorm.Dialector) Dialect {
	if d.Name() == "postgres" {
		return postgresDialect{dialector: d}
	}
	return sqliteDialect{dialector: d}
}

// builderDialect returns the dialect of the statement being built
func builderDialect(builder clause.Builder) Dialect {
	if stmt, ok := builder.(*gorm.Statement); ok && stmt.DB != nil {
		return dialectOf(stmt.DB)
	}
	return activeDialect()
}

// quote writes names through the dialector, a dot between two names
func quote(d gorm.Dialector, names ...string) string {
	var b strings.Builder
	for i, name := range names {
		if i > 0 {
			b.WriteByte('.')
		}
		d.QuoteTo(&b, name)
	}
	return b.String()
}

// sqliteDialect writes the sqlite SQL
type sqliteDialect struct {
	dialector gorm.Dialector
}

func (sqliteDialect) Name() string     { return "sqlite" }
func (sqliteDialect) IsPostgres() bool { return false }

func (d sqliteDialect) Quote(name string) string { return quote(d.dialector, name) }

func (d sqliteDialect) QuoteColumn(table, column string) string {
	if table == "" {
		return quote(d.dialector, column)
	}
	return quote(d.dialector, table, column)
}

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
	return clause.Column{Table: table, Name: "rowid"}
}

// postgresDialect writes the postgres SQL that gives the same results as the
// sqlite SQL
type postgresDialect struct {
	dialector gorm.Dialector
}

func (postgresDialect) Name() string     { return "postgres" }
func (postgresDialect) IsPostgres() bool { return true }

func (d postgresDialect) Quote(name string) string { return quote(d.dialector, name) }

func (d postgresDialect) QuoteColumn(table, column string) string {
	if table == "" {
		return quote(d.dialector, column)
	}
	return quote(d.dialector, table, column)
}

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
	return clause.Column{Table: table, Name: "seq"}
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
func nullsFirst(db *gorm.DB, column clause.Column) (clause.OrderByColumn, error) {
	return orderTerm(db, clause.Expr{SQL: dialectOf(db).nullsFirstSQL(), Vars: []any{column}})
}

// orderTerm is an ORDER BY term built by gorm from a constant SQL text whose
// vars are only columns, which gorm writes quoted for the engine of db. The
// term is one column of the order list, as gorm adds the orders of later
// Order calls to such a list, where an order expression would replace them.
func orderTerm(db *gorm.DB, expr clause.Expr) (clause.OrderByColumn, error) {
	for _, v := range expr.Vars {
		if _, ok := v.(clause.Column); !ok {
			return clause.OrderByColumn{}, errors.New("an order term takes only columns")
		}
	}
	stmt := &gorm.Statement{DB: db}
	expr.Build(stmt)
	return clause.OrderByColumn{Column: clause.Column{Name: stmt.SQL.String(), Raw: true}}, nil
}

// columnTokenPattern is a column as the quoting helpers write it, with
// backticks for sqlite or double quotes for postgres, or a bare name
var columnTokenPattern = regexp.MustCompile("^(?:`([A-Za-z0-9_]+)`\\.`([A-Za-z0-9_]+)`" +
	`|"([A-Za-z0-9_]+)"\."([A-Za-z0-9_]+)"` +
	`|([A-Za-z0-9_]+)\.([A-Za-z0-9_]+)` +
	`|([A-Za-z0-9_]+))$`)

// parseColumnToken reads the table and column of a quoted column such as
// `campaigns`.`name`, "campaigns"."name", campaigns.name or name. The sort and
// search allowlists hold such tokens. ok is false for anything else.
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

// sameColumnToken reports whether two allowlist tokens name the same column.
// sqlite compares the text exactly. On postgres a token made when
// the program started is quoted for sqlite and one made later for postgres,
// so the names are compared, however each is quoted.
func sameColumnToken(d Dialect, a, b string) bool {
	if a == b {
		return true
	}
	if !d.IsPostgres() {
		return false
	}
	ca, okA := parseColumnToken(a)
	cb, okB := parseColumnToken(b)
	return okA && okB && ca == cb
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
