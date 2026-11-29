package install

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/phishingclub/phishingclub/config"
)

// connectionTestTimeout bounds the postgres connection test
const connectionTestTimeout = 15 * time.Second

// applyDatabaseConfig checks the engine, DSN and password from the installer
// and sets them on the config. The password is added to the DSN.
func applyDatabaseConfig(conf *config.Config, engine, dsn, password string) error {
	engine = strings.ToLower(strings.TrimSpace(engine))
	dsn = strings.TrimSpace(dsn)
	switch engine {
	case config.DatabaseEngineSQLite:
		if password != "" {
			return errors.New("the database password is only used with postgres")
		}
	case config.DatabaseEnginePostgres:
		if dsn == "" || dsn == config.DefaultAdministrationDSN {
			return errors.New("postgres needs a DSN, for example postgres://phishingclub@localhost:5432/phishingclub?sslmode=verify-full")
		}
		// checked before the password is added, for the hints on a DSN
		// that can not be read
		raw := conf.Database()
		raw.Engine = engine
		raw.DSN = dsn
		if err := raw.Validate(); err != nil {
			return err
		}
		withPw, err := dsnWithPassword(dsn, password)
		if err != nil {
			return err
		}
		dsn = withPw
	default:
		return fmt.Errorf("invalid database engine: use %s or %s", config.DatabaseEngineSQLite, config.DatabaseEnginePostgres)
	}
	d := conf.Database()
	d.Engine = engine
	d.DSN = dsn
	if err := d.Validate(); err != nil {
		return err
	}
	conf.SetDatabaseEngine(engine)
	conf.SetDatabaseDSN(dsn)
	return nil
}

// dsnWithPassword adds the password to a postgres URL or key value DSN, see
// config.DSNWithPassword
func dsnWithPassword(dsn, password string) (string, error) {
	return config.DSNWithPassword(dsn, password)
}

// testDatabaseConnection connects to postgres once and returns the server
// version. The error never holds the password.
func testDatabaseConnection(d config.Database) (string, error) {
	cfg, err := pgx.ParseConfig(d.DSN)
	if err != nil {
		return "", config.ErrInvalidDatabaseDSN
	}
	ctx, cancel := context.WithTimeout(context.Background(), connectionTestTimeout)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return "", config.MaskDSNInError(err, d.DSN)
	}
	defer conn.Close(context.Background())
	var version string
	if err := conn.QueryRow(ctx, "SHOW server_version").Scan(&version); err != nil {
		return "", config.MaskDSNInError(err, d.DSN)
	}
	return version, nil
}

// checkDatabase prints the transport warning and tests the postgres
// connection. When the test fails and ask is set, the operator can go on,
// as a database that trusts the service user by peer login refuses root.
// Without ask a failed test only prints a warning.
func checkDatabase(conf *config.Config, ask bool, in io.Reader) error {
	if !usesPostgres(conf) {
		return nil
	}
	d := conf.Database()
	if w := d.TransportWarning(); w != "" {
		fmt.Printf("Warning: %s\n", w)
	}
	fmt.Printf("Testing the database connection to %s\n", d.DisplayDSN())
	version, err := testDatabaseConnection(d)
	if err == nil {
		fmt.Printf("Connected to PostgreSQL %s\n", version)
		return nil
	}
	fmt.Printf("Database connection failed: %s\n", err)
	if !ask {
		fmt.Println("Warning: continuing, the service will not start until the database can be reached")
		return nil
	}
	fmt.Print("Continue anyway? Type 'yes' to continue: ")
	answer, _ := bufio.NewReader(in).ReadString('\n')
	if strings.TrimSpace(strings.ToLower(answer)) != "yes" {
		return errors.New("database connection test failed")
	}
	return nil
}

// installedConfig reads the config file in the install directory, nil when
// there is none
func installedConfig() (*config.Config, error) {
	path := filepath.Join(installDir, "config.json")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	dto, err := config.NewDTOFromFile(os.DirFS(installDir), "config.json")
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", path, err)
	}
	conf, err := config.FromDTO(dto)
	if err != nil {
		return nil, fmt.Errorf("invalid config %s: %w", path, err)
	}
	return conf, nil
}

// usesPostgres is true when the config runs on postgres
func usesPostgres(conf *config.Config) bool {
	return conf != nil && conf.Database().Engine == config.DatabaseEnginePostgres
}
