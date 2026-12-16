package repository

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/utils"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormutils "gorm.io/gorm/utils"
)

// defaultSearchColumns are searched in a list that has no allowlist
var defaultSearchColumns = []string{
	"name",
}

func withOffsetLimit(db *gorm.DB, offset, limit int) *gorm.DB {
	if offset == 0 && limit == 0 {
		return db
	}
	return db.Offset(offset).Limit(limit)
}

// ColumnRef names the column of a table as table.column, the form a sort
// column has in vo.QueryArgs.OrderBy. It is a name only: a sort or search
// name is looked up in an allowlist, and the allowlisted clause.Column is
// what gorm writes into the SQL. The name itself never reaches the SQL.
func ColumnRef(table, column string) string {
	return table + "." + column
}

// isIdentifier reports whether a table, column or alias name is a plain
// identifier: ASCII letters, digits and underscores, the names a sort name
// may hold, see columnTokenPattern
func isIdentifier(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// mustIdentifier panics on a name that is no plain identifier. The table
// and column helpers take code constants only, a name from a request must
// be looked up in an allowlist instead.
func mustIdentifier(name string) {
	if !isIdentifier(name) {
		panic("not a plain identifier: " + strconv.Quote(name))
	}
}

// col is the column of a table. gorm writes it quoted for the engine of the
// statement it is built into, as a var of a condition, select, join or order.
// table is empty for a column without a table. It panics on a name that is
// no plain identifier.
func col(table, name string) clause.Column {
	if table != "" {
		mustIdentifier(table)
	}
	mustIdentifier(name)
	return clause.Column{Table: table, Name: name}
}

// idCol is the id column of a table
func idCol(table string) clause.Column {
	return col(table, "id")
}

// SelectColumn is one item of a select list: a column of a table, under an
// alias or not, or every column of a table. It is made only by selectCol,
// selectColAs, selectAll and SelectTable, so no text can become an item.
type SelectColumn struct {
	column clause.Column
	every  bool
}

// selectCol selects the column of a table
func selectCol(table, name string) SelectColumn {
	return SelectColumn{column: col(table, name)}
}

// selectColAs selects the column of a table under an alias
func selectColAs(table, name, alias string) SelectColumn {
	mustIdentifier(alias)
	c := col(table, name)
	c.Alias = alias
	return SelectColumn{column: c}
}

// selectAll selects every column of a table, table.* with the table quoted
// by gorm
func selectAll(table string) SelectColumn {
	mustIdentifier(table)
	return SelectColumn{column: clause.Column{Table: table}, every: true}
}

// SelectTable is every column of a table, as the columns of a select
func SelectTable(tableName string) []SelectColumn {
	return []SelectColumn{selectAll(tableName)}
}

// errSelectColumn is the error of a select list item that is not made by
// the constructors of SelectColumn
var errSelectColumn = errors.New("select list item without a column")

// errSelectNestedJoin is the error of a select list on a statement that
// joins a nested relation, whose columns the list does not add
var errSelectNestedJoin = errors.New("a select list can not be used with a nested relation join")

// selectList is the select list selectColumns gives to gorm. gorm writes
// each item, a column quoted for the engine of the statement, with a comma
// between two items. The columns of a relation joined with Joins("Name")
// follow, as gorm adds them to a select of its own.
type selectList []SelectColumn

// Build writes the items and the relation columns
func (l selectList) Build(builder clause.Builder) {
	stmt, _ := builder.(*gorm.Statement)
	for i, item := range l {
		if i > 0 {
			builder.WriteByte(',')
		}
		switch {
		case item.every && item.column.Table != "":
			builder.WriteQuoted(clause.Table{Name: item.column.Table})
			builder.WriteString(".*")
		case !item.every && item.column.Name != "":
			builder.WriteQuoted(item.column)
		default:
			if stmt != nil {
				_ = stmt.AddError(errSelectColumn)
			}
		}
	}
	if stmt == nil {
		return
	}
	for _, column := range relationJoinColumns(stmt) {
		builder.WriteByte(',')
		builder.WriteQuoted(column)
	}
}

// relationJoinColumns are the columns gorm selects for the relations a
// statement joins by name (Joins("Company")). gorm adds them only to a
// select it builds itself, a select list must add them, the same way:
// every column of the related table, or the ones the join selects, each
// under the alias Relation__column that gorm reads into the relation.
// Joins by SQL text add nothing. A nested relation join (Joins("A.B")) is
// refused.
func relationJoinColumns(stmt *gorm.Statement) []clause.Column {
	if stmt.Schema == nil || len(stmt.Joins) == 0 {
		return nil
	}
	relations := stmt.Schema.Relationships.Relations
	seen := map[string]bool{}
	var out []clause.Column
	for _, join := range stmt.Joins {
		relation, ok := relations[join.Name]
		if !ok {
			if first, _, nested := strings.Cut(join.Name, "."); nested {
				if _, ok := relations[first]; ok {
					_ = stmt.AddError(errSelectNestedJoin)
				}
			}
			continue
		}
		alias := relation.Name
		if join.Alias != "" {
			alias = join.Alias
		}
		if seen[relation.Name] {
			continue
		}
		seen[relation.Name] = true
		columnStmt := gorm.Statement{
			Table: alias, DB: stmt.DB, Schema: relation.FieldSchema,
			Selects: join.Selects, Omits: join.Omits,
		}
		selected, restricted := columnStmt.SelectAndOmitColumns(false, false)
		for _, name := range relation.FieldSchema.DBNames {
			if v, ok := selected[name]; (ok && v) || (!ok && !restricted) {
				out = append(out, clause.Column{
					Table: alias,
					Name:  name,
					Alias: gormutils.NestedRelationName(alias, name),
				})
			}
		}
	}
	return out
}

// selectColumns selects columns, see selectList
func selectColumns(db *gorm.DB, columns ...SelectColumn) *gorm.DB {
	return db.Select("?", selectList(columns))
}

// selectTableColumns selects the named columns of a table, every column
// when no name is given. A table or column name that is no plain
// identifier is refused with an error of the query.
func selectTableColumns(db *gorm.DB, table string, names []string) *gorm.DB {
	if len(names) == 0 {
		return db
	}
	list := make(selectList, len(names))
	for i, name := range names {
		if !isIdentifier(table) || !isIdentifier(name) {
			tx := db.Clauses()
			_ = tx.AddError(fmt.Errorf("not a column name: %q", name))
			return tx
		}
		list[i] = selectCol(table, name)
	}
	return selectColumns(db, list...)
}

// assignTableToColumns is the allowlist of the named columns of a table.
// It panics on a name that is no plain column name, the names are code
// constants.
func assignTableToColumns(table string, columns []string) []clause.Column {
	out := make([]clause.Column, len(columns))
	for i, column := range columns {
		if c, ok := parseColumnToken(column); !ok || c.Table != "" || c.Name != column {
			panic("not a column name: " + column)
		}
		out[i] = col(table, column)
	}
	return out
}

// allowedColumn returns the allowlisted column a sort name refers to. The
// name is a column of table or table.column, plain or quoted, see
// parseColumnToken; table may be empty when the name must hold the table.
// The name is only compared: the column returned is the allowlist entry.
func allowedColumn(allowed []clause.Column, table, name string) (clause.Column, bool) {
	column, ok := parseColumnToken(name)
	if !ok {
		return clause.Column{}, false
	}
	if column.Table == "" {
		column.Table = table
	}
	for _, a := range allowed {
		if a.Table == column.Table && a.Name == column.Name && a.Alias == "" && !a.Raw {
			return a, true
		}
	}
	return clause.Column{}, false
}

// columnsOfRefs is the allowlist of the columns a map of sort names refers
// to, each value a ColumnRef. It panics on a value that is no column, the
// maps are code constants.
func columnsOfRefs(refs map[string]string) []clause.Column {
	out := make([]clause.Column, 0, len(refs))
	for _, ref := range refs {
		column, ok := parseColumnToken(ref)
		if !ok || column.Table == "" {
			panic("not a table column: " + ref)
		}
		out = append(out, column)
	}
	return out
}

// isColumn reports whether a sort name refers to the column
func isColumn(name string, column clause.Column) bool {
	_, ok := allowedColumn([]clause.Column{column}, "", name)
	return ok
}

// WithOrderBy sorts by an allowlisted column, ignoring the case of ASCII
// letters, see Dialect.orderBySQL. orderBy is looked up in the allowlist,
// a name not in it is refused, and without an allowlist every name is.
func WithOrderBy(db *gorm.DB, orderBy string, desc bool, allowed ...clause.Column) (*gorm.DB, error) {
	return withOrderByOn(db, "", orderBy, desc, allowed)
}

// withOrderByOn is WithOrderBy where a name without a table is a column of
// table
func withOrderByOn(db *gorm.DB, table, orderBy string, desc bool, allowed []clause.Column) (*gorm.DB, error) {
	if orderBy == "" {
		return db, nil
	}
	column, ok := allowedColumn(allowed, table, orderBy)
	if !ok {
		return db, fmt.Errorf("not known or allowed column: %s", orderBy)
	}
	// a text sort ignores the case of letters by sorting on the lower case value,
	// so the database can not use the index of the column and sorts the rows
	// itself. Measured on sqlite, a page of 25 from 100000 rows takes about 20 ms.
	// This is accepted for the admin lists. A case insensitive collation or an
	// index on the lower case value differs per database
	return db.Clauses(orderByTerm(column, desc)), nil
}

// orderByTerm is the ORDER BY term of an allowlisted column that ignores
// the case of ASCII letters, see Dialect.orderBySQL
func orderByTerm(column clause.Column, desc bool) orderTerm {
	return orderTerm{expr: dialectExpr{pick: func(d Dialect) clause.Expression {
		return clause.Expr{SQL: d.orderBySQL(kindOfColumn(column.Name), desc), Vars: []any{column}}
	}}}
}

// orderByColumnTerm is the ORDER BY expression of an allowlisted column
// sorted by its stored value, see Dialect.orderByStoredSQL
func orderByColumnTerm(d Dialect, column clause.Column, desc bool) clause.Expression {
	return clause.Expr{SQL: d.orderByStoredSQL(kindOfColumn(column.Name), desc), Vars: []any{column}}
}

func useQuery(db *gorm.DB, tableName string, q *vo.QueryArgs, allowdColumns ...clause.Column) (*gorm.DB, error) {
	if q == nil {
		return db, nil
	}
	db = withOffsetLimit(db, q.Offset, q.Limit)
	var err error
	if q.OrderBy != "" {
		db, err = withOrderByOn(db, tableName, q.OrderBy, q.Desc, allowdColumns)
		if err != nil {
			return db, errs.Wrap(err)
		}
	}
	// handle search
	if q.Search != "" {
		searchColumns := allowdColumns
		// if no columns are allowed, use the default
		if len(searchColumns) == 0 {
			searchColumns = assignTableToColumns(tableName, defaultSearchColumns)
		}
		// remove search symbols
		search := strings.ReplaceAll(q.Search, "%", " ")
		search = strings.ReplaceAll(search, "_", " ")
		db = db.Where(searchCondition(dialectOf(db), searchColumns, "%"+search+"%"))
	}
	return db, errs.Wrap(err)
}

// searchCondition matches a row when any of the allowlisted columns matches
// the LIKE pattern, see Dialect.search. The columns are written quoted by
// gorm, the pattern is bound.
func searchCondition(d Dialect, columns []clause.Column, pattern string) clause.Expression {
	matches := make([]clause.Expression, 0, len(columns))
	for _, column := range columns {
		matches = append(matches, d.search(column, kindOfColumn(column.Name), pattern))
	}
	if len(matches) == 0 {
		return clause.Expr{SQL: "1 = 0"}
	}
	return clause.Or(matches...)
}

// withPeek makes a paged query read one row more than the page holds, so
// trimPeek can tell a next page exists without a second query
func withPeek(db *gorm.DB, q *vo.QueryArgs) *gorm.DB {
	if q == nil || q.Limit <= 0 {
		return db
	}
	return db.Limit(q.Limit + 1)
}

// trimPeek removes the extra row a withPeek query read and reports whether
// there was one, which means a next page exists
func trimPeek[T any](rows *[]T, q *vo.QueryArgs) bool {
	if q == nil || q.Limit <= 0 || len(*rows) <= q.Limit {
		return false
	}
	*rows = (*rows)[:q.Limit]
	return true
}

// leftJoinSQL is the join LeftJoinOn and LeftJoinOnWithAlias give to gorm
const leftJoinSQL = "LEFT JOIN ? on ? = ?"

// LeftJoinOn joins tableRight on tableLeft.columnLeft = tableRight.columnRight.
// The results are the arguments of gorm Joins or InnerJoins, as in
// db.Joins(LeftJoinOn(...)): a constant join and the table and columns,
// which gorm quotes for the engine of the statement.
// It panics on a name that is no plain identifier.
func LeftJoinOn(tableLeft, columnLeft, tableRight, columnRight string) (string, any, any, any) {
	mustIdentifier(tableRight)
	return leftJoinSQL,
		clause.Table{Name: tableRight},
		col(tableLeft, columnLeft),
		col(tableRight, columnRight)
}

// LeftJoinOnWithAlias is LeftJoinOn with the joined table under an alias
func LeftJoinOnWithAlias(tableLeft, columnLeft, tableRight, columnRight, alias string) (string, any, any, any) {
	mustIdentifier(tableRight)
	mustIdentifier(alias)
	return leftJoinSQL,
		clause.Table{Name: tableRight, Alias: alias},
		col(tableLeft, columnLeft),
		col(alias, columnRight)
}

// companyColumn is the company_id column of a table
func companyColumn(tableName string) clause.Column {
	return col(tableName, "company_id")
}

// programColumn is the program_id column of a table
func programColumn(tableName string) clause.Column {
	return col(tableName, "program_id")
}

// withCompanyIncludingNullContext limits rows to the company and global rows
// if companyID is nil only global rows are used
func withCompanyIncludingNullContext(db *gorm.DB, companyID *uuid.UUID, tableName string) *gorm.DB {
	column := companyColumn(tableName)
	if companyID != nil {
		return db.Where(clause.Or(
			clause.Eq{Column: column, Value: companyID},
			clause.Eq{Column: column, Value: nil},
		))
	}
	return db.Where(clause.Eq{Column: column, Value: nil})
}

// whereCompany adds a where company id
// if companyID is nil it adds company_id IS NULL
func whereCompany(db *gorm.DB, tableName string, companyID *uuid.UUID) *gorm.DB {
	column := companyColumn(tableName)
	if companyID == nil {
		return db.Where(clause.Eq{Column: column, Value: nil})
	}
	return db.Where(clause.Eq{Column: column, Value: companyID})
}

// whereCompanyIsNull adds a where company id is null
func whereCompanyIsNull(db *gorm.DB, tableName string) *gorm.DB {
	return db.Where(clause.Eq{Column: companyColumn(tableName), Value: nil})
}

// AddTimestamps adds created_at and updated_at to a map
func AddTimestamps(row map[string]interface{}) {
	now := utils.NowRFC3339UTC()
	row["created_at"] = now
	row["updated_at"] = now
}

// AddCreatedAt adds updated_at to a map
func AddUpdatedAt(row map[string]interface{}) {
	row["updated_at"] = utils.NowRFC3339UTC()
}

// CheckColumnIsUnique checks if a column is unique within a company and globally
// if companyID is nil, it is global no other row should use the name, period.
// if companyID is set, then the same column id should not use it, and no null company ID
// the column is passed as a quoted column, never as SQL text
func CheckColumnIsUnique(
	ctx context.Context,
	db *gorm.DB,
	table string,
	column string,
	value string,
	companyID *uuid.UUID,
	currentID *uuid.UUID, // if currentID is set, it is allowed to use the same value
) (bool, error) {
	var count int64
	tx := db.Table(table)

	tx = tx.Where(clause.Eq{Column: clause.Column{Name: column}, Value: value})
	if companyID != nil {
		companyCol := clause.Column{Name: "company_id"}
		tx = tx.Where(clause.Or(
			clause.Eq{Column: companyCol, Value: companyID},
			clause.Eq{Column: companyCol, Value: nil},
		))
	}
	if currentID != nil {
		tx = tx.Where("id != ?", currentID)
	}

	result := tx.Count(&count)
	if result.Error != nil {
		return false, result.Error
	}
	return count == 0, nil
}

func UUIDsToStrings(ids []*uuid.UUID) []string {
	args := []string{}
	for _, s := range ids {
		args = append(args, s.String())
	}
	return args
}

// CheckNameIsUnique checks if a name is unique within a company and globally
// if companyID is nil, it is global no other row should use the name, period.
// if companyID is set, then the same company id should not use it, and no null company ID
func CheckNameIsUnique(
	ctx context.Context,
	db *gorm.DB,
	table string,
	name string,
	companyID *uuid.UUID,
	currentID *uuid.UUID,
) (bool, error) {
	return CheckColumnIsUnique(ctx, db, table, "name", name, companyID, currentID)
}
