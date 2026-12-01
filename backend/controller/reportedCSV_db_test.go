package controller

import (
	"testing"

	"github.com/phishingclub/phishingclub/service"
	"github.com/phishingclub/phishingclub/testdb"
)

// TestReadReportedCSVUploadNotUTF8 checks a reported CSV with a Latin-1 line
// is read with the file and line of that row on postgres, for the service to
// refuse after its authorization check, and read as before on sqlite
func TestReadReportedCSVUploadNotUTF8(t *testing.T) {
	// opens the engine of the run, the check follows it
	if _, err := testdb.Open(t, t.TempDir()+"/engine.db"); err != nil {
		t.Fatal(err)
	}
	rows, notUTF8, ok, _ := readReportedCSV(t, "email,name\na@example.com,Ann\nb@example.com,S\xf8ren\nc@example.com,J\xf8rn\n")
	if !ok || len(rows) != 3 || rows[1].Fields[1] != "S\xf8ren" {
		t.Fatalf("the file is read whole, got ok=%v rows=%v", ok, rows)
	}
	if !testdb.IsPostgres() {
		if len(notUTF8) != 0 {
			t.Fatalf("sqlite reported a row that is not UTF-8: %v", notUTF8)
		}
		return
	}
	if len(notUTF8) != 1 || notUTF8[0] != (service.ImportTextIssue{File: "reported.csv", Line: 3}) {
		t.Fatalf("postgres must name the first row that is not UTF-8, got %v", notUTF8)
	}
}
