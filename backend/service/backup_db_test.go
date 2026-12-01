package service

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/testdb"
	"go.uber.org/zap"
)

// TestBackupDatabasePerEngine checks that a sqlite backup holds the
// database file and that a postgres backup holds the files and a notice,
// no PRAGMA run and no sqlite file copied, even when a db.sqlite3 from an
// earlier install lies next to the application
func TestBackupDatabasePerEngine(t *testing.T) {
	root := t.TempDir()
	db, err := testdb.Open(t, filepath.Join(root, "db.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TABLE backup_marker (id INTEGER)").Error; err != nil {
		t.Fatal(err)
	}
	files := filepath.Join(root, "files")
	if err := os.MkdirAll(filepath.Join(files, "assets"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(files, "assets", "logo.png"), []byte("png"), 0o640); err != nil {
		t.Fatal(err)
	}
	// the path the sqlite backup falls back to when it can not ask sqlite
	t.Chdir(root)
	if testdb.IsPostgres() {
		if err := os.WriteFile(filepath.Join(root, "db.sqlite3"), []byte("stale"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	prev := currentBackupStatus
	t.Cleanup(func() { currentBackupStatus = prev })
	currentBackupStatus = nil

	nop := zap.NewNop().Sugar()
	svc := &Backup{Common: Common{Logger: nop, AuditLogger: nop}, DB: db, FilePath: files}
	if err := svc.CreateBackup(context.Background(), adminSession(uuid.New(), data.RoleSuperAdministrator)); err != nil {
		t.Fatalf("backup: %v", err)
	}
	names := map[string]string{}
	f, err := os.Open(currentBackupStatus.BackupPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(tr)
		names[filepath.ToSlash(h.Name)] = string(body)
	}
	if _, ok := names["assets/logo.png"]; !ok {
		t.Fatalf("files missing from the backup: %v", backupNames(names))
	}
	if testdb.IsPostgres() {
		if svc.IncludesDatabase() || currentBackupStatus.DatabaseIncluded {
			t.Fatalf("a postgres backup must not claim the database")
		}
		if _, ok := names["db.sqlite3"]; ok {
			t.Fatalf("a postgres backup must hold no sqlite file")
		}
		notice, ok := names[backupDatabaseNoticeFile]
		if !ok || !strings.Contains(notice, "pg_dump") {
			t.Fatalf("notice missing: %v", backupNames(names))
		}
		return
	}
	if !svc.IncludesDatabase() || !currentBackupStatus.DatabaseIncluded {
		t.Fatalf("a sqlite backup holds the database")
	}
	if body, ok := names["db.sqlite3"]; !ok || body == "stale" || !strings.HasPrefix(body, "SQLite format 3") {
		t.Fatalf("the sqlite database is missing or wrong: %v", backupNames(names))
	}
	if _, ok := names[backupDatabaseNoticeFile]; ok {
		t.Fatalf("a sqlite backup has no notice")
	}
}

func backupNames(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
