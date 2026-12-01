package repository

import (
	"os"
	"testing"

	"github.com/phishingclub/phishingclub/testdb"
)

// TestMain drops the template databases of the tests on postgres, see
// testdb.OpenMigrated
func TestMain(m *testing.M) {
	code := m.Run()
	testdb.DropTemplates()
	os.Exit(code)
}
