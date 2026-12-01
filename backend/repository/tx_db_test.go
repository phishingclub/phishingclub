package repository

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The tests in this file run a batched write while another transaction holds
// a row of its first batch, the way a second writer does on postgres, where
// writers do not wait for each other as on sqlite. They are postgres only.

// waitForLockWaiters waits until n sessions of the test database wait for a
// lock
func waitForLockWaiters(t *testing.T, db *gorm.DB, n int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var waiting int
		if err := db.Raw(`SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting).Error; err != nil {
			t.Fatalf("lock waiters: %v", err)
		}
		if waiting >= n {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no %d sessions came to wait for a lock", n)
}

// whileHeld begins a transaction, runs hold in it, starts write, waits until
// write waits for the rows hold locked, commits and returns the error of
// write
func whileHeld(t *testing.T, db *gorm.DB, hold func(tx *gorm.DB) error, write func() error) error {
	t.Helper()
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatalf("begin: %v", tx.Error)
	}
	committed := false
	defer func() {
		if !committed {
			tx.Rollback()
		}
	}()
	if err := hold(tx); err != nil {
		t.Fatalf("hold: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- write() }()
	waitForLockWaiters(t, db, 1)
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit: %v", err)
	}
	committed = true
	select {
	case err := <-done:
		return err
	case <-time.After(60 * time.Second):
		t.Fatal("the write did not end")
		return nil
	}
}

// everySecond returns every second id of the rows of the table that match
// the column, in the order they are stored. Whatever order a batch finds the
// rows in, about half of a batch is among them.
func everySecond(t *testing.T, db *gorm.DB, table any, column string, value any) []uuid.UUID {
	t.Helper()
	var ids []uuid.UUID
	if err := db.Model(table).
		Where(clause.Eq{Column: clause.Column{Name: column}, Value: value}).
		Order("ctid").Pluck("id", &ids).Error; err != nil {
		t.Fatalf("ids: %v", err)
	}
	out := make([]uuid.UUID, 0, len(ids)/2)
	for i := 0; i < len(ids); i += 2 {
		out = append(out, ids[i])
	}
	return out
}

// txCounterRow is a row read and then written by the RunInTx tests
type txCounterRow struct {
	ID string `gorm:"primaryKey"`
	N  int
}

func (txCounterRow) TableName() string { return "tx_counter_rows" }

func newTxTestDB(t *testing.T) (*gorm.DB, string) {
	t.Helper()
	db := newProgramTestDB(t, testdb.AutoMigrate(&txCounterRow{}))
	id := uuid.NewString()
	if err := db.Create(&txCounterRow{ID: id}).Error; err != nil {
		t.Fatalf("row: %v", err)
	}
	return db, id
}

// readThenAdd reads the counter and writes it one higher, the read then
// write that loses an update without a lock on postgres
func readThenAdd(tx *gorm.DB, id string, lock bool) error {
	q := tx.Model(&txCounterRow{}).Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id})
	if lock {
		q = lockRowsForWrite(q)
	}
	var row txCounterRow
	if err := q.First(&row).Error; err != nil {
		return err
	}
	return tx.Model(&txCounterRow{}).
		Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).
		Update("n", row.N+1).Error
}

func counterValue(t *testing.T, db *gorm.DB, id string) int {
	t.Helper()
	var row txCounterRow
	if err := db.Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).First(&row).Error; err != nil {
		t.Fatalf("read: %v", err)
	}
	return row.N
}

// TestLockRowsForWriteSerializes runs many read then write transactions of
// one row at once: with the row lock none is lost. postgres only: on sqlite
// two deferred transactions that both read first end one with a busy error
// at the write, which is why sqlite code reads before its transaction.
func TestLockRowsForWriteSerializes(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db, id := newTxTestDB(t)
	const writers = 8
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- RunInTx(context.Background(), db, func(tx *gorm.DB) error {
				return readThenAdd(tx, id, true)
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	if got := counterValue(t, db, id); got != writers {
		t.Fatalf("counter %d, want %d", got, writers)
	}
}

// TestLockRowsForWriteSQLiteUnchanged checks that the lock adds nothing to
// the sqlite SQL
func TestLockRowsForWriteSQLiteUnchanged(t *testing.T) {
	db, id := newTxTestDB(t)
	stmt := lockRowsForWrite(db.Session(&gorm.Session{DryRun: true}).Model(&txCounterRow{})).
		Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).
		Find(&[]txCounterRow{}).Statement
	plain := db.Session(&gorm.Session{DryRun: true}).Model(&txCounterRow{}).
		Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).
		Find(&[]txCounterRow{}).Statement
	if testdb.IsPostgres() {
		want := plain.SQL.String() + " FOR NO KEY UPDATE"
		if stmt.SQL.String() != want {
			t.Fatalf("postgres SQL %q, want %q", stmt.SQL.String(), want)
		}
		return
	}
	if stmt.SQL.String() != plain.SQL.String() {
		t.Fatalf("sqlite SQL %q, want %q", stmt.SQL.String(), plain.SQL.String())
	}
	found, err := lockRowForWrite(db, &txCounterRow{}, id)
	if err != nil || !found {
		t.Fatalf("lockRowForWrite on sqlite: %v %v", found, err)
	}
}

// TestReadThenWriteLosesUpdateWithoutLock shows the lost update the row lock
// prevents: two transactions read the same value before either writes
func TestReadThenWriteLosesUpdateWithoutLock(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db, id := newTxTestDB(t)
	a := db.Begin()
	b := db.Begin()
	defer a.Rollback()
	defer b.Rollback()
	var ra, rb txCounterRow
	if err := a.Where("id = ?", id).First(&ra).Error; err != nil {
		t.Fatal(err)
	}
	if err := b.Where("id = ?", id).First(&rb).Error; err != nil {
		t.Fatal(err)
	}
	if err := a.Model(&txCounterRow{}).Where("id = ?", id).Update("n", ra.N+1).Error; err != nil {
		t.Fatal(err)
	}
	if err := a.Commit().Error; err != nil {
		t.Fatal(err)
	}
	if err := b.Model(&txCounterRow{}).Where("id = ?", id).Update("n", rb.N+1).Error; err != nil {
		t.Fatal(err)
	}
	if err := b.Commit().Error; err != nil {
		t.Fatal(err)
	}
	if got := counterValue(t, db, id); got != 1 {
		t.Fatalf("counter %d, the lost update did not happen", got)
	}
}

// TestRunInSerializableTxRetries runs two serializable read then write
// transactions that overlap: postgres ends one with a serialization failure
// and RunInTx runs it again, so both count
func TestRunInSerializableTxRetries(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db, id := newTxTestDB(t)
	var runs atomic.Int32
	readA := make(chan struct{})
	readB := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]error, 2)
	for i, pair := range [][2]chan struct{}{{readA, readB}, {readB, readA}} {
		wg.Add(1)
		go func(i int, mine, other chan struct{}) {
			defer wg.Done()
			first := true
			results[i] = RunInSerializableTx(context.Background(), db, func(tx *gorm.DB) error {
				runs.Add(1)
				var row txCounterRow
				if err := tx.Where("id = ?", id).First(&row).Error; err != nil {
					return err
				}
				if first {
					// both read before either writes, only on the first run
					first = false
					close(mine)
					<-other
				}
				return tx.Model(&txCounterRow{}).Where("id = ?", id).Update("n", row.N+1).Error
			})
		}(i, pair[0], pair[1])
	}
	wg.Wait()
	for _, err := range results {
		if err != nil {
			t.Fatalf("tx: %v", err)
		}
	}
	if got := counterValue(t, db, id); got != 2 {
		t.Fatalf("counter %d, want 2", got)
	}
	if runs.Load() < 3 {
		t.Fatalf("runs %d, a serialization failure was not retried", runs.Load())
	}
}

// TestRunInTxNestedNoRetry checks that RunInTx inside a transaction runs fn
// once in a savepoint and hands the error to the outer transaction
func TestRunInTxNestedNoRetry(t *testing.T) {
	db, id := newTxTestDB(t)
	var runs int
	boom := errors.New("boom")
	err := db.Transaction(func(tx *gorm.DB) error {
		inner := RunInTx(context.Background(), tx, func(tx *gorm.DB) error {
			runs++
			if err := readThenAdd(tx, id, true); err != nil {
				return err
			}
			return boom
		})
		if !errors.Is(inner, boom) {
			t.Fatalf("inner error %v", inner)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("outer: %v", err)
	}
	if runs != 1 {
		t.Fatalf("runs %d, want 1", runs)
	}
	if got := counterValue(t, db, id); got != 0 {
		t.Fatalf("counter %d, the savepoint was not rolled back", got)
	}
}

// TestRunInSerializableTxRefusedInTx checks a serializable transaction is
// refused inside another transaction, where it would run at the outer level
func TestRunInSerializableTxRefusedInTx(t *testing.T) {
	db, _ := newTxTestDB(t)
	ran := false
	err := db.Transaction(func(tx *gorm.DB) error {
		return RunInSerializableTx(context.Background(), tx, func(*gorm.DB) error {
			ran = true
			return nil
		})
	})
	if !errors.Is(err, ErrSerializableInTx) || ran {
		t.Fatalf("nested serializable: %v, ran %v", err, ran)
	}
}

// newWriteLockDB opens a test db with foreign keys on and the tables the lock
// tests use
func newWriteLockDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "locks.db") + "?_foreign_keys=ON&_busy_timeout=5000"
	db, err := testdb.OpenMigrated(t, dsn, testdb.Migration{Steps: []testdb.Step{
		testdb.AutoMigrate(
			&database.Company{},
			&database.Domain{},
			&database.AllowDeny{},
			&database.Asset{},
			&database.AssetAllowDeny{},
			&database.AssetHeader{},
			&database.Option{},
			&database.CampaignTemplate{},
			&database.Campaign{},
			&database.CampaignTemplatePool{},
			&database.CampaignLanguageRoute{},
			&database.Recipient{},
			&database.CampaignRecipient{},
			&database.Event{},
			&database.CampaignEvent{},
			&database.Program{},
			&database.CampaignStats{},
		),
	}})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := (database.CampaignRecipient{}).Migrate(db); err != nil {
		t.Fatalf("migrate campaign recipients: %v", err)
	}
	return db
}

func addAllowDeny(t *testing.T, db *gorm.DB) *uuid.UUID {
	t.Helper()
	id := ptrUUID()
	if err := db.Create(&database.AllowDeny{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "list " + id.String(), Allowed: true}).Error; err != nil {
		t.Fatalf("allow deny: %v", err)
	}
	return id
}

func sortedIDs(ids ...*uuid.UUID) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, id.String())
	}
	sort.Strings(out)
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
