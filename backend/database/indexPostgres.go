package database

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// SCHEMA_INDEX_VERSION_TABLE is the postgres only table that records the ddl
// of every index made by ensureIndex
const SCHEMA_INDEX_VERSION_TABLE = "schema_index_versions"

// SchemaIndexVersion is the hash of the ddl an index was made from. postgres
// stores an index definition in its own rewritten form, which can not be
// compared to the ddl, so the hash is kept here and compared instead.
// sqlite compares the stored ddl and has no such table.
type SchemaIndexVersion struct {
	Name      string    `gorm:"primaryKey;type:varchar(128)"`
	DDLSHA256 string    `gorm:"column:ddl_sha256;not null;type:varchar(64)"`
	UpdatedAt time.Time `gorm:"not null"`
}

func (SchemaIndexVersion) TableName() string {
	return SCHEMA_INDEX_VERSION_TABLE
}

// ensureIndexPostgres is ensureIndex for postgres. An index whose recorded
// hash matches the ddl is kept, so a start does not rebuild it. A changed ddl,
// or an index of the name without a record, is dropped and made again once.
// The single instance lock taken at startup keeps two instances from doing
// this at the same time.
func ensureIndexPostgres(db *gorm.DB, idx indexDefinition) error {
	ddl := idx.createFor(db)
	sum := sha256.Sum256([]byte(normalizeSQL(ddl)))
	want := hex.EncodeToString(sum[:])

	if !db.Migrator().HasTable(&SchemaIndexVersion{}) {
		if err := db.Migrator().AutoMigrate(&SchemaIndexVersion{}); err != nil {
			return err
		}
	}
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	var found int
	err = sqlDB.QueryRow(
		`SELECT 1
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind = 'i' AND c.relname = $1 AND n.nspname = current_schema()`,
		idx.name,
	).Scan(&found)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	exists := err == nil

	var recorded []SchemaIndexVersion
	if err := db.Where(&SchemaIndexVersion{Name: idx.name}).Limit(1).Find(&recorded).Error; err != nil {
		return err
	}
	if exists && len(recorded) == 1 && recorded[0].DDLSHA256 == want {
		return nil
	}
	// postgres ddl is transactional, so the index and its record change together
	return db.Transaction(func(tx *gorm.DB) error {
		if exists {
			if err := tx.Exec(idx.drop).Error; err != nil {
				return err
			}
		}
		if err := tx.Exec(ddl).Error; err != nil {
			return err
		}
		return tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "name"}},
			DoUpdates: clause.AssignmentColumns([]string{"ddl_sha256", "updated_at"}),
		}).Create(&SchemaIndexVersion{
			Name:      idx.name,
			DDLSHA256: want,
			UpdatedAt: time.Now().UTC(),
		}).Error
	})
}
