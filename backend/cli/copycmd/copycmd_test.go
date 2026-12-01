package copycmd

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/config"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/dbcopy"
	"github.com/phishingclub/phishingclub/seed"
	"go.uber.org/zap"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// TestCheckFlags checks the flag combinations of the copy
func TestCheckFlags(t *testing.T) {
	cases := []struct {
		name string
		f    Flags
		err  string
	}{
		{"server", Flags{}, ""},
		{"server with an argument", Flags{Args: []string{"x"}}, ""},
		{"copy", Flags{Copy: true}, ""},
		{"copy force target yes", Flags{Copy: true, Force: true, Yes: true, TargetConfig: "t.json"}, ""},
		{"force alone", Flags{Force: true}, "--force is only used with"},
		{"yes alone", Flags{Yes: true}, "--yes is only used with"},
		{"target alone", Flags{TargetConfig: "t.json"}, "--target-config is only used with"},
		{"argument", Flags{Copy: true, Args: []string{"x"}}, "takes no argument"},
		{"dsn argument", Flags{Copy: true, Args: []string{secretDSN}}, "takes no argument"},
		{"dsn before the flag", Flags{Args: []string{secretDSN, "--migrate-sqlite-to-postgres"}}, "follows an argument"},
		{"flag after an argument", Flags{Args: []string{"x", "-migrate-sqlite-to-postgres"}}, "follows an argument"},
		{"yes after an argument", Flags{Args: []string{"x", "--yes=true"}}, "follows an argument"},
		{"switch with a value", Flags{Copy: true, InvalidSwitches: []string{"migrate-sqlite-to-postgres"}}, "takes no value"},
		{"with migrate", Flags{Copy: true, Migrate: "x"}, "--migrate"},
		{"with recover", Flags{Copy: true, Recovery: true}, "--recover"},
		{"with install", Flags{Copy: true, Install: true}, "--install"},
		{"with uninstall", Flags{Copy: true, Uninstall: true}, "--uninstall"},
		{"with update", Flags{Copy: true, Update: true}, "--update"},
		{"with config only", Flags{Copy: true, ConfigOnly: true}, "--config-only"},
	}
	for _, tc := range cases {
		err := CheckFlags(tc.f)
		if err != nil && strings.Contains(err.Error(), "secretpw") {
			t.Errorf("%s: the error shows the DSN", tc.name)
		}
		if tc.err == "" {
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%s: want %q, got %v", tc.name, tc.err, err)
		}
	}
	// the argument is never shown, it may be a DSN
	if strings.Contains(errCopyArgument.Error(), "postgres://") {
		t.Fatal("the argument error holds a DSN")
	}
}

// secretDSN is a DSN with a password given in the wrong place
const secretDSN = "postgres://pc:secretpw@db.example/pc"

// TestSwitchFlag gives the copy switches a DSN as a value: the flag package
// prints nothing, and CheckFlags refuses it without the value
func TestSwitchFlag(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	var out strings.Builder
	fs.SetOutput(&out)
	copyFlag := &SwitchFlag{name: "migrate-sqlite-to-postgres"}
	force := &SwitchFlag{name: "force"}
	yes := &SwitchFlag{name: "yes"}
	fs.Var(copyFlag, "migrate-sqlite-to-postgres", "")
	fs.Var(force, "force", "")
	fs.Var(yes, "yes", "")
	if err := fs.Parse([]string{"--migrate-sqlite-to-postgres=" + secretDSN, "-force", "--yes=false"}); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("the flag package printed: %q", out.String())
	}
	if !copyFlag.On() || !copyFlag.Invalid() || !force.On() || force.Invalid() || yes.On() || yes.Invalid() {
		t.Fatalf("flags: %+v %+v %+v", copyFlag, force, yes)
	}
	invalid := InvalidSwitches(copyFlag, force, yes)
	err := CheckFlags(Flags{Copy: copyFlag.On(), Force: force.On(), InvalidSwitches: invalid})
	if err == nil || strings.Contains(err.Error(), "secretpw") || !strings.Contains(err.Error(), "--migrate-sqlite-to-postgres takes no value") {
		t.Fatalf("check: %v", err)
	}
	// the help shows no value
	fs.PrintDefaults()
	if strings.Contains(out.String(), "secretpw") {
		t.Fatal("the help shows the value")
	}
}

// writeConfig writes a config file with the database settings
func writeConfig(t *testing.T, path string, db config.Database) {
	t.Helper()
	dto := config.NewProductionDefaultConfig().ToDTO()
	dto.Database = db
	b, err := json.Marshal(dto)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestResolveCopyConfigs checks where the copy takes its source and target
// from, without the normal config load
func TestResolveCopyConfigs(t *testing.T) {
	t.Setenv(config.EnvDatabaseDSN, "")
	t.Setenv(config.EnvDatabasePasswordFile, "")
	dir := t.TempDir()
	srcConf := filepath.Join(dir, "config.json")
	writeConfig(t, srcConf, config.Database{Engine: config.DatabaseEngineSQLite, DSN: "file:./db.sqlite3"})

	// a DSN given as a config path is refused without being shown
	for _, paths := range [][2]string{
		{secretDSN, ""},
		{srcConf, secretDSN},
		{srcConf, "host=db user=pc password=secretpw"},
	} {
		_, _, err := resolveCopyConfigs(paths[0], paths[1])
		if !errors.Is(err, errConfigPathDSN) || strings.Contains(err.Error(), "secretpw") {
			t.Fatalf("config path DSN: %v", err)
		}
	}
	// a missing config is refused and not made
	missing := filepath.Join(dir, "missing.json")
	if _, _, err := resolveCopyConfigs(missing, ""); err == nil {
		t.Fatal("a missing config was accepted")
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the missing config was made")
	}
	// no target
	if _, _, err := resolveCopyConfigs(srcConf, ""); err == nil || !strings.Contains(err.Error(), config.EnvDatabaseDSN) {
		t.Fatalf("no target: %v", err)
	}
	// the environment DSN next to a sqlite config is the target
	const envDSN = "postgres://pc:secretpassword123@db.example:5432/pc?sslmode=disable"
	t.Setenv(config.EnvDatabaseDSN, envDSN)
	srcDSN, target, err := resolveCopyConfigs(srcConf, "")
	if err != nil {
		t.Fatalf("env target: %v", err)
	}
	if srcDSN != "file:./db.sqlite3" || target.Database().Engine != config.DatabaseEnginePostgres || target.Database().DSN != envDSN {
		t.Fatalf("env target: %q %+v", srcDSN, target.Database().Engine)
	}
	if strings.Contains(target.Database().DisplayDSN(), "secretpassword123") {
		t.Fatal("the display DSN shows the password")
	}
	// the source config must be sqlite
	pgConf := filepath.Join(dir, "pg.json")
	writeConfig(t, pgConf, config.Database{Engine: config.DatabaseEnginePostgres, DSN: "postgres://pc@db/pc"})
	if _, _, err := resolveCopyConfigs(pgConf, ""); err == nil || !strings.Contains(err.Error(), "sqlite") {
		t.Fatalf("postgres source config: %v", err)
	}
	// a sqlite config with a postgres DSN in the file is refused
	badSrc := filepath.Join(dir, "bad.json")
	writeConfig(t, badSrc, config.Database{Engine: config.DatabaseEngineSQLite, DSN: "postgres://pc@db/pc"})
	if _, _, err := resolveCopyConfigs(badSrc, ""); err == nil {
		t.Fatal("a postgres DSN in the sqlite config was accepted")
	}
	// a target config must be postgres, and the environment DSN wins as
	// for the server
	if _, _, err := resolveCopyConfigs(srcConf, srcConf); err == nil || !strings.Contains(err.Error(), "postgres") {
		t.Fatalf("sqlite target config: %v", err)
	}
	t.Setenv(config.EnvDatabaseDSN, "")
	_, target, err = resolveCopyConfigs(srcConf, pgConf)
	if err != nil || target.Database().DSN != "postgres://pc@db/pc" {
		t.Fatalf("target config: %v", err)
	}
	// the password file is added to the DSN
	pwFile := filepath.Join(dir, "pw")
	if err := os.WriteFile(pwFile, []byte("filepassword456\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(config.EnvDatabasePasswordFile, pwFile)
	_, target, err = resolveCopyConfigs(srcConf, pgConf)
	if err != nil || !strings.Contains(target.Database().DSN, "filepassword456") {
		t.Fatalf("password file: %v", err)
	}
}

// copySource makes a small sqlite database of the application at path
func copySource(t *testing.T, path string) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:"+path+"?_foreign_keys=ON"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	if err := seed.MigrateSchema(db, zap.NewNop().Sugar()); err != nil {
		t.Fatal(err)
	}
	if err := seed.SeedSettings(db, false); err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	if err := db.Create(&database.Option{ID: &id, Key: data.OptionKeyDevelopmentSeeded, Value: data.OptionValueSeeded}).Error; err != nil {
		t.Fatal(err)
	}
	cid := uuid.New()
	if err := db.Exec("INSERT INTO companies (id, created_at, updated_at, name, assets_key) VALUES (?, ?, ?, ?, ?)",
		cid.String(), "2025-01-02 03:04:05", "2025-01-02 03:04:05", "Company", "key").Error; err != nil {
		t.Fatal(err)
	}
}

// TestLooksLikeDSN checks DSNs, also key value ones with spaces around the
// =, are found, and config paths, also ones with spaces, are not
func TestLooksLikeDSN(t *testing.T) {
	for _, v := range []string{
		secretDSN,
		"postgresql://db/pc",
		"password=x",
		"password = x",
		"PASSWORD =x",
		"user = a dbname = b",
		"user=a dbname=b",
		"dbname = pc",
		"host = db",
		"sslmode = disable user = a",
		"port = 5432",
	} {
		if !looksLikeDSN(v) {
			t.Errorf("not seen as a DSN: %q", v)
		}
	}
	for _, v := range []string{
		"config.json",
		"./config.json",
		"/opt/my configs/config.json",
		"/opt/my user configs/config.json",
		"/opt/users = old/config.json",
		"/opt/a=b/config.json",
		"/srv/host data/config.json",
		"C:/phishing club/config.json",
	} {
		if looksLikeDSN(v) {
			t.Errorf("config path seen as a DSN: %q", v)
		}
	}
	// a config path with spaces is read
	t.Setenv(config.EnvDatabaseDSN, "postgres://pc@db.example/pc")
	t.Setenv(config.EnvDatabasePasswordFile, "")
	dir := filepath.Join(t.TempDir(), "my configs")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(dir, "config.json")
	writeConfig(t, conf, config.Database{Engine: config.DatabaseEngineSQLite, DSN: "file:./db.sqlite3"})
	if _, _, err := resolveCopyConfigs(conf, ""); err != nil {
		t.Fatalf("config path with spaces: %v", err)
	}
}

// TestCopyLockCheckInterval checks the copy checks its lock far more often
// than the idle timeout of the lock session, which would end it otherwise
func TestCopyLockCheckInterval(t *testing.T) {
	if copyLockCheckInterval*4 > database.InstanceLockIdleTimeout {
		t.Fatalf("check interval %s is too close to the idle timeout %s", copyLockCheckInterval, database.InstanceLockIdleTimeout)
	}
}

// promptOut is the output of the copy, it tells when the question was asked
type promptOut struct {
	mu    sync.Mutex
	text  strings.Builder
	asked chan struct{}
	once  sync.Once
}

func (w *promptOut) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.text.Write(b)
	if strings.Contains(w.text.String(), "Type yes") {
		w.once.Do(func() { close(w.asked) })
	}
	return n, err
}

// dirNames returns the names of the files in dir
func dirNames(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return strings.Join(names, ",")
}

// TestConfirmCancelled cancels the copy while the question whether the
// server is stopped waits on an input that never answers, as Ctrl+C does:
// the copy returns ErrCancelled at once, before the target is opened. The
// target is a postgres DSN nothing listens on, a connection would fail with
// another error.
func TestConfirmCancelled(t *testing.T) {
	t.Setenv(config.EnvDatabaseDSN, "postgres://pc@127.0.0.1:1/pc?sslmode=disable")
	t.Setenv(config.EnvDatabasePasswordFile, "")
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "db.sqlite3")
	copySource(t, srcPath)
	srcConf := filepath.Join(dir, "config.json")
	writeConfig(t, srcConf, config.Database{Engine: config.DatabaseEngineSQLite, DSN: "file:" + srcPath})

	before := dirNames(t, dir)
	in, never := io.Pipe()
	// ends the read left waiting by the cancel
	t.Cleanup(func() { _ = never.Close() })
	out := &promptOut{asked: make(chan struct{})}
	cmd := copyCommand{configPath: srcConf, filePath: dir, in: in, out: out}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- cmd.run(ctx) }()
	select {
	case <-out.asked:
	case err := <-done:
		t.Fatalf("the copy ended before it asked: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("the copy did not ask")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, dbcopy.ErrCancelled) {
			t.Fatalf("want ErrCancelled, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the copy kept waiting for an answer after the cancel")
	}
	// no file is left behind next to the source
	if after := dirNames(t, dir); after != before {
		t.Fatalf("files before the run %q, after %q", before, after)
	}

	// a context cancelled before the question returns without asking
	out = &promptOut{asked: make(chan struct{})}
	cmd.out = out
	if err := cmd.run(ctx); !errors.Is(err, dbcopy.ErrCancelled) {
		t.Fatalf("cancelled before the question: want ErrCancelled, got %v", err)
	}
	select {
	case <-out.asked:
		t.Fatal("asked although the copy was already cancelled")
	default:
	}
}
