package dbengine

import (
	"database/sql/driver"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ArrayParam is a list bound as one postgres array parameter, for
// `col = ANY(?)` and `col <> ALL(?)`. gorm writes a slice as one parameter
// per value, a struct as one parameter, so the list is kept in a struct. pgx
// encodes it as an array of the type postgres reads for the parameter, a
// uuid column gives uuid[], so uuid values given as text work as well.
// Postgres only.
type ArrayParam struct {
	pgtype.FlatArray[any]
}

// NewArrayParam returns the values as one array parameter. A nil pointer
// becomes a NULL element, as gorm binds it; pgx would call the value method
// of a nil pointer of a driver value such as *uuid.UUID.
func NewArrayParam(values []any) ArrayParam {
	elements := make(pgtype.FlatArray[any], len(values))
	for i, v := range values {
		if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
			continue
		}
		elements[i] = v
	}
	return ArrayParam{FlatArray: elements}
}

// RegisterArrayIN makes every `col IN (...)` of two or more plain values in
// the WHERE clause of a postgres db bind the values as one array parameter,
// `col = ANY(?)`, and `col NOT IN (...)` as `col <> ALL(?)`. A statement may
// bind at most 65535 parameters on postgres, so a list of one parameter per
// id would fail for a very large campaign or group, gorm preloads included.
// The meaning is the same, NULL included. Lists that hold an expression, a
// sub query or a nested list, and columns that are not a plain column, are
// left as gorm builds them. An empty list keeps gorm's `IN (NULL)`.
func RegisterArrayIN(db *gorm.DB) {
	db.ClauseBuilders[clause.Where{}.Name()] = buildWhereWithArrays
}

// buildWhereWithArrays builds a WHERE clause with its IN lists as arrays,
// see RegisterArrayIN. The clause of the statement is not changed, the
// rewrite is a copy.
func buildWhereWithArrays(c clause.Clause, builder clause.Builder) {
	if where, ok := c.Expression.(clause.Where); ok {
		c.Expression = clause.Where{Exprs: arraysIn(where.Exprs)}
	}
	c.Build(builder)
}

// arraysIn returns the expressions with each IN list as an array
func arraysIn(exprs []clause.Expression) []clause.Expression {
	out := make([]clause.Expression, len(exprs))
	for i, e := range exprs {
		out[i] = arrayIn(e)
	}
	return out
}

// arrayIn returns the expression with its IN lists as arrays, see
// RegisterArrayIN. AND, OR and NOT are walked, nothing else.
func arrayIn(e clause.Expression) clause.Expression {
	switch v := e.(type) {
	case clause.IN:
		if anyIN, ok := asArrayIN(v); ok {
			return anyIN
		}
		return v
	case clause.AndConditions:
		return clause.AndConditions{Exprs: arraysIn(v.Exprs)}
	case clause.OrConditions:
		return clause.OrConditions{Exprs: arraysIn(v.Exprs)}
	case clause.NotConditions:
		return clause.NotConditions{Exprs: arraysIn(v.Exprs)}
	}
	return e
}

// asArrayIN returns the IN as an array IN when its column and values allow
func asArrayIN(in clause.IN) (arrayIN, bool) {
	switch in.Column.(type) {
	case clause.Column, string:
	default:
		return arrayIN{}, false
	}
	if len(in.Values) < 2 {
		return arrayIN{}, false
	}
	for _, v := range in.Values {
		if !plainValue(v) {
			return arrayIN{}, false
		}
	}
	return arrayIN{column: in.Column, values: in.Values}, true
}

// plainValue reports whether pgx binds v as one scalar value: nil, a driver
// value, a time or a value that is no list, no expression and no sub query
func plainValue(v any) bool {
	switch v.(type) {
	case nil, driver.Valuer, time.Time:
		return true
	case clause.Expression, *gorm.DB, []any, []byte:
		return false
	}
	switch reflect.ValueOf(v).Kind() {
	case reflect.Slice, reflect.Array, reflect.Map, reflect.Struct, reflect.Func, reflect.Chan:
		return false
	}
	return true
}

// arrayIN is an IN list bound as one array parameter, see RegisterArrayIN
type arrayIN struct {
	column any
	values []any
}

// Build writes `col = ANY(?)`
func (in arrayIN) Build(builder clause.Builder) {
	builder.WriteQuoted(in.column)
	builder.WriteString(" = ANY(")
	builder.AddVar(builder, NewArrayParam(in.values))
	builder.WriteByte(')')
}

// NegationBuild writes `col <> ALL(?)`, the same as NOT (col = ANY(?))
func (in arrayIN) NegationBuild(builder clause.Builder) {
	builder.WriteQuoted(in.column)
	builder.WriteString(" <> ALL(")
	builder.AddVar(builder, NewArrayParam(in.values))
	builder.WriteByte(')')
}

// AnyOf returns `col = ANY(?)` with the values as one array parameter, as
// `col IN (...)`. An empty list matches no row, as `col IN (NULL)`. Postgres
// only.
func AnyOf(column clause.Column, values []any) clause.Expression {
	return clause.Expr{SQL: "? = ANY(?)", Vars: []any{column, NewArrayParam(values)}}
}

// NotAll returns `col <> ALL(?)` with the values as one array parameter, as
// `col NOT IN (...)`. `<> ALL` of an empty array is true for every row, while
// `NOT IN (NULL)` is true for none, so an empty list gives FALSE and matches
// no row, never every row. Postgres only.
func NotAll(column clause.Column, values []any) clause.Expression {
	if len(values) == 0 {
		return clause.Expr{SQL: "FALSE"}
	}
	return clause.Expr{SQL: "? <> ALL(?)", Vars: []any{column, NewArrayParam(values)}}
}
