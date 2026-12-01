package repository

import (
	"context"
	"testing"

	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
	"gorm.io/gorm"
)

// TestInstallOptionLocked runs two install checks at once: the second waits
// for the first to commit and then reads installed
func TestInstallOptionLocked(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newWriteLockDB(t)
	ctx := context.Background()
	key := "is_installed"
	if err := db.Create(&database.Option{ID: ptrUUID(), Key: key, Value: "false"}).Error; err != nil {
		t.Fatalf("option: %v", err)
	}
	var seen string
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		opt, err := (&Option{DB: tx}).GetByKeyForUpdate(ctx, key)
		if err != nil {
			return err
		}
		if opt.Value.String() != "false" {
			t.Fatalf("first read %q", opt.Value.String())
		}
		return tx.Model(&database.Option{}).Where("key = ?", key).Update("value", "true").Error
	}, func() error {
		return db.Transaction(func(tx *gorm.DB) error {
			opt, err := (&Option{DB: tx}).GetByKeyForUpdate(ctx, key)
			if err != nil {
				return err
			}
			seen = opt.Value.String()
			return nil
		})
	})
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if seen != "true" {
		t.Fatalf("second install read %q, want true", seen)
	}
}
