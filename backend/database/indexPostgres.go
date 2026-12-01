package database

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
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

// PostgresOnlyTables are the tables only a postgres install has. They hold
// no application data, the sqlite to postgres copy leaves them out.
var PostgresOnlyTables = []string{SCHEMA_INDEX_VERSION_TABLE}

// ensureIndexPostgres is ensureIndex for postgres. An index whose recorded
// hash matches the ddl, and which is on the table and keys the ddl names,
// is kept, so a start does not rebuild it. A changed ddl, an index of the
// name without a record, or one on another table or other keys, is dropped
// and made again once.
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
	exists, matches, err := indexOnDefinition(db, idx.name, ddl)
	if err != nil {
		return err
	}

	var recorded []SchemaIndexVersion
	if err := db.Where(&SchemaIndexVersion{Name: idx.name}).Limit(1).Find(&recorded).Error; err != nil {
		return err
	}
	if exists && matches && len(recorded) == 1 && recorded[0].DDLSHA256 == want {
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

// indexShapeSQL reads the table, the unique flag, the predicate and the key
// columns or expressions of an index of the current schema
const indexShapeSQL = `SELECT t.relname, x.indisunique, x.indpred IS NOT NULL,
		array_to_string(ARRAY(
			SELECT pg_get_indexdef(x.indexrelid, k, true)
			FROM generate_series(1, x.indnkeyatts) AS k ORDER BY k
		), E'\n')
	FROM pg_class c
	JOIN pg_namespace n ON n.oid = c.relnamespace
	JOIN pg_index x ON x.indexrelid = c.oid
	JOIN pg_class t ON t.oid = x.indrelid
	WHERE c.relkind = 'i' AND c.relname = $1 AND n.nspname = current_schema()`

// indexShape is what an index is on, as a ddl names it
type indexShape struct {
	table   string
	unique  bool
	partial bool
	keys    []string
}

// plainColumn matches a key that is a column name, not an expression
var plainColumn = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// parseIndexDDL reads the shape of a CREATE INDEX statement of an
// indexDefinition: CREATE [UNIQUE] INDEX name ON table (keys) [WHERE ...]
func parseIndexDDL(ddl string) (indexShape, bool) {
	f := strings.Fields(ddl)
	text := strings.Join(f, " ")
	shape := indexShape{unique: strings.HasPrefix(text, "CREATE UNIQUE INDEX ")}
	_, rest, ok := strings.Cut(text, " ON ")
	if !ok {
		return shape, false
	}
	open := strings.Index(rest, "(")
	if open < 1 {
		return shape, false
	}
	shape.table = strings.TrimSpace(rest[:open])
	depth := 0
	start := open + 1
	end := -1
	for i := open; i < len(rest) && end < 0; i++ {
		switch rest[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				end = i
			}
		case ',':
			if depth == 1 {
				shape.keys = append(shape.keys, strings.TrimSpace(rest[start:i]))
				start = i + 1
			}
		}
	}
	if end < 0 || !plainColumn.MatchString(shape.table) {
		return shape, false
	}
	shape.keys = append(shape.keys, strings.TrimSpace(rest[start:end]))
	tail := strings.TrimSpace(rest[end+1:])
	shape.partial = strings.HasPrefix(tail, "WHERE ")
	if tail != "" && !shape.partial {
		return shape, false
	}
	return shape, true
}

// indexOnDefinition reports whether an index of the name exists in the
// current schema, and whether it is on the table, with the unique flag, the
// predicate and the keys the ddl names. A key that is a column must be that
// column, a key that is an expression must be an expression; the predicate
// and the expressions themselves are covered by the recorded ddl hash. A ddl
// this can not read counts as matching, as before.
func indexOnDefinition(db *gorm.DB, name, ddl string) (exists bool, matches bool, err error) {
	sqlDB, err := db.DB()
	if err != nil {
		return false, false, err
	}
	var got indexShape
	var keys string
	err = sqlDB.QueryRow(indexShapeSQL, name).Scan(&got.table, &got.unique, &got.partial, &keys)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	want, ok := parseIndexDDL(ddl)
	if !ok {
		return true, true, nil
	}
	got.keys = strings.Split(keys, "\n")
	if got.table != want.table || got.unique != want.unique || got.partial != want.partial || len(got.keys) != len(want.keys) {
		return true, false, nil
	}
	for i, k := range want.keys {
		if plainColumn.MatchString(k) {
			if got.keys[i] != k {
				return true, false, nil
			}
		} else if plainColumn.MatchString(got.keys[i]) {
			return true, false, nil
		}
	}
	return true, true, nil
}
