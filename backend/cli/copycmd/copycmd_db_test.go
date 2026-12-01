package copycmd

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/phishingclub/phishingclub/config"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
)

// adminDB opens the admin connection of the postgres tests
func adminDB(t *testing.T) *sql.DB {
	t.Helper()
	admin, err := sql.Open("pgx", os.Getenv(testdb.EnvPostgresDSN))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	return admin
}

// randomHex returns n random bytes as hex
func randomHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// TestCopyCommand runs the whole command against a target whose role has a
// password: the copy is committed, the startup migration runs, and the
// password is in no line of the output and in no error, also for a wrong
// password. A second run is refused as the target is no longer empty.
func TestCopyCommand(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	admin := adminDB(t)
	role := "pctest_role_" + randomHex(t, 6)
	password := "pw" + randomHex(t, 12)
	// test only: the role name and password are the random ones made here
	if _, err := admin.Exec("CREATE ROLE " + role + " LOGIN PASSWORD '" + password + "'"); err != nil {
		t.Fatal(err)
	}
	// dropped after the database, cleanups run last added first
	t.Cleanup(func() { _, _ = admin.Exec("DROP ROLE IF EXISTS " + role) })
	adminDSN := testdb.NewPostgresDatabase(t, true)
	u, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	dbName := strings.TrimPrefix(u.Path, "/")
	if _, err := admin.Exec("ALTER DATABASE " + dbName + " OWNER TO " + role); err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, password)
	roleDSN := u.String()

	dir := t.TempDir()
	srcPath := filepath.Join(dir, "db.sqlite3")
	copySource(t, srcPath)
	srcConf := filepath.Join(dir, "config.json")
	writeConfig(t, srcConf, config.Database{Engine: config.DatabaseEngineSQLite, DSN: "file:" + srcPath})

	run := func(dsn string, dryRun bool) (string, error) {
		t.Setenv(config.EnvDatabaseDSN, dsn)
		t.Setenv(config.EnvDatabasePasswordFile, "")
		var out strings.Builder
		cmd := copyCommand{configPath: srcConf, filePath: dir, dryRun: dryRun, yes: true, out: &out}
		err := cmd.run(context.Background())
		return out.String(), err
	}
	noSecret := func(what, text string) {
		t.Helper()
		if strings.Contains(text, password) {
			t.Fatalf("%s shows the password", what)
		}
	}

	// wrong password
	bad := *u
	bad.User = url.UserPassword(role, password+"x")
	out, err := run(bad.String(), false)
	if err == nil {
		t.Fatal("a wrong password connected")
	}
	noSecret("the wrong password output", out)
	noSecret("the wrong password error", err.Error())

	out, err = run(roleDSN, true)
	if err != nil {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	noSecret("the dry run output", out)
	if !strings.Contains(out, "Dry run") {
		t.Fatalf("dry run output:\n%s", out)
	}

	// the question whether the server is stopped: only yes goes on
	for _, answer := range []string{"no\n", "", "yess\n"} {
		t.Setenv(config.EnvDatabaseDSN, roleDSN)
		var out strings.Builder
		cmd := copyCommand{configPath: srcConf, filePath: dir, in: strings.NewReader(answer), out: &out}
		if err := cmd.run(context.Background()); err == nil || !strings.Contains(err.Error(), "nothing was done") {
			t.Fatalf("answer %q: %v", answer, err)
		}
	}
	t.Setenv(config.EnvDatabaseDSN, roleDSN)
	var asked strings.Builder
	cmd := copyCommand{configPath: srcConf, filePath: dir, in: strings.NewReader("yes\n"), out: &asked}
	err = cmd.run(context.Background())
	out = asked.String()
	if err != nil {
		t.Fatalf("copy: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Stop the server before the copy") || !strings.Contains(out, srcPath) {
		t.Fatalf("output lacks the stop line or the absolute source path:\n%s", out)
	}
	noSecret("the output", out)
	for _, want := range []string{"Next steps", "Copied and committed", "host=", role} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}
	if os.Getenv(config.EnvDatabaseDSN) != "" {
		t.Fatal("the DSN stayed in the environment")
	}

	out, err = run(roleDSN, false)
	if err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("second copy: %v", err)
	}
	noSecret("the second output", out)
	noSecret("the second error", err.Error())
}

// TestAcquireLockForCopy refuses the copy while a server holds the lock
func TestAcquireLockForCopy(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "lock.db"))
	if err != nil {
		t.Fatal(err)
	}
	server, err := database.AcquireInstanceLock(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acquireLockForCopy(db); !errors.Is(err, database.ErrOtherInstanceRunning) || !strings.Contains(err.Error(), "stop it first") {
		t.Fatalf("want the stop it first refusal, got %v", err)
	}
	if err := server.Release(); err != nil {
		t.Fatal(err)
	}
	lock, err := acquireLockForCopy(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Held(context.Background()); err != nil {
		t.Fatalf("held: %v", err)
	}
	_ = lock.Release()
}
