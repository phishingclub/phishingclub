package dbcopy

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/database/dbengine"
	"github.com/phishingclub/phishingclub/seed"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// identifierPattern is the only form of table, column and constraint name
// the copy uses. Every name read from a catalog is checked against it and is
// then only used through clause.Table, clause.Column or as a bound value.
var identifierPattern = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// kind is how a target column type is filled
type kind int

const (
	kindUUID kind = iota
	kindTime
	kindBool
	kindInt
	kindText
	kindFloat
	kindBytes
)

// column is a column of a target table
type column struct {
	name     string
	udt      string
	kind     kind
	intBits  int
	maxLen   int
	nullable bool
	identity bool
	// srcType is the declared type of the column in the source, lower case
	srcType string
}

// foreignKey is a single column foreign key of a target table
type foreignKey struct {
	name         string
	column       string
	parent       string
	parentColumn string
}

// table is one table of the copy plan
type table struct {
	name string
	// columns are the target columns in their order. The seq column, which
	// only postgres has, is filled from the rowid.
	columns []*column
	// read are the columns read from the source, every column but seq
	read []*column
	// seq is set when the table has the seq column
	seq bool
	fks []foreignKey
}

// targetColumnRow is a row of information_schema.columns
type targetColumnRow struct {
	ColumnName             string
	UdtName                string
	CharacterMaximumLength *int64
	IsNullable             string
	IsIdentity             string
}

// foreignKeyRow is a row of the foreign key query
type foreignKeyRow struct {
	Name         string
	Child        string
	ChildColumn  string
	Parent       string
	ParentColumn string
	Columns      int
}

// checkIdentifier refuses a name that is not a plain lower case identifier
func checkIdentifier(what, name string) error {
	if !identifierPattern.MatchString(name) {
		return fmt.Errorf("%w: %s name %q is not a plain lower case identifier", ErrSchema, what, name)
	}
	return nil
}

// expectedTables returns the tables of the application: the table of each
// schema model and the join table of each many to many relation
func expectedTables(db *gorm.DB) ([]string, error) {
	seen := map[string]bool{}
	cache := &sync.Map{}
	for _, m := range seed.SchemaTables() {
		s, err := schema.Parse(m, cache, db.NamingStrategy)
		if err != nil {
			return nil, err
		}
		seen[s.Table] = true
		for _, rel := range s.Relationships.Relations {
			if rel.JoinTable != nil {
				seen[rel.JoinTable.Table] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for t := range seen {
		out = append(out, t)
	}
	sort.Strings(out)
	return out, nil
}

// isPostgresOnly is true for a table only postgres has
func isPostgresOnly(name string) bool {
	for _, t := range database.PostgresOnlyTables {
		if t == name {
			return true
		}
	}
	return false
}

// targetTables returns the tables of the current schema of the target
func targetTables(db *gorm.DB) ([]string, error) {
	var names []string
	err := db.Raw("SELECT tablename FROM pg_tables WHERE schemaname = current_schema() ORDER BY tablename").Scan(&names).Error
	return names, err
}

// targetObjectsSQL lists the objects of the current schema the copy does
// not accept: any object another role owns, and objects of kinds the
// application never makes (views, foreign tables, functions, operators,
// collations and types of their own). Such an object could shadow a built
// in function, or hide data or rules from the copy.
const targetObjectsSQL = `SELECT kind, name FROM (
	SELECT 'relation' AS kind, c.relname AS name
	FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
	WHERE n.nspname = current_schema()
		AND (pg_get_userbyid(c.relowner) <> current_user OR c.relkind NOT IN ('r', 'i', 'S'))
	UNION ALL
	SELECT 'function', p.proname
	FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
	WHERE n.nspname = current_schema()
	UNION ALL
	SELECT 'operator', o.oprname
	FROM pg_operator o JOIN pg_namespace n ON n.oid = o.oprnamespace
	WHERE n.nspname = current_schema()
	UNION ALL
	SELECT 'collation', co.collname
	FROM pg_collation co JOIN pg_namespace n ON n.oid = co.collnamespace
	WHERE n.nspname = current_schema()
	UNION ALL
	SELECT 'type', t.typname
	FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
	WHERE n.nspname = current_schema()
		AND (pg_get_userbyid(t.typowner) <> current_user OR (t.typrelid = 0 AND t.typcategory <> 'A'))
) o ORDER BY kind, name LIMIT 20`

// indexRecordsSQL lists the index records of schema_index_versions that do
// not name an index of the current schema on a table of the application.
// The schema build trusts a record whose index exists, so a record the
// copy did not make must not be there.
const indexRecordsSQL = `SELECT v.name
	FROM schema_index_versions v
	LEFT JOIN (
		pg_class i
		JOIN pg_namespace n ON n.oid = i.relnamespace AND n.nspname = current_schema()
		JOIN pg_index x ON x.indexrelid = i.oid
		JOIN pg_class t ON t.oid = x.indrelid
	) ON i.relname = v.name AND i.relkind = 'i'
	WHERE t.relname IS NULL OR NOT (t.relname::text = ANY(?))
	ORDER BY v.name LIMIT 20`

// targetObject is a row of targetObjectsSQL
type targetObject struct {
	Kind string
	Name string
}

// checkTarget refuses a target that is not empty, has no current schema,
// does not store UTF8, or holds objects the copy did not make. A schema left
// by an earlier run that did not commit (tables, indexes, sequences and index
// records of this application, all empty and owned by the user) is accepted.
func checkTarget(db *gorm.DB) error {
	var current *string
	if err := db.Raw("SELECT current_schema()").Scan(&current).Error; err != nil {
		return err
	}
	if current == nil || *current == "" {
		return fmt.Errorf("%w: the target has no current schema, check the search_path of the user", ErrTarget)
	}
	var encoding string
	if err := db.Raw("SHOW server_encoding").Scan(&encoding).Error; err != nil {
		return err
	}
	if !strings.EqualFold(encoding, "UTF8") {
		return fmt.Errorf("%w: the target database uses the %s encoding, create it with ENCODING 'UTF8'", ErrTarget, encoding)
	}
	var objects []targetObject
	if err := db.Raw(targetObjectsSQL).Scan(&objects).Error; err != nil {
		return err
	}
	if len(objects) > 0 {
		names := make([]string, 0, len(objects))
		for _, o := range objects {
			names = append(names, o.Kind+" "+SafeText(o.Name))
		}
		return fmt.Errorf(
			"%w: the schema %s holds objects the copy does not make, or that another role owns: %s; "+
				"use a new empty database owned by the user of the application",
			ErrTargetNotEmpty, SafeText(*current), strings.Join(names, ", "),
		)
	}
	names, err := targetTables(db)
	if err != nil {
		return err
	}
	var full []string
	for _, t := range names {
		if isPostgresOnly(t) {
			continue
		}
		if err := checkIdentifier("target table", t); err != nil {
			// a table this command can not name is not empty for it
			full = append(full, SafeText(t))
			continue
		}
		var one []int
		if err := db.Raw("SELECT 1 FROM ? LIMIT 1", clause.Table{Name: t}).Scan(&one).Error; err != nil {
			return err
		}
		if len(one) > 0 {
			full = append(full, t)
		}
	}
	if len(full) > 0 {
		return fmt.Errorf(
			"%w: tables %s hold rows; the target database must be empty, create a new database or drop this one",
			ErrTargetNotEmpty, strings.Join(full, ", "),
		)
	}
	for _, t := range names {
		if t != database.SCHEMA_INDEX_VERSION_TABLE {
			continue
		}
		expected, err := expectedTables(db)
		if err != nil {
			return err
		}
		var stray []string
		if err := db.Raw(indexRecordsSQL, dbengine.NewArrayParam(toAny(expected))).Scan(&stray).Error; err != nil {
			return err
		}
		if len(stray) > 0 {
			for i := range stray {
				stray[i] = SafeText(stray[i])
			}
			return fmt.Errorf(
				"%w: %s holds records of indexes that are not indexes of the application: %s; "+
					"use a new empty database owned by the user of the application",
				ErrTargetNotEmpty, database.SCHEMA_INDEX_VERSION_TABLE, strings.Join(stray, ", "),
			)
		}
	}
	return nil
}

// supportedType maps a target column type to its kind
func supportedType(c *column) error {
	switch c.udt {
	case "uuid":
		c.kind = kindUUID
	case "timestamptz":
		c.kind = kindTime
	case "bool":
		c.kind = kindBool
	case "int2":
		c.kind, c.intBits = kindInt, 16
	case "int4":
		c.kind, c.intBits = kindInt, 32
	case "int8":
		c.kind, c.intBits = kindInt, 64
	case "text", "varchar":
		c.kind = kindText
	case "numeric", "float8":
		c.kind = kindFloat
	case "bytea":
		c.kind = kindBytes
	default:
		return fmt.Errorf("%w: column type %s is not supported by the copy", ErrSchema, c.udt)
	}
	return nil
}

// targetColumns reads the columns of a target table
func targetColumns(db *gorm.DB, name string) ([]*column, error) {
	var rows []targetColumnRow
	err := db.Raw(
		`SELECT column_name, udt_name, character_maximum_length, is_nullable, is_identity
		FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = ?
		ORDER BY ordinal_position`,
		name,
	).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	cols := make([]*column, 0, len(rows))
	for _, r := range rows {
		if err := checkIdentifier("column of "+name, r.ColumnName); err != nil {
			return nil, err
		}
		c := &column{
			name:     r.ColumnName,
			udt:      r.UdtName,
			nullable: r.IsNullable == "YES",
			identity: r.IsIdentity == "YES",
		}
		if r.CharacterMaximumLength != nil {
			c.maxLen = int(*r.CharacterMaximumLength)
		}
		if err := supportedType(c); err != nil {
			return nil, fmt.Errorf("%s.%s: %w", name, c.name, err)
		}
		cols = append(cols, c)
	}
	return cols, nil
}

// targetForeignKeys reads the foreign keys of the current schema
func targetForeignKeys(db *gorm.DB) ([]foreignKeyRow, error) {
	var rows []foreignKeyRow
	err := db.Raw(
		`SELECT c.conname AS name,
			cl.relname AS child,
			a.attname AS child_column,
			pcl.relname AS parent,
			pa.attname AS parent_column,
			cardinality(c.conkey) AS columns
		FROM pg_constraint c
		JOIN pg_class cl ON cl.oid = c.conrelid
		JOIN pg_namespace n ON n.oid = cl.relnamespace
		JOIN pg_class pcl ON pcl.oid = c.confrelid
		JOIN pg_namespace pn ON pn.oid = pcl.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = c.conkey[1]
		JOIN pg_attribute pa ON pa.attrelid = c.confrelid AND pa.attnum = c.confkey[1]
		WHERE c.contype = 'f' AND n.nspname = current_schema() AND pn.nspname = current_schema()
		ORDER BY cl.relname, c.conname`,
	).Scan(&rows).Error
	return rows, err
}

// buildPlan reads the target catalog after the schema build and returns the
// tables to copy in foreign key order
func buildPlan(db *gorm.DB) ([]*table, error) {
	expected, err := expectedTables(db)
	if err != nil {
		return nil, err
	}
	present, err := targetTables(db)
	if err != nil {
		return nil, err
	}
	presentSet := map[string]bool{}
	for _, t := range present {
		presentSet[t] = true
	}
	expectedSet := map[string]bool{}
	for _, t := range expected {
		if err := checkIdentifier("table", t); err != nil {
			return nil, err
		}
		expectedSet[t] = true
		if !presentSet[t] {
			return nil, fmt.Errorf("%w: the schema build did not make table %s", ErrSchema, t)
		}
	}
	tables := map[string]*table{}
	seqTables := map[string]bool{}
	for _, t := range database.RowOrderTables() {
		seqTables[t] = true
	}
	for _, name := range expected {
		cols, err := targetColumns(db, name)
		if err != nil {
			return nil, err
		}
		t := &table{name: name, columns: cols}
		for _, c := range cols {
			if c.identity {
				if c.name != database.ROW_ORDER_COLUMN || !seqTables[name] {
					return nil, fmt.Errorf("%w: %s.%s is an identity column the copy does not know", ErrSchema, name, c.name)
				}
				t.seq = true
				continue
			}
			if c.name == database.ROW_ORDER_COLUMN && seqTables[name] {
				return nil, fmt.Errorf("%w: %s.%s is not an identity column", ErrSchema, name, c.name)
			}
			t.read = append(t.read, c)
		}
		if seqTables[name] && !t.seq {
			return nil, fmt.Errorf("%w: %s has no %s column", ErrSchema, name, database.ROW_ORDER_COLUMN)
		}
		tables[name] = t
	}
	fks, err := targetForeignKeys(db)
	if err != nil {
		return nil, err
	}
	for _, fk := range fks {
		for _, n := range []string{fk.Name, fk.Child, fk.ChildColumn, fk.Parent, fk.ParentColumn} {
			if err := checkIdentifier("foreign key part", n); err != nil {
				return nil, err
			}
		}
		child, ok := tables[fk.Child]
		if !ok {
			// a foreign key of a table that is not copied
			continue
		}
		if fk.Columns != 1 {
			return nil, fmt.Errorf("%w: foreign key %s of %s has %d columns, only single column keys are supported", ErrSchema, fk.Name, fk.Child, fk.Columns)
		}
		if fk.Parent == fk.Child {
			return nil, fmt.Errorf("%w: foreign key %s of %s points at its own table, which is not supported", ErrSchema, fk.Name, fk.Child)
		}
		if _, ok := tables[fk.Parent]; !ok {
			return nil, fmt.Errorf("%w: foreign key %s of %s points at %s, which is not copied", ErrSchema, fk.Name, fk.Child, fk.Parent)
		}
		child.fks = append(child.fks, foreignKey{
			name:         fk.Name,
			column:       fk.ChildColumn,
			parent:       fk.Parent,
			parentColumn: fk.ParentColumn,
		})
	}
	return sortTables(tables)
}

// sortTables orders the tables so every parent comes before its children
// (Kahn), level by level: first the tables without a parent, then the tables
// whose parents are all in the levels before, each level by name. A cycle is
// refused.
func sortTables(tables map[string]*table) ([]*table, error) {
	indegree := map[string]int{}
	children := map[string][]string{}
	for name, t := range tables {
		if _, ok := indegree[name]; !ok {
			indegree[name] = 0
		}
		parents := map[string]bool{}
		for _, fk := range t.fks {
			if parents[fk.parent] {
				continue
			}
			parents[fk.parent] = true
			indegree[name]++
			children[fk.parent] = append(children[fk.parent], name)
		}
	}
	var level []string
	for name, d := range indegree {
		if d == 0 {
			level = append(level, name)
		}
	}
	out := make([]*table, 0, len(tables))
	for len(level) > 0 {
		sort.Strings(level)
		var next []string
		for _, name := range level {
			out = append(out, tables[name])
			for _, c := range children[name] {
				indegree[c]--
				if indegree[c] == 0 {
					next = append(next, c)
				}
			}
		}
		level = next
	}
	if len(out) != len(tables) {
		var cycle []string
		for name, d := range indegree {
			if d > 0 {
				cycle = append(cycle, name)
			}
		}
		sort.Strings(cycle)
		return nil, fmt.Errorf("%w: the foreign keys of %s form a cycle", ErrSchema, strings.Join(cycle, ", "))
	}
	return out, nil
}

// extraTargetTables are the tables of the target that are not application
// tables and not postgres only tables
func extraTargetTables(db *gorm.DB, plan []*table) ([]string, error) {
	present, err := targetTables(db)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, t := range plan {
		known[t.name] = true
	}
	var extra []string
	for _, t := range present {
		if !known[t] && !isPostgresOnly(t) {
			extra = append(extra, t)
		}
	}
	return extra, nil
}
