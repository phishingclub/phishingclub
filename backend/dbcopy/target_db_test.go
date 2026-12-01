package dbcopy

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
	"gorm.io/gorm"
)

// adminSQL opens the admin connection of the postgres tests
func adminSQL(t *testing.T) *sql.DB {
	t.Helper()
	admin, err := sql.Open("pgx", os.Getenv(testdb.EnvPostgresDSN))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	return admin
}

// newRole makes a login role with a random name and password, dropped when
// the test ends, and runs the extra statements for it. Test only: the name
// and password are the random ones made here.
func newRole(t *testing.T, admin *sql.DB, extra ...string) (string, string) {
	t.Helper()
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	role := "pctest_role_" + hex.EncodeToString(b[:6])
	password := "pw" + hex.EncodeToString(b[6:])
	if _, err := admin.Exec("CREATE ROLE " + role + " LOGIN PASSWORD '" + password + "'"); err != nil {
		t.Fatal(err)
	}
	// cleanups run last added first, so the database goes before the role
	t.Cleanup(func() { _, _ = admin.Exec("DROP ROLE IF EXISTS " + role) })
	for _, stmt := range extra {
		if _, err := admin.Exec(fmt.Sprintf(stmt, role)); err != nil {
			t.Fatal(err)
		}
	}
	return role, password
}

// idleRoleDatabase makes a test database owned by the role, whose sessions
// end after one idle second, and returns its DSN for the role
func idleRoleDatabase(t *testing.T, admin *sql.DB, role, password string) string {
	t.Helper()
	u, err := url.Parse(testdb.NewPostgresDatabase(t, true))
	if err != nil {
		t.Fatal(err)
	}
	name := strings.TrimPrefix(u.Path, "/")
	if _, err := admin.Exec("ALTER DATABASE " + name + " OWNER TO " + role); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec("ALTER DATABASE " + name + " SET idle_session_timeout = '1s'"); err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, password)
	return u.String()
}

// TestCopyIdleSessionTimeout copies into a database whose sessions end
// after one idle second. The lock session sets its own longer timeout and
// the copy transaction turns it off, so a copy with a pause longer than one
// second still commits.
func TestCopyIdleSessionTimeout(t *testing.T) {
	srcPath, _ := newSource(t)
	admin := adminSQL(t)
	role, password := newRole(t, admin)
	dsn := idleRoleDatabase(t, admin, role, password)

	// the timeout is in force for a plain session of the role
	plain, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	conn, err := plain.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), "SELECT 1"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2500 * time.Millisecond)
	if _, err := conn.ExecContext(context.Background(), "SELECT 1"); err == nil {
		t.Fatal("the idle session timeout did not end an idle session, the test proves nothing")
	}
	_ = conn.Close()

	target := openTarget(t, dsn)
	rep, err := runCopy(t, srcPath, target, func(o *Options) {
		o.afterFirstPass = func() { time.Sleep(2500 * time.Millisecond) }
	})
	if err != nil || !rep.Committed {
		t.Fatalf("copy with an idle pause: %v", err)
	}
}

// TestCopyCancelled stops the copy from outside: Ctrl+C reports a
// cancelled run without a copied count, a lost lock reports the lock, and
// nothing is committed
func TestCopyCancelled(t *testing.T) {
	srcPath, _ := newSource(t)
	target := openTarget(t, testdb.NewPostgresDatabase(t, true))
	ctx, cancel := context.WithCancel(context.Background())
	rep, err := runCopyCtx(t, ctx, srcPath, target, func(o *Options) { o.afterFirstPass = cancel })
	if !errors.Is(err, ErrCancelled) {
		t.Fatalf("want ErrCancelled, got %v", err)
	}
	var out strings.Builder
	rep.Print(&out)
	if !strings.Contains(out.String(), "Cancelled, every row was rolled back") || !strings.Contains(out.String(), "none committed") {
		t.Fatalf("report:\n%s", out.String())
	}
	assertTargetEmpty(t, target)

	lockCtx, lost := context.WithCancelCause(context.Background())
	_, err = runCopyCtx(t, lockCtx, srcPath, target, func(o *Options) {
		o.afterFirstPass = func() { lost(fmt.Errorf("%w: session ended", ErrLockLost)) }
	})
	if !errors.Is(err, ErrLockLost) || !strings.Contains(err.Error(), "load balancer or firewall") {
		t.Fatalf("want ErrLockLost with the hint, got %v", err)
	}
	assertTargetEmpty(t, target)
}

// TestCopyRowIDTooLarge refuses a seq table whose rowid leaves postgres no
// room to number new rows
func TestCopyRowIDTooLarge(t *testing.T) {
	srcPath, _ := newSource(t)
	w := openSQLiteFile(t, srcPath)
	big := maxSeqRowID + 1
	if err := w.Exec("UPDATE recipients SET rowid = ? WHERE rowid = 1", big).Error; err != nil {
		t.Fatal(err)
	}
	closeDB(t, w)
	target := openTarget(t, testdb.NewPostgresDatabase(t, true))
	rep, err := runCopy(t, srcPath, target, func(o *Options) { o.Force = true })
	if !errors.Is(err, ErrInvalidValues) {
		t.Fatalf("want ErrInvalidValues, got %v", err)
	}
	found := false
	for _, it := range rep.Invalid {
		if it.Table == database.RECIPIENT_TABLE && it.Kind == string(invalidRowID) && it.RowIDs[0] == big {
			found = true
		}
	}
	var out strings.Builder
	rep.Print(&out)
	if !found || !strings.Contains(out.String(), "2^62") {
		t.Fatalf("rowid not reported: %+v\n%s", rep.Invalid, out.String())
	}
	assertTargetEmpty(t, target)
}

// TestCopyRefusesForeignObjects refuses a target schema with objects the
// copy does not make, objects of another role, and index records that do not
// name an index of the application, and accepts the schema of a dry run
func TestCopyRefusesForeignObjects(t *testing.T) {
	srcPath, _ := newSource(t)
	admin := adminSQL(t)
	other, _ := newRole(t, admin)
	cases := []struct {
		name  string
		setup func(t *testing.T, db *gorm.DB)
		want  string
	}{
		{"function", func(t *testing.T, db *gorm.DB) {
			mustExec(t, db, "CREATE FUNCTION pc_extra() RETURNS int LANGUAGE sql AS 'SELECT 1'")
		}, "function pc_extra"},
		{"view", func(t *testing.T, db *gorm.DB) {
			mustExec(t, db, "CREATE VIEW pc_view AS SELECT 1 AS one")
		}, "relation pc_view"},
		{"table of another role", func(t *testing.T, db *gorm.DB) {
			mustExec(t, db, "CREATE TABLE junk (id int)")
			mustExec(t, db, "ALTER TABLE junk OWNER TO "+other)
		}, "relation junk"},
		{"record of a dropped index", func(t *testing.T, db *gorm.DB) {
			dryRun(t, srcPath, db)
			mustExec(t, db, "DROP TABLE campaign_recipients CASCADE")
		}, "idx_campaign_recipients_lure_code"},
		{"record of an index on another table", func(t *testing.T, db *gorm.DB) {
			dryRun(t, srcPath, db)
			mustExec(t, db, "DROP INDEX idx_campaign_recipients_lure_code")
			mustExec(t, db, "CREATE TABLE junk (lure_code text)")
			mustExec(t, db, "CREATE INDEX idx_campaign_recipients_lure_code ON junk (lure_code)")
		}, "idx_campaign_recipients_lure_code"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := openTarget(t, testdb.NewPostgresDatabase(t, true))
			tc.setup(t, target)
			_, err := runCopy(t, srcPath, target, nil)
			if !errors.Is(err, ErrTargetNotEmpty) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want ErrTargetNotEmpty naming %s, got %v", tc.want, err)
			}
		})
	}
	// the schema a dry run leaves, index records included, is accepted
	target := openTarget(t, testdb.NewPostgresDatabase(t, true))
	dryRun(t, srcPath, target)
	if rep, err := runCopy(t, srcPath, target, nil); err != nil || !rep.Committed {
		t.Fatalf("copy after a dry run: %v", err)
	}
}

// mustExec runs a test statement
func mustExec(t *testing.T, db *gorm.DB, stmt string) {
	t.Helper()
	if err := db.Exec(stmt).Error; err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

// dryRun runs a dry run that must succeed
func dryRun(t *testing.T, srcPath string, target *gorm.DB) {
	t.Helper()
	if _, err := runCopy(t, srcPath, target, func(o *Options) { o.DryRun = true }); err != nil {
		t.Fatalf("dry run: %v", err)
	}
}
