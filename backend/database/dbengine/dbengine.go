// Package dbengine holds the database engine the process runs on and opens
// the postgres dialector. It imports no package of the application, so the
// database package, the repositories and the test helper can all use it.
//
// Code without a *gorm.DB at hand asks IsPostgres for the engine set here.
// The process opens one database, so the engine is set once when it opens:
// by database.FromConfig in the application and by testdb.Open in the
// tests, which pick one engine per test process. A second engine in the
// same process is refused, as that code would answer for the wrong one.
// Before it is set the engine is sqlite. SQL quoting never uses it: gorm
// quotes with the dialector of the statement.
package dbengine

import (
	"errors"
	"sync"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	nameSQLite   = "sqlite"
	namePostgres = "postgres"
)

// ErrOtherEngine is returned when the process opens a database of another
// engine than the one it opened first
var ErrOtherEngine = errors.New("the process already uses a database of another engine")

// ErrUnknownEngine is returned for a dialector that is neither sqlite nor
// postgres
var ErrUnknownEngine = errors.New("unknown database engine")

var (
	activeMu sync.RWMutex
	// active is the engine name of the database the process opened, empty
	// before one is opened. Only the name is kept, never the dialector of
	// the open database, which holds its connection pool.
	active string
)

// SetActive records the engine of the database the process opened. The same
// engine again is fine, another engine is refused with ErrOtherEngine.
func SetActive(d gorm.Dialector) error {
	if d == nil {
		return nil
	}
	name := d.Name()
	if name != nameSQLite && name != namePostgres {
		return ErrUnknownEngine
	}
	activeMu.Lock()
	defer activeMu.Unlock()
	if active != "" && active != name {
		return ErrOtherEngine
	}
	active = name
	return nil
}

// Active returns a dialector of the engine the process opened, sqlite when
// none was opened. It has no connection and is only for quoting.
func Active() gorm.Dialector {
	if IsPostgres() {
		return postgres.Dialector{Config: &postgres.Config{}}
	}
	return sqlite.Dialector{}
}

// IsPostgres is true when the process opened a postgres database
func IsPostgres() bool {
	activeMu.RLock()
	defer activeMu.RUnlock()
	return active == namePostgres
}

// NewPostgres returns the postgres dialector the application uses. It is
// the gorm postgres dialector with one change: a driver error that gorm
// translates, such as a unique violation into gorm.ErrDuplicatedKey, keeps
// the driver error, so the constraint name stays readable with errors.As.
func NewPostgres(config postgres.Config) gorm.Dialector {
	inner, ok := postgres.New(config).(*postgres.Dialector)
	if !ok {
		return postgres.New(config)
	}
	return translatingDialector{Dialector: inner}
}

// translatingDialector is the postgres dialector with a translation that
// keeps the driver error, see NewPostgres. It also cleans every bound text
// value, see BindVarTo, and migrates varchar columns as text, see Migrator.
type translatingDialector struct {
	*postgres.Dialector
}

// BindVarTo writes the placeholder of the value gorm just added to the
// statement. Before that the value is cleaned with CleanValue, as postgres
// refuses a NUL and invalid UTF-8 in text that sqlite stores. gorm adds every
// bound value of every statement through here, writes, WHERE values, IN
// lists and raw SQL alike, so a lookup cleans its value the same way the
// write did. Only the bound copy in the statement is changed, never the
// memory of the caller.
func (d translatingDialector) BindVarTo(writer clause.Writer, stmt *gorm.Statement, v any) {
	if n := len(stmt.Vars); n > 0 {
		if cleaned, changed := CleanValue(v); changed && sameVar(stmt.Vars[n-1], v) {
			stmt.Vars[n-1] = cleaned
		}
	}
	d.Dialector.BindVarTo(writer, stmt, v)
}

// Migrator returns the postgres migrator that creates and migrates varchar
// columns as text, see widenMigrator. The inner migrator keeps the gorm
// postgres dialector value, which its column type probe needs.
func (d translatingDialector) Migrator(db *gorm.DB) gorm.Migrator {
	inner, ok := d.Dialector.Migrator(db).(postgres.Migrator)
	if !ok {
		return d.Dialector.Migrator(db)
	}
	return widenMigrator{Migrator: inner}
}

// Translate maps a driver error onto the gorm error of the same kind and
// keeps the driver error beside it
func (d translatingDialector) Translate(err error) error {
	translated := d.Dialector.Translate(err)
	if translated == err {
		return err
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return translated
	}
	return &TranslatedError{Kind: translated, Cause: err}
}

// TranslatedError is a driver error together with the gorm error it maps to.
// errors.Is matches the gorm error, errors.As finds the driver error. The
// message is the driver message.
type TranslatedError struct {
	Kind  error
	Cause error
}

func (e *TranslatedError) Error() string {
	return e.Cause.Error()
}

// Unwrap returns the gorm error and the driver error
func (e *TranslatedError) Unwrap() []error {
	return []error{e.Kind, e.Cause}
}
