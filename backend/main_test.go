package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/phishingclub/phishingclub/config"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
)

// TestAcquireLockForRun checks which one shot commands run while a server
// holds the instance lock: recovery runs next to it, a named migration and a
// second server are refused
func TestAcquireLockForRun(t *testing.T) {
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "lock.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	server, mode, err := acquireLockForRun(db, false, "")
	if err != nil || mode != lockHeld {
		t.Fatalf("server: %v %v", mode, err)
	}
	defer func() { _ = server.Release() }()
	if !testdb.IsPostgres() {
		// sqlite has no lock, every command runs as before
		for _, c := range []struct {
			recovery  bool
			migration string
		}{{false, ""}, {true, ""}, {false, "lowercase-recipient-emails"}} {
			if _, mode, err := acquireLockForRun(db, c.recovery, c.migration); err != nil || mode != lockHeld {
				t.Fatalf("sqlite %+v: %v %v", c, mode, err)
			}
		}
		return
	}
	// another connection of the pool is another session, like another process
	if _, _, err := acquireLockForRun(db, false, ""); !errors.Is(err, database.ErrOtherInstanceRunning) {
		t.Fatalf("second server: want ErrOtherInstanceRunning, got %v", err)
	}
	lock, mode, err := acquireLockForRun(db, true, "")
	if err != nil || mode != lockNextToServer || lock != nil {
		t.Fatalf("recovery: %v %v %v", lock, mode, err)
	}
	_, _, err = acquireLockForRun(db, false, "lowercase-recipient-emails")
	if !errors.Is(err, database.ErrOtherInstanceRunning) || !strings.Contains(err.Error(), "stop the server first") {
		t.Fatalf("migration: %v", err)
	}
	// with the server stopped, recovery and the migration take the lock
	if err := server.Release(); err != nil {
		t.Fatal(err)
	}
	for _, migration := range []string{"", "lowercase-recipient-emails"} {
		lock, mode, err := acquireLockForRun(db, migration == "", migration)
		if err != nil || mode != lockHeld {
			t.Fatalf("stopped server %q: %v %v", migration, mode, err)
		}
		if err := lock.Release(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestClearDatabaseSecretsFromEnv(t *testing.T) {
	t.Setenv(config.EnvDatabaseDSN, "")
	t.Setenv(config.EnvDatabasePasswordFile, "")
	conf := config.NewProductionDefaultConfig()
	t.Setenv("PGPASSWORD", "pw")
	// sqlite leaves the environment as it is
	clearDatabaseSecretsFromEnv(conf)
	if os.Getenv("PGPASSWORD") != "pw" {
		t.Fatal("sqlite cleared the environment")
	}
	conf.SetDatabaseEngine(config.DatabaseEnginePostgres)
	t.Setenv(config.EnvDatabaseDSN, "postgres://pc:pw@db/pc")
	clearDatabaseSecretsFromEnv(conf)
	for _, key := range []string{"PGPASSWORD", config.EnvDatabaseDSN} {
		if _, set := os.LookupEnv(key); set {
			t.Fatalf("%s still set", key)
		}
	}
}
