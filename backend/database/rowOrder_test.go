package database

import (
	"testing"

	"github.com/phishingclub/phishingclub/testdb"
)

// TestRowOrderDDLMatchesTestdb checks the seq column and indexes the test
// helper adds are the ones the migration adds
func TestRowOrderDDLMatchesTestdb(t *testing.T) {
	if len(rowOrderColumnDDL) != len(testdb.RowOrderColumnDDL) {
		t.Fatalf("migration has %d seq tables, test helper %d", len(rowOrderColumnDDL), len(testdb.RowOrderColumnDDL))
	}
	for table, ddl := range rowOrderColumnDDL {
		if testdb.RowOrderColumnDDL[table] != ddl {
			t.Errorf("seq ddl of %s differs from the test helper", table)
		}
		want := testdb.RowOrderIndexDDL[table]
		if len(rowOrderIndexes[table]) != len(want) {
			t.Errorf("migration has %d seq indexes on %s, test helper %d", len(rowOrderIndexes[table]), table, len(want))
		}
		for i, idx := range rowOrderIndexes[table] {
			if err := idx.validate(); err != nil {
				t.Error(err)
			}
			if idx.createPostgres != "" {
				t.Errorf("seq index %s has a postgres only create, the test helper reads create", idx.name)
			}
			if i < len(want) && want[i] != idx.create {
				t.Errorf("seq index %s ddl differs from the test helper", idx.name)
			}
		}
	}
}
