package install

import (
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"text/template"

	"github.com/jackc/pgx/v5"
	"github.com/phishingclub/phishingclub/config"
	"github.com/phishingclub/phishingclub/testdb"
)

var hardPasswords = []string{
	"simple",
	"with space",
	`quote'inside`,
	`back\slash`,
	`\'`,
	`\\'`,
	`ends with \`,
	"at@colon:slash/hash#query?amp&eq=",
	"  lead and trail  ",
	"ünïcødé",
}

func TestDSNWithPasswordKeyValue(t *testing.T) {
	for _, pw := range hardPasswords {
		dsn, err := dsnWithPassword("host=db.example.com user=pc dbname=pc sslmode=verify-full", pw)
		if err != nil {
			t.Fatalf("%q: %v", pw, err)
		}
		cfg, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatalf("%q: parse: %v", pw, err)
		}
		if cfg.Password != pw {
			t.Fatalf("password %q read back as %q", pw, cfg.Password)
		}
		if cfg.User != "pc" || cfg.Database != "pc" || cfg.Host != "db.example.com" {
			t.Fatalf("%q: other settings changed: %s %s %s", pw, cfg.User, cfg.Database, cfg.Host)
		}
	}
}

func TestDSNWithPasswordURL(t *testing.T) {
	for _, pw := range hardPasswords {
		dsn, err := dsnWithPassword("postgres://pc@db.example.com:5432/pc?sslmode=verify-full", pw)
		if err != nil {
			t.Fatalf("%q: %v", pw, err)
		}
		cfg, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatalf("%q: parse: %v", pw, err)
		}
		if cfg.Password != pw {
			t.Fatalf("password %q read back as %q", pw, cfg.Password)
		}
		if cfg.User != "pc" || cfg.Database != "pc" || cfg.Port != 5432 {
			t.Fatalf("%q: other settings changed", pw)
		}
	}
}

func TestDSNWithPasswordRefused(t *testing.T) {
	cases := map[string]string{
		"url with password":       "postgres://pc:oldsecret@db/pc",
		"url without user":        "postgres://db/pc",
		"key value with password": "host=db user=pc password=oldsecret",
	}
	for name, dsn := range cases {
		if _, err := dsnWithPassword(dsn, "secretpw"); err == nil {
			t.Fatalf("%s: no error", name)
		} else if strings.Contains(err.Error(), "secretpw") || strings.Contains(err.Error(), "oldsecret") {
			t.Fatalf("%s: error holds a password: %v", name, err)
		}
	}
	// no password keeps the DSN as written
	if dsn, err := dsnWithPassword("postgres://pc@db/pc", ""); err != nil || dsn != "postgres://pc@db/pc" {
		t.Fatalf("empty password changed the DSN: %q %v", dsn, err)
	}
}

func TestApplyDatabaseConfig(t *testing.T) {
	t.Setenv(config.EnvDatabaseDSN, "")

	conf := config.NewProductionDefaultConfig()
	if err := applyDatabaseConfig(conf, "sqlite3", config.DefaultAdministrationDSN, ""); err != nil {
		t.Fatalf("sqlite default: %v", err)
	}
	if usesPostgres(conf) {
		t.Fatal("sqlite reported as postgres")
	}

	refused := []struct {
		name, engine, dsn, password string
	}{
		{"unknown engine", "mysql", "x", ""},
		{"sqlite with password", "sqlite3", config.DefaultAdministrationDSN, "secretpw"},
		{"sqlite with postgres dsn", "sqlite3", "postgres://pc@db/pc", ""},
		{"postgres without dsn", "postgres", "", ""},
		{"postgres with sqlite default", "postgres", config.DefaultAdministrationDSN, ""},
		{"postgres simple protocol", "postgres", "postgres://pc@db/pc?default_query_exec_mode=simple_protocol", "secretpw"},
		{"postgres exec", "postgres", "host=db user=pc default_query_exec_mode=exec", "secretpw"},
		{"postgres bad sslmode", "postgres", "postgres://pc@db/pc?sslmode=nope", "secretpw"},
	}
	for _, c := range refused {
		conf := config.NewProductionDefaultConfig()
		err := applyDatabaseConfig(conf, c.engine, c.dsn, c.password)
		if err == nil {
			t.Fatalf("%s: no error", c.name)
		}
		if strings.Contains(err.Error(), "secretpw") {
			t.Fatalf("%s: error holds the password", c.name)
		}
		if conf.Database().Engine != config.DatabaseEngineSQLite || conf.Database().DSN != config.DefaultAdministrationDSN {
			t.Fatalf("%s: config changed on error", c.name)
		}
	}

	conf = config.NewProductionDefaultConfig()
	if err := applyDatabaseConfig(conf, " Postgres ", "postgres://pc@db.example.com/pc?sslmode=verify-full", "p'w"); err != nil {
		t.Fatalf("postgres: %v", err)
	}
	if !usesPostgres(conf) {
		t.Fatal("postgres not set")
	}
	cfg, err := pgx.ParseConfig(conf.Database().DSN)
	if err != nil || cfg.Password != "p'w" {
		t.Fatalf("stored DSN does not hold the password: %v", err)
	}
	if w := conf.Database().TransportWarning(); w != "" {
		t.Fatalf("verify-full warned: %s", w)
	}
}

func TestInstallStepsPerEngine(t *testing.T) {
	hasSQLiteStep := func(postgres bool) bool {
		for _, s := range installSteps(postgres, &layout{}) {
			if s.name == "check sqlite dependency" {
				return true
			}
		}
		return false
	}
	if !hasSQLiteStep(false) {
		t.Fatal("sqlite must install sqlite")
	}
	if hasSQLiteStep(true) {
		t.Fatal("postgres must not install sqlite")
	}
}

func TestSystemdUnitPostgresOrder(t *testing.T) {
	raw, err := installFiles.ReadFile("systemd.service")
	if err != nil {
		t.Fatal(err)
	}
	tmpl := template.Must(template.New("service").Parse(string(raw)))
	render := func(postgres bool) string {
		var buf bytes.Buffer
		err := tmpl.Execute(&buf, map[string]any{
			"User": "u", "Group": "g", "InstallDir": "/i", "BinaryPath": "/i/b",
			"ConfigPath": "/i/c.json", "DataDir": "/i/d", "Postgres": postgres,
		})
		if err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	if s := render(false); s != sqliteUnit {
		t.Fatalf("sqlite unit changed:\n%s", s)
	}
	pg := render(true)
	for _, want := range []string{
		"After=network.target network-online.target postgresql.service\n",
		"Wants=network.target network-online.target\n",
		"RestartSec=5s\nStartLimitInterval=0\n\n[Install]",
	} {
		if !strings.Contains(pg, want) {
			t.Fatalf("postgres unit has no %q:\n%s", want, pg)
		}
	}
	if strings.Contains(pg, "StartLimitBurst") {
		t.Fatalf("postgres unit keeps the start limit:\n%s", pg)
	}
}

// sqliteUnit is the unit as it was before postgres support
const sqliteUnit = `[Unit]
Description=Phishing Club
After=network.target
Wants=network.target

[Service]
Type=simple
User=u
Group=g
AmbientCapabilities=CAP_NET_BIND_SERVICE
WorkingDirectory=/i
ExecStart=/i/b --config=/i/c.json --files=/i/d --systemd
PrivateTmp=true
NoNewPrivileges=true
ProtectSystem=full
ProtectHome=true
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK
RestrictRealtime=true
RestrictSUIDSGID=true
Restart=always
RestartSec=5s
StartLimitBurst=3
StartLimitInterval=60s

[Install]
WantedBy=multi-user.target
`

// TestDSNWithPasswordTypos checks a DSN whose typo would move the password
// into another field, or let another password win, is refused
func TestDSNWithPasswordTypos(t *testing.T) {
	cases := map[string]string{
		"key value trailing backslash": `host=db user=pc dbname=abc\`,
		"url query password":           "postgres://pc@db/pc?password=oldsecret",
		"url query password case":      "postgres://pc@db/pc?sslmode=disable&password=oldsecret",
	}
	for name, dsn := range cases {
		merged, err := dsnWithPassword(dsn, "Secr3tPw")
		if err == nil {
			t.Fatalf("%s: no error, got %q", name, merged)
		}
		if strings.Contains(err.Error(), "Secr3tPw") || strings.Contains(err.Error(), "oldsecret") {
			t.Fatalf("%s: error holds a password: %v", name, err)
		}
	}
	// the same DSN with a closed value works
	if _, err := dsnWithPassword(`host=db user=pc dbname='abc\\'`, "Secr3tPw"); err != nil {
		t.Fatalf("escaped backslash: %v", err)
	}
}

// TestRestrictInstallModes checks a folder and config placed with the
// default umask are made private, and a symlink, FIFO or hard linked config
// of another user keeps its mode without an error
func TestRestrictInstallModes(t *testing.T) {
	uid := os.Getuid()
	dir := filepath.Join(t.TempDir(), "install")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := restrictInstallModes(dir, uid, false); err != nil {
		t.Fatalf("no config: %v", err)
	}
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := restrictInstallModes(dir, uid, false); err != nil {
		t.Fatalf("restrict: %v", err)
	}
	for p, want := range map[string]os.FileMode{dir: 0750, path: 0600} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Fatalf("%s: mode %o, want %o", p, info.Mode().Perm(), want)
		}
	}
	targetMode := func(target string) os.FileMode {
		t.Helper()
		info, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if err := restrictInstallModes(dir, uid, false); err != nil {
		t.Fatalf("symlink config: %v", err)
	}
	if m := targetMode(target); m != 0644 {
		t.Fatalf("symlink target mode changed to %o", m)
	}
	// a FIFO in place of the config keeps its mode without blocking
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0644); err != nil {
		t.Fatal(err)
	}
	if err := restrictInstallModes(dir, uid, false); err != nil {
		t.Fatalf("FIFO config: %v", err)
	}
	// a hard linked config of another user keeps its mode, also through
	// the other name
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(target, path); err != nil {
		t.Fatal(err)
	}
	if err := restrictInstallModes(dir, uid+1, false); err != nil {
		t.Fatalf("hard linked config: %v", err)
	}
	if m := targetMode(target); m != 0644 {
		t.Fatalf("hard link target mode changed to %o", m)
	}
	// of the service user, or on a first install, it is made private
	if err := restrictInstallModes(dir, uid, false); err != nil {
		t.Fatalf("own hard linked config: %v", err)
	}
	if m := targetMode(target); m != 0600 {
		t.Fatalf("own hard linked config mode %o", m)
	}
	if err := os.Chmod(target, 0644); err != nil {
		t.Fatal(err)
	}
	if err := restrictInstallModes(dir, uid+1, true); err != nil {
		t.Fatalf("first install hard linked config: %v", err)
	}
	if m := targetMode(target); m != 0600 {
		t.Fatalf("first install hard linked config mode %o", m)
	}
}

func TestDatabaseConnection(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	t.Setenv(config.EnvDatabaseDSN, "")
	admin := os.Getenv(testdb.EnvPostgresDSN)
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}

	version, err := testDatabaseConnection(config.Database{Engine: config.DatabaseEnginePostgres, DSN: admin})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if version == "" {
		t.Fatal("no server version")
	}

	// a wrong password fails without showing it
	wrong := *u
	wrong.User = url.UserPassword(u.User.Username(), "wrongpassword42")
	_, err = testDatabaseConnection(config.Database{Engine: config.DatabaseEnginePostgres, DSN: wrong.String()})
	if err == nil {
		t.Fatal("wrong password connected")
	}
	if strings.Contains(err.Error(), "wrongpassword42") {
		t.Fatalf("error holds the password: %v", err)
	}

	// checkDatabase refuses to go on unless the operator types yes
	conf := config.NewProductionDefaultConfig()
	conf.SetDatabaseEngine(config.DatabaseEnginePostgres)
	conf.SetDatabaseDSN(wrong.String())
	if err := checkDatabase(conf, true, strings.NewReader("no\n")); err == nil {
		t.Fatal("failed test went on without yes")
	}
	if err := checkDatabase(conf, true, strings.NewReader("yes\n")); err != nil {
		t.Fatalf("yes did not go on: %v", err)
	}
	if err := checkDatabase(conf, false, strings.NewReader("")); err != nil {
		t.Fatalf("non interactive must only warn: %v", err)
	}
	conf.SetDatabaseDSN(admin)
	if err := checkDatabase(conf, true, strings.NewReader("")); err != nil {
		t.Fatalf("working database: %v", err)
	}
}
