package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// txTries is how often RunInTx runs a postgres transaction that failed only
// because another writer held the data
const txTries = 5

// txRetryWait is the wait before a transaction runs again, times the try
const txRetryWait = 20 * time.Millisecond

// RunInTx runs fn in one transaction. On postgres a transaction that ends
// with a serialization failure, a deadlock or a lock wait timeout (see
// IsRetryable) is rolled back and fn runs again from its start, up to txTries
// times, so fn must do nothing outside the database that it can not repeat,
// and must set every variable it writes outside itself (counters, slices,
// maps, results) again at its start, or values of a try that ran before stay
// in them. On sqlite the one writer already orders transactions; fn runs
// once, as a plain Transaction would. Called on a db that is already a
// transaction it runs fn in a savepoint and never repeats it, the outer
// transaction owns the retry. A lock_timeout that fn sets itself can make a
// call wait up to txTries times that timeout.
func RunInTx(ctx context.Context, db *gorm.DB, fn func(tx *gorm.DB) error) error {
	return runInTx(ctx, db, nil, fn)
}

// RunInSerializableTx is RunInTx with the postgres isolation level
// SERIALIZABLE, for a transaction whose reads decide what it writes over more
// than one row and that no single row lock covers. postgres ends one of two
// such transactions that overlap with a serialization failure, which is run
// again. sqlite transactions are already serial, the level is not set there.
// A savepoint has no isolation level of its own, so called on a db that is
// already a transaction it returns ErrSerializableInTx on both engines and
// runs nothing.
func RunInSerializableTx(ctx context.Context, db *gorm.DB, fn func(tx *gorm.DB) error) error {
	return runInTx(ctx, db, &sql.TxOptions{Isolation: sql.LevelSerializable}, fn)
}

// ErrSerializableInTx is returned by RunInSerializableTx called inside a
// transaction, where fn would run at the level of the outer transaction
var ErrSerializableInTx = errors.New("a serializable transaction can not run inside another transaction")

func runInTx(ctx context.Context, db *gorm.DB, opts *sql.TxOptions, fn func(tx *gorm.DB) error) error {
	db = db.WithContext(ctx)
	if opts != nil && inTransaction(db) {
		return ErrSerializableInTx
	}
	if !dialectOf(db).IsPostgres() || inTransaction(db) {
		return db.Transaction(fn)
	}
	for try := 1; ; try++ {
		err := db.Transaction(fn, opts)
		if err == nil || try >= txTries || !IsRetryable(err) || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Duration(try) * txRetryWait):
		}
	}
}

// inTransaction reports whether db runs its statements in a transaction
func inTransaction(db *gorm.DB) bool {
	_, ok := db.Statement.ConnPool.(gorm.TxCommitter)
	return ok
}

// lockingNoKeyUpdate is the postgres row lock for a row that is written
// later in the transaction without changing its key. It does not block the
// KEY SHARE lock a foreign key check takes, so an event insert of a campaign
// does not wait for it (see dbengine.RegisterEventInsertLock).
const lockingNoKeyUpdate = "NO KEY UPDATE"

// lockRowsForWrite makes a postgres SELECT lock the rows it reads FOR NO KEY
// UPDATE until the transaction ends, so a read that decides a later write of
// the same rows sees the latest committed version and no other writer changes
// them before the commit. sqlite has no row locks and its one writer already
// orders transactions; the query is returned as it is, so the sqlite SQL does
// not change.
func lockRowsForWrite(db *gorm.DB) *gorm.DB {
	if !dialectOf(db).IsPostgres() {
		return db
	}
	return db.Clauses(clause.Locking{Strength: lockingNoKeyUpdate})
}

// lockRowForWrite locks the row of model with the id FOR NO KEY UPDATE on
// postgres inside tx and returns whether the row exists. It runs a statement
// on postgres only; on sqlite it does nothing and reports true, the one
// writer already orders transactions. It is the first statement of a
// transaction that reads a parent row's children and then writes them, so
// two such transactions of the same parent run one after the other.
func lockRowForWrite(tx *gorm.DB, model any, id any) (bool, error) {
	return lockRow(tx, model, id, lockingNoKeyUpdate)
}

// lockRowForDelete is lockRowForWrite for a transaction that deletes the row
// at its end. FOR UPDATE also makes a foreign key check of a new child row
// wait, so no child is added between the delete of the children and the
// delete of the row. The transaction must be short and insert no rows that
// reference the row.
func lockRowForDelete(tx *gorm.DB, model any, id any) (bool, error) {
	return lockRow(tx, model, id, clause.LockingStrengthUpdate)
}

func lockRow(tx *gorm.DB, model any, id any, strength string) (bool, error) {
	if !dialectOf(tx).IsPostgres() {
		return true, nil
	}
	var ids []string
	err := tx.Model(model).
		Clauses(clause.Locking{Strength: strength}).
		Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).
		Pluck("id", &ids).Error
	if err != nil {
		return false, err
	}
	return len(ids) > 0, nil
}
