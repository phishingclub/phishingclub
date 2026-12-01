package dbcopy

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// envHoldSQLite names the sqlite file TestHelperHoldSQLite opens
const envHoldSQLite = "PC_TEST_HOLD_SQLITE"

// TestHelperHoldSQLite is the other process of TestSourceProbe: it opens the
// file as the application does, reads once, says ready and stays idle until
// its input is closed
func TestHelperHoldSQLite(t *testing.T) {
	path := os.Getenv(envHoldSQLite)
	if path == "" {
		t.Skip("helper process of TestSourceProbe")
	}
	db, err := gorm.Open(sqlite.Open("file:"+path+"?_journal_mode=WAL&_busy_timeout=5000"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	var n int64
	if err := db.Raw("SELECT COUNT(*) FROM sqlite_master").Scan(&n).Error; err != nil {
		t.Fatal(err)
	}
	_, _ = os.Stdout.WriteString("ready\n")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	closeDB(t, db)
}

// walFile makes a sqlite file in WAL mode with one table and returns its
// path and an open writer that keeps the WAL from being checkpointed
func walFile(t *testing.T) (string, *gorm.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.db")
	w, err := gorm.Open(sqlite.Open("file:"+path+"?_journal_mode=WAL"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := w.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	for _, stmt := range []string{
		"PRAGMA wal_autocheckpoint = 0",
		"CREATE TABLE notes (body text)",
		"INSERT INTO notes VALUES ('one')",
	} {
		if err := w.Exec(stmt).Error; err != nil {
			t.Fatal(err)
		}
	}
	return path, w
}

// TestSourceProbe finds a process that has the sqlite file open while it is
// idle, and none once that process ended. The lock of this process, which
// the copy holds through its own source handle, is not reported.
func TestSourceProbe(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("lock probe only on linux and darwin")
	}
	path, w := walFile(t)
	probe, err := OpenSourceProbe(path)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	// this process holds the file open through w
	if err := probe.Check(); err != nil {
		t.Fatalf("own lock reported: %v", err)
	}
	closeDB(t, w)

	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldSQLite$")
	cmd.Env = append(os.Environ(), envHoldSQLite+"="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready" {
		_ = stdin.Close()
		_ = cmd.Wait()
		t.Fatalf("helper: %q %v", line, err)
	}
	err = probe.Check()
	if !errors.Is(err, ErrSourceInUse) || !strings.Contains(err.Error(), "stop the server first") {
		t.Errorf("idle server not found: %v", err)
	}
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("helper: %v", err)
	}
	if err := probe.Check(); err != nil {
		t.Fatalf("after the other process ended: %v", err)
	}
}

// TestOpenSourceReadOnly checks that no DSN opens the source writable or
// makes a file: a # or NUL is refused before sqlite sees it, operator
// parameters are dropped, and a source with a WAL that is not checkpointed
// is read without a change to the database or the WAL file
func TestOpenSourceReadOnly(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.db")
	for _, dsn := range []string{
		missing,
		"file:" + missing,
		"file:" + missing + "?cache=private#",
		"file:" + missing + "?mode=rwc",
		missing + "\x00",
		"file:" + missing + "%00",
	} {
		if db, err := OpenSource(dsn); err == nil {
			closeDB(t, db)
			t.Errorf("%q: a missing file opened", dsn)
		}
		if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%q: the missing file was made", dsn)
		}
	}

	path, w := walFile(t)
	if err := w.Exec("INSERT INTO notes VALUES ('two')").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + "-wal"); err != nil {
		t.Fatalf("no WAL file: %v", err)
	}
	mainBefore := fileSum(t, path)
	walBefore := fileSum(t, path+"-wal")
	for _, dsn := range []string{"file:" + path + "?cache=private#", "file:" + path + "\x00"} {
		if db, err := OpenSource(dsn); err == nil {
			closeDB(t, db)
			t.Errorf("%q opened", dsn)
		}
	}
	for _, dsn := range []string{path, "file:" + path + "?mode=rwc&_txlock=immediate"} {
		src, err := OpenSource(dsn)
		if err != nil {
			t.Fatalf("%q: %v", dsn, err)
		}
		var n int64
		if err := src.Raw("SELECT COUNT(*) FROM notes").Scan(&n).Error; err != nil || n != 2 {
			t.Fatalf("%q: read %d rows, %v; the rows in the WAL must be read", dsn, n, err)
		}
		if err := src.Exec("INSERT INTO notes VALUES ('three')").Error; err == nil {
			t.Fatalf("%q: the source accepted a write", dsn)
		}
		closeDB(t, src)
	}
	if fileSum(t, path) != mainBefore || fileSum(t, path+"-wal") != walBefore {
		t.Fatal("the source files changed")
	}
}
