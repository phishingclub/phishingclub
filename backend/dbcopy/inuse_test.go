package dbcopy

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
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
