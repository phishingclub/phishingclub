package database

import "gorm.io/gorm"

const (
	// dialectSQLite is the gorm dialector name of sqlite
	dialectSQLite = "sqlite"
	// dialectPostgres is the gorm dialector name of postgres
	dialectPostgres = "postgres"
)

// IsSQLite is true when the connection is sqlite
func IsSQLite(db *gorm.DB) bool {
	return db.Dialector.Name() == dialectSQLite
}

// IsPostgres is true when the connection is postgres
func IsPostgres(db *gorm.DB) bool {
	return db.Dialector.Name() == dialectPostgres
}
