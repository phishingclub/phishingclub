package dbengine

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// varcharType matches a declared `type:varchar(n)`
var varcharType = regexp.MustCompile(`(?i)^varchar\(\d+\)$`)

// textType is the type a varchar field gets on postgres
const textType schema.DataType = "text"

// widenLockTimeout is how long the change of a table to text waits for a
// lock another session holds before the start fails. Tests set it shorter.
var widenLockTimeout = "30s"

// lockNotAvailable is the postgres error code of a lock_timeout
const lockNotAvailable = "55P03"

// ErrWidenLocked is returned when the change of varchar columns to text
// waited widenLockTimeout for a lock another session holds on the table
var ErrWidenLocked = errors.New("another session holds a lock on the table")

// widenMigrator is the gorm postgres migrator with one change: a field
// declared varchar(n) that is not part of the primary key is created and
// migrated as text. Postgres counts the length of a varchar in characters
// and refuses a longer value, while the application checks lengths in bytes
// before the write and sqlite ignores the length. Values such as provider
// tokens can be longer than the declared length. The existing varchar
// columns of a table are changed to text once, in one ALTER TABLE, see
// alterToText. After that the types are the same and gorm leaves the column
// alone. A primary key keeps its type, as gorm never migrates the type of a
// primary key column, so a new and an upgraded database get the same
// columns. sqlite keeps the declared type.
type widenMigrator struct {
	postgres.Migrator
}

// AutoMigrate marks the varchar fields of the values as text, changes the
// existing varchar columns of those fields to text, then migrates
func (m widenMigrator) AutoMigrate(values ...any) error {
	m.widen(values)
	for _, v := range values {
		if _, ok := v.(string); ok {
			continue
		}
		if err := m.alterToText(v); err != nil {
			return err
		}
	}
	return m.Migrator.AutoMigrate(values...)
}

// CreateTable marks the varchar fields of the values as text, then creates
// the tables
func (m widenMigrator) CreateTable(values ...any) error {
	m.widen(values)
	return m.Migrator.CreateTable(values...)
}

// alterToText changes every live varchar column of a field marked text to
// text, all columns of the table in one statement:
//
//	ALTER TABLE "t" ALTER COLUMN "a" TYPE text, ALTER COLUMN "b" TYPE text
//
// Only the type changes; nullability and defaults stay as they are. varchar
// and text are stored the same way, so postgres does not rewrite the table
// or a plain index. It builds a partial or expression index again when the
// index names a changed column, and in one statement it builds each such
// index once, also when it names more than one of the columns.
//
// gorm alone does not change these columns: its compare finds the other
// type, but then lets the default value compare decide, so a column with a
// default that did not change would keep its old type. And the gorm postgres
// AlterColumn also sets NOT NULL and the default, which fails to start on a
// nullable column that holds a NULL.
//
// The statement runs in a transaction with a lock_timeout, so the start
// fails with ErrWidenLocked instead of waiting without end while another
// session, such as an open transaction in a database tool or a running
// pg_dump, holds a lock on the table. The SQL is built from constant text by
// the gorm clause builders; the table and column names come from the parsed
// entity and are quoted by gorm.
func (m widenMigrator) alterToText(value any) error {
	if !m.HasTable(value) {
		return nil
	}
	live, err := m.ColumnTypes(value)
	if err != nil {
		return err
	}
	varchar := map[string]bool{}
	for _, c := range live {
		if isVarchar(c) {
			varchar[c.Name()] = true
		}
	}
	return m.RunWithValue(value, func(stmt *gorm.Statement) error {
		if stmt.Schema == nil {
			return nil
		}
		var changes []clause.Expression
		for _, dbName := range stmt.Schema.DBNames {
			f := stmt.Schema.FieldsByDBName[dbName]
			if f == nil || f.PrimaryKey || f.IgnoreMigration || f.DataType != textType || !varchar[dbName] {
				continue
			}
			changes = append(changes, clause.Expr{
				SQL:  "ALTER COLUMN ? TYPE text",
				Vars: []any{clause.Column{Name: dbName}},
			})
		}
		if len(changes) == 0 {
			return nil
		}
		err := m.DB.Session(&gorm.Session{NewDB: true}).Transaction(func(tx *gorm.DB) error {
			// lock_timeout is set for this transaction only; the value before
			// is set again at the end in case the caller runs in a transaction
			var before string
			if err := tx.Raw("SELECT current_setting('lock_timeout')").Scan(&before).Error; err != nil {
				return err
			}
			if err := tx.Exec("SELECT set_config('lock_timeout', ?, true)", widenLockTimeout).Error; err != nil {
				return err
			}
			if err := tx.Exec("ALTER TABLE ? ?", m.CurrentTable(stmt), clause.CommaExpression{Exprs: changes}).Error; err != nil {
				return err
			}
			return tx.Exec("SELECT set_config('lock_timeout', ?, true)", before).Error
		})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == lockNotAvailable {
			return fmt.Errorf(
				"table %q: %w, its varchar columns were not changed to text after waiting %s; "+
					"end that session (for example an open transaction in a database tool or a running pg_dump) and start again: %v",
				stmt.Table, ErrWidenLocked, widenLockTimeout, err,
			)
		}
		if err != nil {
			return fmt.Errorf("change of the varchar columns of table %q to text: %w", stmt.Table, err)
		}
		return nil
	})
}

// isVarchar reports whether the live column is a varchar
func isVarchar(c gorm.ColumnType) bool {
	name := strings.ToLower(c.DatabaseTypeName())
	return name == "varchar" || name == "character varying"
}

// widen sets the type of each varchar field that is not a primary key to
// text in the parsed schema of each value. gorm keeps parsed schemas per
// database handle, so every later migrator call on this handle, the column
// compare of AutoMigrate included, sees text. A value that does not parse is
// left to the migrator, which reports the error.
func (m widenMigrator) widen(values []any) {
	for _, v := range values {
		if _, ok := v.(string); ok {
			continue
		}
		stmt := &gorm.Statement{DB: m.DB}
		if err := stmt.ParseWithSpecialTableName(v, m.DB.Statement.Table); err != nil || stmt.Schema == nil {
			continue
		}
		for _, f := range stmt.Schema.Fields {
			if f.PrimaryKey || f.DataType == textType || !varcharType.MatchString(string(f.DataType)) {
				continue
			}
			f.DataType = textType
		}
	}
}
