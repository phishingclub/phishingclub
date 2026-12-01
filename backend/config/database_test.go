package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/phishingclub/phishingclub/file"
)

const testPostgresDSN = "postgres://pc:s3cret-pw@db.example.com:5432/phishingclub?sslmode=verify-full"

func newDatabaseConfig(t *testing.T, d Database) (*Config, error) {
	t.Helper()
	return NewConfig(
		DEFAULT_ACME_EMAIL, adminHost, adminTLS, adminPublicCertPath, adminPrivateCertPath,
		"127.0.0.1:1234", DEFAULT_PHISHING_HTTP_ADDR, DEFAULT_PHISHING_HTTPS_ADDR,
		d, &file.FileWriter{}, "", "", IPSecurityConfig{},
	)
}

func TestPostgresConfigAccepted(t *testing.T) {
	t.Setenv(EnvDatabaseDSN, "")
	c, err := newDatabaseConfig(t, Database{Engine: DatabaseEnginePostgres, DSN: testPostgresDSN})
	if err != nil {
		t.Fatalf("postgres config: %v", err)
	}
	if c.Database().Engine != DatabaseEnginePostgres || c.Database().DSN != testPostgresDSN {
		t.Fatalf("database %+v", c.Database())
	}
	// key value form
	if _, err := newDatabaseConfig(t, Database{Engine: DatabaseEnginePostgres, DSN: "host=/run/postgresql dbname=pc user=pc"}); err != nil {
		t.Fatalf("key value DSN: %v", err)
	}
}

func TestPostgresConfigRejected(t *testing.T) {
	t.Setenv(EnvDatabaseDSN, "")
	cases := []struct {
		name string
		db   Database
		want error
	}{
		{"empty dsn", Database{Engine: DatabaseEnginePostgres}, ErrMissingDatabaseDSN},
		{"blank dsn", Database{Engine: DatabaseEnginePostgres, DSN: "  "}, ErrMissingDatabaseDSN},
		{"bad dsn", Database{Engine: DatabaseEnginePostgres, DSN: "postgres://pc:s3cret-pw@db:notaport/x"}, ErrInvalidDatabaseDSN},
		{"bad sslmode", Database{Engine: DatabaseEnginePostgres, DSN: "host=db sslmode=sometimes password=s3cret-pw"}, ErrInvalidDatabaseDSN},
		{"negative open", Database{Engine: DatabaseEnginePostgres, DSN: testPostgresDSN, MaxOpenConns: -1}, ErrInvalidDatabasePool},
		{"negative idle", Database{Engine: DatabaseEnginePostgres, DSN: testPostgresDSN, MaxIdleConns: -1}, ErrInvalidDatabasePool},
		{"bad lifetime", Database{Engine: DatabaseEnginePostgres, DSN: testPostgresDSN, ConnMaxLifetime: "soon"}, ErrInvalidDatabasePool},
		{"negative lifetime", Database{Engine: DatabaseEnginePostgres, DSN: testPostgresDSN, ConnMaxLifetime: "-1m"}, ErrInvalidDatabasePool},
	}
	for _, c := range cases {
		_, err := newDatabaseConfig(t, c.db)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: want %v, got %v", c.name, c.want, err)
		}
		if err != nil && strings.Contains(err.Error(), "s3cret-pw") {
			t.Errorf("%s: error shows the password: %v", c.name, err)
		}
	}
}

func TestDatabasePoolDefaults(t *testing.T) {
	p, err := Database{Engine: DatabaseEnginePostgres}.Pool()
	if err != nil {
		t.Fatal(err)
	}
	if p.MaxOpenConns != 25 || p.MaxIdleConns != 25 || p.ConnMaxLifetime != 30*time.Minute {
		t.Fatalf("defaults %+v", p)
	}
	p, err = Database{MaxOpenConns: 40, MaxIdleConns: 10, ConnMaxLifetime: "0s"}.Pool()
	if err != nil {
		t.Fatal(err)
	}
	if p.MaxOpenConns != 40 || p.MaxIdleConns != 10 || p.ConnMaxLifetime != 0 {
		t.Fatalf("set values %+v", p)
	}
}

func TestDatabaseDSNFromEnvironment(t *testing.T) {
	envDSN := "postgres://pc:env-pw@db.example.com/pc?sslmode=verify-full"
	t.Setenv(EnvDatabaseDSN, envDSN)
	// the file has no DSN, the environment gives it
	c, err := newDatabaseConfig(t, Database{Engine: DatabaseEnginePostgres})
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	if c.Database().DSN != envDSN {
		t.Fatalf("dsn %q, want the environment value", c.Database().DSN)
	}
	// the environment DSN is never written to the file
	if c.ToDTO().Database.DSN != "" {
		t.Fatalf("dto dsn %q, want the file value", c.ToDTO().Database.DSN)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := c.WriteToFile(path); err != nil {
		t.Fatalf("write: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "env-pw") {
		t.Fatalf("config file holds the environment password: %s", raw)
	}
}

func TestSQLiteConfigFileUnchanged(t *testing.T) {
	t.Setenv(EnvDatabaseDSN, "")
	// no pool keys are written for a config that does not set them
	raw, err := json.Marshal(NewProductionDefaultConfig().ToDTO().Database)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"engine":"sqlite3","dsn":"file:./db.sqlite3"}` {
		t.Fatalf("database json %s", raw)
	}
}

func TestWriteToFileMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	// an existing file that others can read is tightened
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := NewDevDefaultConfig()
	if err := c.WriteToFile(path); err != nil {
		t.Fatalf("write: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", info.Mode().Perm())
	}
	fresh := filepath.Join(t.TempDir(), "new.json")
	if err := c.WriteToFile(fresh); err != nil {
		t.Fatalf("write: %v", err)
	}
	if info, err := os.Stat(fresh); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("new file mode %v %v, want 0600", info.Mode().Perm(), err)
	}
}

func TestMaskDSN(t *testing.T) {
	t.Setenv("PGPASSWORD", "")
	cases := []struct {
		dsn    string
		want   string
		secret string
	}{
		{"postgres://pc:s3cret-pw@db:5432/pc?sslmode=disable", "host=db:5432 user=pc database=pc sslmode=disable", "s3cret-pw"},
		{"postgresql://pc@db/pc?password=s3cret-pw&sslmode=require", "host=db:5432 user=pc database=pc sslmode=require", "s3cret-pw"},
		{"host=db user=pc password=s3cret-pw dbname=pc", "host=db:5432 user=pc database=pc sslmode=prefer", "s3cret-pw"},
		{`host=db user=pc password='s3cret pw \' more' dbname=pc sslmode=verify-full`, "host=db:5432 user=pc database=pc sslmode=verify-full", "more"},
		{`host=db user=pc password=abc\ s3cretpart dbname=pc`, "host=db:5432 user=pc database=pc sslmode=prefer", "s3cretpart"},
		{"host=db user=pc PASSWORD = s3cret-pw dbname=pc sslmode=allow", "host=db:5432 user=pc database=pc sslmode=allow", "s3cret-pw"},
		// the passphrase of the client key
		{"postgres://pc@db/pc?sslmode=verify-ca&sslpassword=KEYPASS", "host=db:5432 user=pc database=pc sslmode=verify-ca", "KEYPASS"},
		{"host=/run/postgresql user=pc dbname=pc", "host=/run/postgresql:5432 user=pc database=pc sslmode=unix socket", ""},
		{"host=a.example.com,b.example.com port=5433 user=pc dbname=pc sslmode=require", "host=a.example.com:5433,b.example.com:5433 user=pc database=pc sslmode=require", ""},
		// a ? / or # in the password ends the host part, the digits before it
		// read as a port
		{"postgres://pc:1234?s3cret@db/pc", unparseableDSN, "1234"},
		{"postgres://pc:12/s3cret@db/pc", unparseableDSN, "s3cret"},
		{"postgres://pc:12#s3cret@db/pc", unparseableDSN, "s3cret"},
		// not parseable at all
		{"postgres://pc:s3cret-pw@db:notaport/x", unparseableDSN, "s3cret-pw"},
		{"host=db password=s3cret-pw unterminated", unparseableDSN, "s3cret-pw"},
		{"file:./db.sqlite3", unparseableDSN, ""},
	}
	for _, c := range cases {
		got := MaskDSN(c.dsn)
		if got != c.want {
			t.Errorf("MaskDSN(%q) = %q, want %q", c.dsn, got, c.want)
		}
		if c.secret != "" && strings.Contains(got, c.secret) {
			t.Errorf("MaskDSN(%q) shows %q", c.dsn, c.secret)
		}
	}
}

func TestDisplayDSN(t *testing.T) {
	// a sqlite DSN is shown as it is
	if got := (Database{Engine: DatabaseEngineSQLite, DSN: "file:./db.sqlite3"}).DisplayDSN(); got != "file:./db.sqlite3" {
		t.Fatalf("sqlite display %q", got)
	}
	got := (Database{Engine: DatabaseEnginePostgres, DSN: testPostgresDSN}).DisplayDSN()
	if strings.Contains(got, "s3cret-pw") || !strings.Contains(got, "db.example.com") {
		t.Fatalf("postgres display %q", got)
	}
}

func TestMaskDSNInError(t *testing.T) {
	dsn := "postgres://pc:s3cret-pw@db/pc"
	err := MaskDSNInError(errors.New("failed for postgres://pc:s3cret-pw@db/pc"), dsn)
	if strings.Contains(err.Error(), "s3cret-pw") || !strings.Contains(err.Error(), "failed for host=db:5432") {
		t.Fatalf("dsn kept: %v", err)
	}
	err = MaskDSNInError(errors.New("auth failed, password s3cret-pw"), dsn)
	if err.Error() != "auth failed, password xxxxx" {
		t.Fatalf("password kept: %v", err)
	}
	plain := errors.New("connection refused")
	if got := MaskDSNInError(plain, dsn); got != plain {
		t.Fatalf("an error without the password must be returned as is")
	}
	// the percent encoded form is masked too
	encoded := "postgres://pc:p%40ss%20word@db/pc"
	err = MaskDSNInError(errors.New("bad p%40ss%20word and p%40ss+word"), encoded)
	if strings.Contains(err.Error(), "p%40ss") {
		t.Fatalf("encoded password kept: %v", err)
	}
	// a short password is not replaced inside other words, the text is hidden
	short := "postgres://pc:on@db/pc"
	err = MaskDSNInError(errors.New("connection to server on socket failed"), short)
	if strings.Contains(err.Error(), "socket") || strings.Contains(err.Error(), " on ") {
		t.Fatalf("short password text kept: %v", err)
	}
	if !errors.Is(err, errHiddenDatabaseError) {
		t.Fatalf("want the hidden error, got %v", err)
	}
	// and an error without it stays as is
	refused := errors.New("refused")
	if got := MaskDSNInError(refused, short); got != refused {
		t.Fatalf("an error without the short password must be returned as is")
	}
}

func TestTransportWarning(t *testing.T) {
	cases := []struct {
		dsn  string
		warn string
	}{
		{"postgres://pc@db.example.com/pc?sslmode=disable", "may not use TLS"},
		{"postgres://pc@db.example.com/pc?sslmode=allow", "may not use TLS"},
		{"postgres://pc@db.example.com/pc?sslmode=prefer", "may not use TLS"},
		{"postgres://pc@db.example.com/pc", "may not use TLS"},
		{"postgres://pc@db.example.com/pc?sslmode=require", "does not verify the server certificate"},
		{"postgres://pc@db.example.com/pc?sslmode=verify-ca", "does not verify the server host name"},
		{"postgres://pc@db.example.com/pc?sslmode=verify-full", ""},
		{"postgres://pc@localhost/pc?sslmode=disable", ""},
		{"postgres://pc@127.0.0.1/pc?sslmode=require", ""},
		{"postgres://pc@[::1]/pc?sslmode=disable", ""},
		{"host=/run/postgresql dbname=pc sslmode=disable", ""},
		{"host=localhost,db.example.com dbname=pc sslmode=disable", "may not use TLS"},
		{"host=localhost,db.example.com dbname=pc sslmode=require", "does not verify the server certificate"},
	}
	for _, c := range cases {
		got := Database{Engine: DatabaseEnginePostgres, DSN: c.dsn}.TransportWarning()
		if c.warn == "" && got != "" {
			t.Errorf("%s: warning %q, want none", c.dsn, got)
		}
		if c.warn != "" && !strings.Contains(got, c.warn) {
			t.Errorf("%s: warning %q, want %q", c.dsn, got, c.warn)
		}
	}
	if (Database{Engine: DatabaseEngineSQLite, DSN: "file:./db.sqlite3"}).TransportWarning() != "" {
		t.Error("sqlite never warns")
	}
}

func TestSQLiteRefusesPostgresDSN(t *testing.T) {
	envDSN := "postgres://pc:env-pw@db.example.com/pc?sslmode=verify-full"
	// a postgres DSN in the environment with the sqlite engine is refused
	t.Setenv(EnvDatabaseDSN, envDSN)
	_, err := newDatabaseConfig(t, Database{Engine: DatabaseEngineSQLite, DSN: "file:./db.sqlite3"})
	if !errors.Is(err, ErrDatabaseEngineMismatch) {
		t.Fatalf("want ErrDatabaseEngineMismatch, got %v", err)
	}
	if strings.Contains(err.Error(), "env-pw") || strings.Contains(err.Error(), "db.example.com") {
		t.Fatalf("error shows the DSN: %v", err)
	}
	// a value that is not a postgres DSN is ignored with sqlite
	t.Setenv(EnvDatabaseDSN, "file:./other.sqlite3")
	c, err := newDatabaseConfig(t, Database{Engine: DatabaseEngineSQLite, DSN: "file:./db.sqlite3"})
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	if c.Database().DSN != "file:./db.sqlite3" {
		t.Fatalf("dsn %q, the environment must not apply to sqlite", c.Database().DSN)
	}
	// a postgres DSN in the file with the sqlite engine is refused
	t.Setenv(EnvDatabaseDSN, "")
	for _, dsn := range []string{
		"postgres://pc:file-pw@db/pc",
		"POSTGRESQL://pc@db/pc",
		"host=db user=pc password=file-pw dbname=pc",
		"dbname=pc host=/run/postgresql",
	} {
		_, err := newDatabaseConfig(t, Database{Engine: DatabaseEngineSQLite, DSN: dsn})
		if !errors.Is(err, ErrDatabaseEngineMismatch) {
			t.Errorf("%s: want ErrDatabaseEngineMismatch, got %v", dsn, err)
		}
		if err != nil && strings.Contains(err.Error(), "file-pw") {
			t.Errorf("%s: error shows the password", dsn)
		}
	}
	// ordinary sqlite DSNs still work
	for _, dsn := range []string{"file:./db.sqlite3", "./data/db.sqlite3", "file:/var/lib/pc/db.sqlite3?_busy_timeout=5000"} {
		if _, err := newDatabaseConfig(t, Database{Engine: DatabaseEngineSQLite, DSN: dsn}); err != nil {
			t.Errorf("%s: %v", dsn, err)
		}
	}
}

func TestInvalidDSNHint(t *testing.T) {
	t.Setenv(EnvDatabaseDSN, "")
	missing := filepath.Join(t.TempDir(), "secret-name-ca.pem")
	cases := []struct {
		dsn  string
		hint string
	}{
		{"host=db sslmode=sometimes password=s3cret-pw", "sslmode must be one of"},
		{"postgres://pc:s3cret-pw@db/pc?sslmode=verify-full&sslrootcert=" + missing, "can not be read"},
		{"host=db port=abc password=s3cret-pw", "port must be a number"},
		{"host=db port=99999 password=s3cret-pw", "port must be a number"},
		{"postgres://pc:s3cret-pw@db:notaport/x", "not a valid postgres URL"},
		{"host=db sslmode=require sslcert=/tmp/c.pem password=s3cret-pw", "sslcert and sslkey must be set together"},
	}
	for _, c := range cases {
		_, err := newDatabaseConfig(t, Database{Engine: DatabaseEnginePostgres, DSN: c.dsn})
		if !errors.Is(err, ErrInvalidDatabaseDSN) {
			t.Errorf("%s: want ErrInvalidDatabaseDSN, got %v", c.dsn, err)
			continue
		}
		msg := err.Error()
		if !strings.Contains(msg, c.hint) {
			t.Errorf("%s: error %q, want hint %q", c.dsn, msg, c.hint)
		}
		for _, part := range []string{"s3cret-pw", "secret-name-ca", "sometimes", "notaport", "abc", "99999", "/tmp/c.pem"} {
			if strings.Contains(msg, part) {
				t.Errorf("%s: error shows %q: %s", c.dsn, part, msg)
			}
		}
	}
}

func TestPostgresPoolOfOneRefused(t *testing.T) {
	t.Setenv(EnvDatabaseDSN, "")
	_, err := newDatabaseConfig(t, Database{Engine: DatabaseEnginePostgres, DSN: testPostgresDSN, MaxOpenConns: 1})
	if !errors.Is(err, ErrInvalidDatabasePool) {
		t.Fatalf("want ErrInvalidDatabasePool, got %v", err)
	}
}

// TestPostgresQueryExecMode checks the pgx query modes that bind IN lists as
// one array are accepted and the ones that send parameters without asking
// the server for their types are refused, without showing the DSN
func TestPostgresQueryExecMode(t *testing.T) {
	t.Setenv(EnvDatabaseDSN, "")
	for _, mode := range []string{"", "cache_statement", "cache_describe", "describe_exec"} {
		dsn := testPostgresDSN
		if mode != "" {
			dsn += "&default_query_exec_mode=" + mode
		}
		if _, err := newDatabaseConfig(t, Database{Engine: DatabaseEnginePostgres, DSN: dsn}); err != nil {
			t.Errorf("%q: %v", mode, err)
		}
	}
	for _, dsn := range []string{
		testPostgresDSN + "&default_query_exec_mode=simple_protocol",
		testPostgresDSN + "&default_query_exec_mode=exec",
		"host=db password=s3cret-pw default_query_exec_mode=exec",
	} {
		_, err := newDatabaseConfig(t, Database{Engine: DatabaseEnginePostgres, DSN: dsn})
		if !errors.Is(err, ErrUnsupportedQueryExecMode) {
			t.Errorf("%s: want ErrUnsupportedQueryExecMode, got %v", MaskDSN(dsn), err)
			continue
		}
		msg := err.Error()
		for _, want := range []string{"cache_describe", "describe_exec", "PgBouncer transaction pooling"} {
			if !strings.Contains(msg, want) {
				t.Errorf("error %q does not name %q", msg, want)
			}
		}
		if strings.Contains(msg, "s3cret-pw") || strings.Contains(msg, "db.example.com") {
			t.Errorf("error shows the DSN: %s", msg)
		}
	}
	// the DSN from the environment is checked the same way
	t.Setenv(EnvDatabaseDSN, testPostgresDSN+"&default_query_exec_mode=exec")
	if _, err := newDatabaseConfig(t, Database{Engine: DatabaseEnginePostgres, DSN: testPostgresDSN}); !errors.Is(err, ErrUnsupportedQueryExecMode) {
		t.Errorf("environment DSN: want ErrUnsupportedQueryExecMode, got %v", err)
	}
}

func TestClearDatabaseSecretsFromEnv(t *testing.T) {
	t.Setenv(EnvDatabaseDSN, "")
	t.Setenv(EnvDatabasePasswordFile, "")
	conf := NewProductionDefaultConfig()
	t.Setenv("PGPASSWORD", "pw")
	// sqlite leaves the environment as it is
	ClearDatabaseSecretsFromEnv(conf)
	if os.Getenv("PGPASSWORD") != "pw" {
		t.Fatal("sqlite cleared the environment")
	}
	conf.SetDatabaseEngine(DatabaseEnginePostgres)
	t.Setenv(EnvDatabaseDSN, "postgres://pc:pw@db/pc")
	t.Setenv("PGSSLPASSWORD", "keypass")
	ClearDatabaseSecretsFromEnv(conf)
	for _, key := range []string{"PGPASSWORD", "PGSSLPASSWORD", EnvDatabaseDSN} {
		if _, set := os.LookupEnv(key); set {
			t.Fatalf("%s still set", key)
		}
	}
}
