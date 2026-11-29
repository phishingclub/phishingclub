package dbengine

import (
	"errors"
	"strings"
	"unicode"

	"gorm.io/gorm"
)

// EventInsertLockKey is the postgres advisory lock key that orders campaign
// event inserts against the event mark read. Every transaction that adds a
// campaign event takes it shared before the insert, see
// RegisterEventInsertLock. The reader of the event mark takes it exclusive in
// a short transaction of its own: while it holds it no insert is in flight,
// so every seq at or below the highest one it reads belongs to a committed
// row. A seq is given out when the row is inserted, not when it commits, so
// without the lock a reader could see seq 11 committed while seq 10 is still
// open, move its mark past 10 and never read that event.
const EventInsertLockKey int64 = 0x5048434c55420002

// eventInsertTable is the table whose inserts take EventInsertLockKey
const eventInsertTable = "campaign_events"

// eventInsertLockSQL takes the insert lock shared until the transaction ends
const eventInsertLockSQL = "SELECT pg_advisory_xact_lock_shared($1)"

// ErrEventInsertOutsideTransaction is returned for a campaign event insert
// that does not run in a transaction, which the insert lock needs
var ErrEventInsertOutsideTransaction = errors.New("a campaign event insert must run in a transaction")

// RegisterEventInsertLock makes every gorm create on the campaign events
// table of a postgres db take EventInsertLockKey shared in the transaction of
// the insert. gorm runs every create in a transaction, its own or the one it
// is called in, and the callback runs after that transaction is begun. The
// application adds campaign events only through gorm create; a raw INSERT
// would not take the lock, which TestNoRawEventInserts guards against.
//
// Rules that keep the lock cheap, since a waiting mark read makes every new
// event insert of the install wait behind it:
//   - insert campaign events only in a transaction of their own, never inside
//     a longer transaction, which would hold the shared lock until it ends
//   - read the mark only through the db of the process, never through a
//     repository bound to a transaction, where it would hold the exclusive
//     lock until that transaction ends
//   - lock rows of campaigns with FOR NO KEY UPDATE, not FOR UPDATE: the
//     foreign key check of an event insert takes KEY SHARE on its campaign,
//     which FOR UPDATE blocks while the insert holds the shared lock
//   - the one FOR UPDATE on a campaign row is the campaign delete
//     (repository Campaign.DeleteByID): it takes the lock as its first
//     statement, inserts no events, runs a few short statements after it and
//     bounds each lock wait with lock_timeout, so the hold stays short. Keep
//     it that way.
func RegisterEventInsertLock(db *gorm.DB) error {
	return db.Callback().Create().
		After("gorm:begin_transaction").
		Before("gorm:before_create").
		Register("phishingclub:event_insert_lock", lockEventInsert)
}

// isEventInsert tells whether a create writes to the campaign events table:
// by the schema of its model, or by its table text, which may name the table
// with a schema, in quotes or with an alias
func isEventInsert(stmt *gorm.Statement) bool {
	if stmt.Schema != nil && stmt.Schema.Table == eventInsertTable {
		return true
	}
	return bareTableName(stmt.Table) == eventInsertTable
}

// bareTableName returns the table of a gorm table text such as
// `campaign_events AS e` or `"public"."campaign_events"`, lowered
func bareTableName(table string) string {
	name := strings.TrimSpace(table)
	if i := strings.IndexFunc(name, unicode.IsSpace); i >= 0 {
		name = name[:i]
	}
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		name = name[i+1:]
	}
	return strings.ToLower(strings.Trim(name, "\"`"))
}

func lockEventInsert(tx *gorm.DB) {
	if tx.Error != nil || !isEventInsert(tx.Statement) {
		return
	}
	// an xact lock taken outside a transaction ends with its statement
	if _, ok := tx.Statement.ConnPool.(gorm.TxCommitter); !ok {
		_ = tx.AddError(ErrEventInsertOutsideTransaction)
		return
	}
	if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context, eventInsertLockSQL, EventInsertLockKey); err != nil {
		_ = tx.AddError(err)
	}
}
