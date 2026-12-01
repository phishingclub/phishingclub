package dbengine_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/phishingclub/phishingclub/database/dbengine"
	"github.com/phishingclub/phishingclub/testdb"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// widenLockRow is a table with varchar columns the upgrade changes to text
type widenLockRow struct {
	ID    uint   `gorm:"primaryKey"`
	Name  string `gorm:"not null;type:varchar(64)"`
	State string `gorm:"not null;default:'';type:varchar(16)"`
	// a field gorm does not migrate keeps its column as it is
	Skipped string `gorm:"type:varchar(8);-:migration"`
}

func (widenLockRow) TableName() string { return "widen_lock_rows" }

// columnType returns the data type of a column of widen_lock_rows
func columnType(t *testing.T, db *gorm.DB, column string) string {
	t.Helper()
	var typ string
	if err := db.Raw(`SELECT data_type::text FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = ? AND column_name = ?`,
		"widen_lock_rows", column).Scan(&typ).Error; err != nil {
		t.Fatal(err)
	}
	return typ
}

// TestWidenLockTimeout checks the change of varchar columns to text gives
// up with a clear error when another session holds a lock on the table,
// works once the lock is gone, leaves a field gorm does not migrate alone
// and leaves the lock_timeout of a surrounding transaction as it was.
func TestWidenLockTimeout(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	dsn := testdb.NewPostgresDatabase(t, true)

	// the old schema, made by the gorm postgres dialector without the change
	old, err := gorm.Open(postgres.New(postgres.Config{DSN: dsn}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	oldSQL, err := old.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = oldSQL.Close() })
	if err := old.AutoMigrate(&widenLockRow{}); err != nil {
		t.Fatal(err)
	}
	if err := old.Exec("ALTER TABLE ? ADD COLUMN ? varchar(8)",
		clause.Table{Name: "widen_lock_rows"}, clause.Column{Name: "skipped"}).Error; err != nil {
		t.Fatal(err)
	}

	// another session holds a lock on the table
	holder := old.Begin()
	if err := holder.Exec("LOCK TABLE ? IN ACCESS SHARE MODE", clause.Table{Name: "widen_lock_rows"}).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Rollback() })

	db, err := testdb.OpenPostgresDSN(t, dsn)
	if err != nil {
		t.Fatal(err)
	}
	restore := dbengine.SetWidenLockTimeout("300ms")
	defer restore()

	start := time.Now()
	err = db.AutoMigrate(&widenLockRow{})
	if !errors.Is(err, dbengine.ErrWidenLocked) {
		t.Fatalf("migrate while locked: %v, want ErrWidenLocked", err)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("migrate waited %s for the lock", took)
	}
	if !strings.Contains(err.Error(), `"widen_lock_rows"`) || !strings.Contains(err.Error(), "another session holds a lock") {
		t.Fatalf("error does not name the table and the lock: %v", err)
	}
	if got := columnType(t, old, "name"); got != "character varying" {
		t.Fatalf("name is %q after the failed change", got)
	}

	// the lock is gone: the change runs, inside a transaction of the caller,
	// whose lock_timeout stays as it was
	if err := holder.Rollback().Error; err != nil {
		t.Fatal(err)
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL lock_timeout = '7s'").Error; err != nil {
			return err
		}
		if err := tx.AutoMigrate(&widenLockRow{}); err != nil {
			return err
		}
		var timeout string
		if err := tx.Raw("SELECT current_setting('lock_timeout')").Scan(&timeout).Error; err != nil {
			return err
		}
		if timeout != "7s" {
			t.Errorf("lock_timeout of the caller transaction is %q after the change, want 7s", timeout)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for column, want := range map[string]string{"name": "text", "state": "text", "skipped": "character varying"} {
		if got := columnType(t, db, column); got != want {
			t.Errorf("%s is %q, want %q", column, got, want)
		}
	}
}
