package database

import (
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/phishingclub/phishingclub/config"
	"github.com/phishingclub/phishingclub/file"
	"github.com/phishingclub/phishingclub/testdb"
	"gorm.io/gorm"
)

// TestPostgresFromConfig opens postgres the way the app does and checks the
// pool settings and that driver errors are translated
func TestPostgresFromConfig(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	t.Setenv(config.EnvDatabaseDSN, "")
	dsn := testdb.NewPostgresDatabase(t, true)
	conf, err := config.NewConfig(
		"", "localhost", false, "", "",
		"127.0.0.1:0", "127.0.0.1:0", "127.0.0.1:0",
		config.Database{Engine: config.DatabaseEnginePostgres, DSN: dsn, MaxOpenConns: 7, ConnMaxLifetime: "5m"},
		&file.FileWriter{}, "", "", config.IPSecurityConfig{},
	)
	if err != nil {
		t.Fatal(err)
	}
	db, err := FromConfig(*conf)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	if !IsPostgres(db) || IsSQLite(db) {
		t.Fatalf("dialect %s", db.Dialector.Name())
	}
	if got := sqlDB.Stats().MaxOpenConnections; got != 7 {
		t.Fatalf("max open %d, want 7", got)
	}
	type row struct {
		ID   int    `gorm:"primaryKey"`
		Name string `gorm:"uniqueIndex"`
	}
	if err := db.AutoMigrate(&row{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&row{ID: 1, Name: "a"}).Error; err != nil {
		t.Fatal(err)
	}
	err = db.Create(&row{ID: 2, Name: "a"}).Error
	if !errors.Is(err, gorm.ErrDuplicatedKey) {
		t.Fatalf("want gorm.ErrDuplicatedKey, got %v", err)
	}
}

// TestPostgresConnectErrorHidesPassword checks a failed connect does not show
// the password
func TestPostgresConnectErrorHidesPassword(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	t.Setenv(config.EnvDatabaseDSN, "")
	u, err := url.Parse(os.Getenv(testdb.EnvPostgresDSN))
	if err != nil || u.User == nil {
		t.Fatalf("admin DSN must be a URL with a user")
	}
	u.User = url.UserPassword(u.User.Username(), "wrong-s3cret")
	dsn := u.String()
	conf, err := config.NewConfig(
		"", "localhost", false, "", "",
		"127.0.0.1:0", "127.0.0.1:0", "127.0.0.1:0",
		config.Database{Engine: config.DatabaseEnginePostgres, DSN: dsn},
		&file.FileWriter{}, "", "", config.IPSecurityConfig{},
	)
	if err != nil {
		t.Fatal(err)
	}
	_, err = FromConfig(*conf)
	if err == nil {
		t.Fatal("want an error for a wrong password")
	}
	if strings.Contains(err.Error(), "wrong-s3cret") {
		t.Fatalf("error shows the password: %v", err)
	}
}
