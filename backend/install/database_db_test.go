package install

import (
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/phishingclub/phishingclub/config"
	"github.com/phishingclub/phishingclub/testdb"
)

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
