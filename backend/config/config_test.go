package config

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/go-errors/errors"

	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/file"
	"github.com/phishingclub/phishingclub/file/filemock"
)

const (
	DEFAULT_ADMIN_ADDR          = "127.0.0.1:8002"
	DEFAULT_PHISHING_HTTP_ADDR  = "127.0.0.1:8000"
	DEFAULT_PHISHING_HTTPS_ADDR = "127.0.0.1:8001"
	DEFAULT_ACME_EMAIL          = ""
)

var (
	adminHost           = "phish.test"
	adminTLS            = false
	adminPublicCertPath = fmt.Sprintf(
		"%s/%s",
		data.DefaultAdminCertDir,
		data.DefaultAdminPublicCertFileName,
	)
	adminPrivateCertPath = fmt.Sprintf(
		"%s/%s",
		data.DefaultAdminCertDir,
		data.DefaultAdminPrivateCertFileName,
	)

	configFileOK = []byte(`{
	"administration": {
		"address": "127.0.0.1:4000"
	}
}`)
	configFileEmpty = []byte("{")
	databaseOK      = Database{
		Engine: DefaultAdministrationUseSqlite,
		DSN:    DefaultAdministrationDSN,
	}
)

func newTestConfig() *Config {
	return &Config{
		acme: ACME{
			Email: DEFAULT_ACME_EMAIL,
		},
		tlsCertPath: adminPublicCertPath,
		tlsKeyPath:  adminPrivateCertPath,
		adminNetAddress: net.TCPAddr{
			IP:   net.IPv4(127, 0, 0, 1),
			Port: DefaultDevAdministrationPort,
		},
		phishingHTTPNetAddress: net.TCPAddr{
			IP:   net.IPv4(127, 0, 0, 1),
			Port: DefaultDevHTTPPhishingPort,
		},
		phishingHTTPSNetAddress: net.TCPAddr{
			IP:   net.IPv4(127, 0, 0, 1),
			Port: DefaultDevHTTPSPhishingPort,
		},
		database:   databaseOK,
		fileWriter: &filemock.Writer{},
	}
}

// TestNewConfig checks the addresses, the database engine and the writer
// NewConfig accepts and refuses
func TestNewConfig(t *testing.T) {
	// a DSN in the environment of the developer must not change the result
	t.Setenv(EnvDatabaseDSN, "")
	ipSecurity := IPSecurityConfig{
		AdminAllowed:    defaultAdminAllowed,
		TrustedProxies:  defaultTrustedProxies,
		TrustedIPHeader: DefaultTrustedIPHeader,
	}
	newWith := func(addr string, db Database, w file.Writer) (*Config, error) {
		return NewConfig(
			DEFAULT_ACME_EMAIL, adminHost, adminTLS, adminPublicCertPath, adminPrivateCertPath,
			addr, DEFAULT_PHISHING_HTTP_ADDR, DEFAULT_PHISHING_HTTPS_ADDR,
			db, w, "", "", ipSecurity,
		)
	}

	t.Run("happy path", func(t *testing.T) {
		addr := "127.0.0.1:1234"
		c, err := newWith(addr, databaseOK, &filemock.Writer{})
		if err != nil {
			t.Fatal(err)
		}
		if c.AdminNetAddress() != addr {
			t.Errorf("expected %s but got %s", addr, c.AdminNetAddress())
		}
		if c.database.DSN != databaseOK.DSN {
			t.Errorf("expected %s but got %s", databaseOK.DSN, c.database.DSN)
		}
		if c.database.Engine != databaseOK.Engine {
			t.Errorf("expected %s but got %s", databaseOK.Engine, c.database.Engine)
		}
	})

	invalidDB := func(engine string) Database {
		return Database{Engine: engine, DSN: "file:./data.db?cache=shared&mode=rwc&_fk=1"}
	}
	cases := []struct {
		name   string
		addr   string
		db     Database
		writer file.Writer
		want   error
	}{
		{"invalid administration address and port split", "foobar", databaseOK, &filemock.Writer{}, nil},
		{"invalid administration ip", "999.00.999.999:1234", databaseOK, &filemock.Writer{}, ErrInvalidIP},
		{"invalid administration port", "127.0.0.1:-1", databaseOK, &filemock.Writer{}, ErrInvalidPort},
		{"invalid administration port string", "127.0.0.1:999999999999999999999999999999999999999999", databaseOK, &filemock.Writer{}, nil},
		{"writer with nil", "127.0.0.1:8080", databaseOK, nil, nil},
		// sqlite3 and postgres are the supported engines, names are exact
		{"engine foobar", "127.0.0.1:1234", invalidDB("foobar"), &filemock.Writer{}, ErrInvalidDatabase},
		{"engine postgresql", "127.0.0.1:1234", invalidDB("postgresql"), &filemock.Writer{}, ErrInvalidDatabase},
		{"engine sqlite", "127.0.0.1:1234", invalidDB("sqlite"), &filemock.Writer{}, ErrInvalidDatabase},
		{"engine Postgres", "127.0.0.1:1234", invalidDB("Postgres"), &filemock.Writer{}, ErrInvalidDatabase},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := newWith(tc.addr, tc.db, tc.writer)
			if err == nil {
				t.Fatal("expected an error")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("expected %s but got %v", tc.want, err)
			}
		})
	}
}

func TestSetFileWriter(t *testing.T) {
	if err := newTestConfig().SetFileWriter(nil); err == nil {
		t.Error("expected error from nil writer")
	}
}

func TestWriteToFile(t *testing.T) {
	filepath := "./testFile"
	c := newTestConfig()
	m := filemock.Writer{}
	dto := c.ToDTO()
	conf, err := json.MarshalIndent(dto, "", "  ")
	if err != nil {
		t.Error(err)
		return
	}
	m.
		On("Write", filepath, conf, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, os.FileMode(0600)).
		Return(0, nil)
	err = c.SetFileWriter(&m)
	if err != nil {
		t.Error(err)
		return
	}
	err = c.WriteToFile(filepath)
	if err != nil {
		t.Error(err)
		return
	}
}

func TestNewDTOFromFile(t *testing.T) {
	const path = "config.json"
	dto, err := NewDTOFromFile(fstest.MapFS{path: {Data: configFileOK}}, path)
	if err != nil {
		t.Fatal(err)
	}
	if dto.AdministrationServer.Address != "127.0.0.1:4000" {
		t.Errorf("Expected %s Got %s", "127.0.0.1:4000", dto.AdministrationServer.Address)
	}
	if _, err := NewDTOFromFile(fstest.MapFS{}, path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file: expected %s but got %v", fs.ErrNotExist, err)
	}
	if _, err := NewDTOFromFile(fstest.MapFS{path: {Data: configFileEmpty}}, path); err == nil {
		t.Error("expected error from invalid file contents")
	}
}

func TestWriteToFileRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "config.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := NewDevDefaultConfig().WriteToFile(link); err == nil {
		t.Fatal("wrote through a symlink")
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	content, _ := os.ReadFile(target)
	if info.Mode().Perm() != 0o644 || string(content) != "keep" {
		t.Fatalf("target changed: %o %q", info.Mode().Perm(), content)
	}
}

// TestWriteToFileRefusesFIFO checks a FIFO in place of the config is refused
// without blocking: without a reader the open fails, with a reader the file
// is not regular
func TestWriteToFileRefusesFIFO(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	write := func(want string) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- NewDevDefaultConfig().WriteToFile(path) }()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("FIFO config: %v, want %q", err, want)
			}
		case <-time.After(5 * time.Second):
			// let the write go on so the test can end
			if f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
				_ = f.Close()
			}
			t.Fatal("the write blocked on a FIFO")
		}
	}
	write("no such device or address")
	reader, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	write("not a regular file")
}

// TestFromDTOWithPasswordReader checks the given reader reads the password
// file, with the path NewConfig picks
func TestFromDTOWithPasswordReader(t *testing.T) {
	t.Setenv(EnvDatabaseDSN, "")
	t.Setenv(EnvDatabasePasswordFile, "")
	dto := NewProductionDefaultConfig().ToDTO()
	dto.Database.Engine = DatabaseEnginePostgres
	dto.Database.DSN = "postgres://pc@localhost/pc"
	dto.Database.PasswordFile = "/the/config/file"
	asked := []string{}
	read := func(path string) (string, error) {
		asked = append(asked, path)
		return "from-reader", nil
	}
	conf, err := FromDTOWithPasswordReader(dto, read)
	if err != nil {
		t.Fatal(err)
	}
	if dsnPassword(conf.Database().DSN) != "from-reader" || len(asked) != 1 || asked[0] != "/the/config/file" {
		t.Fatalf("reader not used: %v", asked)
	}
	t.Setenv(EnvDatabasePasswordFile, "/the/env/file")
	asked = nil
	if _, err := FromDTOWithPasswordReader(dto, read); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != "/the/env/file" {
		t.Fatalf("env file not passed: %v", asked)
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
