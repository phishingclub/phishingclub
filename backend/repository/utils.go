package repository

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/utils"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var defaultAllowdSearchColumns = []string{
	"name",
}

var defaultAllowdColumns = map[string]struct{}{
	"name":       {},
	"created_at": {},
	"updated_at": {},
}

func withOffsetLimit(db *gorm.DB, offset, limit int) *gorm.DB {
	if offset == 0 && limit == 0 {
		return db
	}
	return db.Offset(offset).Limit(limit)
}

func WithOrderBy(db *gorm.DB, orderBy string, desc bool, allowed ...string) (*gorm.DB, error) {
	if orderBy == "" {
		return db, nil
	}
	// if no allowed columns are provided, use the default
	// else check if the column is allowed
	if len(allowed) == 0 {
		if _, ok := defaultAllowdColumns[orderBy]; !ok {
			return db, fmt.Errorf(
				"not known or allowed column: %s - allowd: %s",
				orderBy,
				defaultAllowdColumns,
			)
		}
	} else {
		// the allowlists are made when the program starts, so a column
		// quoted for postgres matches its allowlist entry quoted for sqlite
		d := dialectOf(db)
		if !slices.ContainsFunc(allowed, func(a string) bool { return sameColumnToken(d, a, orderBy) }) {
			return db, fmt.Errorf(
				"not known or allowed column: %s - allowd: %s",
				orderBy,
				allowed,
			)
		}
	}
	// TODO this ruins all indexes performance but is a quick fix to work for all databases
	// to ensure that the order by is case insensitive
	// the real solution is to use a case insensitive collation
	// but these differ per database, another option would be LOWER indexes for some columns however this is also not ideal
	term, err := orderByTerm(db, orderBy, desc)
	if err != nil {
		return db, err
	}
	return db.Order(term), nil
}

// orderByTerm is the ORDER BY term of an allowlisted column that ignores
// the case of ASCII letters, see Dialect.orderBySQL. The column is read
// from the allowlist token and written quoted by gorm.
func orderByTerm(db *gorm.DB, orderBy string, desc bool) (clause.OrderByColumn, error) {
	column, ok := parseColumnToken(orderBy)
	if !ok {
		return clause.OrderByColumn{}, fmt.Errorf("not a plain column: %s", orderBy)
	}
	d := dialectOf(db)
	return orderTerm(db, clause.Expr{SQL: d.orderBySQL(kindOfColumn(column.Name), desc), Vars: []any{column}})
}

// orderByColumnTerm is the ORDER BY term of an allowlisted column sorted by
// its stored value, see Dialect.orderByStoredSQL. It is an expression for a
// raw query.
func orderByColumnTerm(d Dialect, orderBy string, desc bool) (clause.Expression, error) {
	column, ok := parseColumnToken(orderBy)
	if !ok {
		return nil, fmt.Errorf("not a plain column: %s", orderBy)
	}
	return clause.Expr{SQL: d.orderByStoredSQL(kindOfColumn(column.Name), desc), Vars: []any{column}}, nil
}

func assignTableToColumn(table, column string) string {
	// if the column already contains a dot, it is already formatted
	if strings.Contains(column, ".") {
		return column
	}
	return TableColumn(table, column)
}

// assignTableToColumns returns a new slice with the table assigned to every
// column, the given slice is not changed
func assignTableToColumns(table string, columns []string) []string {
	out := make([]string, len(columns))
	for i, column := range columns {
		out[i] = assignTableToColumn(table, column)
	}
	return out
}

func useQuery(db *gorm.DB, tableName string, q *vo.QueryArgs, allowdColumns ...string) (*gorm.DB, error) {
	if q == nil {
		return db, nil
	}
	db = withOffsetLimit(db, q.Offset, q.Limit)
	// only apply orderby if it's not empty to avoid generating invalid column names like `table`.``
	var err error
	if q.OrderBy != "" {
		db, err = WithOrderBy(db, assignTableToColumn(tableName, q.OrderBy), q.Desc, allowdColumns...)
		if err != nil {
			return db, errs.Wrap(err)
		}
	}
	// handle search
	if q.Search != "" {
		searchColumns := []string{}
		// add columns that are allowed to be searched in
		for _, column := range allowdColumns {
			searchColumns = append(
				searchColumns,
				assignTableToColumn(tableName, column),
			)
		}
		// if no columns has been added, use the default
		if len(searchColumns) == 0 {
			searchColumns = assignTableToColumns(tableName, defaultAllowdSearchColumns)
		}
		// remove search symbols
		search := strings.ReplaceAll(q.Search, "%", " ")
		search = strings.ReplaceAll(search, "_", " ")
		db.Where(searchCondition(dialectOf(db), searchColumns, "%"+search+"%"))
	}
	return db, errs.Wrap(err)
}

// searchCondition matches a row when any of the allowlisted columns matches
// the LIKE pattern, see Dialect.search. The columns are read from the
// allowlist tokens and written quoted by gorm, the pattern is bound.
func searchCondition(d Dialect, columns []string, pattern string) clause.Expression {
	matches := make([]clause.Expression, 0, len(columns))
	for _, token := range columns {
		column, ok := parseColumnToken(token)
		if !ok {
			// an allowlist entry that is no plain column is not searched
			continue
		}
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

/*
func useQueryWithTable(db *gorm.DB, table string, q *vo.QueryArgs, allowdColumns ...string) (*gorm.DB, error) {
	if q == nil {
		return db, nil
	}
	db = withOffsetLimit(db, q.Offset, q.Limit)
	db, err := WithOrderByOnTable(db, table, q.OrderBy, q.Desc, allowdColumns...)
	// handle search
	if q.Search != "" {
		searchColumns := []string{}
		// add columns that are allowed to be searched in
		for _, column := range allowdColumns {
			if column == "created_at" || column == "updated_at" {
				continue
			}
			searchColumns = append(searchColumns, column)
		}
		// if no columns has been added, use the default
		if len(searchColumns) == 0 {
			searchColumns = defaultAllowdSearchColumns
		}
		// remove search symbols
		search := strings.ReplaceAll(q.Search, "%", " ")
		search = strings.ReplaceAll(search, "_", " ")
		// build the LIKE query
		// todo perhaps this needs table prefix also
		var searches []interface{}
		q := ""
		for i, column := range searchColumns {
			if i == 0 {
				q += column + " LIKE ?"
			} else {
				q += " OR " + column + " LIKE ?"
			}
			searches = append(searches, "%"+search+"%")
		}
		db.Where(q, searches...)
	}
	return db,errs.Wrap(err)
}
*/

func SelectTable(tableName string) []string {
	return []string{TableColumnAll(tableName)}
}

// SelectColumnAs creates a list of columns with aliases column is map[column]alias
func SelectColumnAs(tableName string, columns map[string]string) []string {
	var cols []string
	for key, value := range columns {
		cols = append(cols, TableColumn(tableName, value)+" AS "+key)
	}
	return cols
}

func useSelect(db *gorm.DB, fields []string) *gorm.DB {
	if len(fields) == 0 {
		return db
	}
	return db.Select(fields)
}

// leftJoinSQL is the join LeftJoinOn and LeftJoinOnWithAlias give to gorm
const leftJoinSQL = "LEFT JOIN ? on ? = ?"

// LeftJoinOn joins tableRight on tableLeft.columnLeft = tableRight.columnRight.
// The results are the arguments of gorm Joins or InnerJoins, as in
// db.Joins(LeftJoinOn(...)): a constant join and the table and columns,
// which gorm quotes for the engine of the statement.
func LeftJoinOn(tableLeft, columnLeft, tableRight, columnRight string) (string, any, any, any) {
	return leftJoinSQL,
		clause.Table{Name: tableRight},
		clause.Column{Table: tableLeft, Name: columnLeft},
		clause.Column{Table: tableRight, Name: columnRight}
}

// LeftJoinOnWithAlias is LeftJoinOn with the joined table under an alias
func LeftJoinOnWithAlias(tableLeft, columnLeft, tableRight, columnRight, alias string) (string, any, any, any) {
	return leftJoinSQL,
		clause.Table{Name: tableRight, Alias: alias},
		clause.Column{Table: tableLeft, Name: columnLeft},
		clause.Column{Table: alias, Name: columnRight}
}

// companyColumn is the company_id column of a table
func companyColumn(tableName string) clause.Column {
	return clause.Column{Table: tableName, Name: "company_id"}
}

// programColumn is the program_id column of a table
func programColumn(tableName string) clause.Column {
	return clause.Column{Table: tableName, Name: "program_id"}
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

func TableSelect(selects ...string) string {
	return strings.Join(
		selects,
		",",
	)
}

// TableColumn is table.column quoted for the engine the process runs on, see
// dbengine. The names must be code constants or allowlisted.
func TableColumn(tableName, columnName string) string {
	return activeDialect().QuoteColumn(tableName, columnName)
}

// TableColumnAlias is TableColumn AS alias, the alias quoted too
func TableColumnAlias(tableName, columnName, alias string) string {
	d := activeDialect()
	return d.QuoteColumn(tableName, columnName) + " AS " + d.Quote(alias)
}

// TableColumnAll is every column of a table, table.*
func TableColumnAll(tableName string) string {
	return activeDialect().Quote(tableName) + ".*"
}

func TableColumnID(tableName string) string {
	return TableColumn(tableName, "id")
}
