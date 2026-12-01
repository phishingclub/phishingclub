package controller

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/phishingclub/phishingclub/api"
	"github.com/phishingclub/phishingclub/service"
	"github.com/phishingclub/phishingclub/testdb"
)

// reportedCSVUpload runs readReportedCSVUpload on a file of the given rows
func reportedCSVUpload(t *testing.T, dataRows int) (int, bool, int) {
	t.Helper()
	var csvBody strings.Builder
	csvBody.WriteString("email\n")
	for i := 0; i < dataRows; i++ {
		csvBody.WriteString("a@example.com\n")
	}
	body := &bytes.Buffer{}
	mw := multipart.NewWriter(body)
	fw, err := mw.CreateFormFile("file", "reported.csv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write([]byte(csvBody.String())); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	g, _ := gin.CreateTestContext(rec)
	g.Request = httptest.NewRequest(http.MethodPost, "/", body)
	g.Request.Header.Set("Content-Type", mw.FormDataContentType())
	_, rows, _, ok := readReportedCSVUpload(g, api.NewJSONResponseHandler())
	return len(rows), ok, rec.Code
}

func TestReadReportedCSVUploadRowCap(t *testing.T) {
	n, ok, _ := reportedCSVUpload(t, service.ReportedCSVMaxRows)
	if !ok || n != service.ReportedCSVMaxRows {
		t.Fatalf("a file at the row cap must be read, got ok=%v rows=%d", ok, n)
	}
	n, ok, code := reportedCSVUpload(t, service.ReportedCSVMaxRows+1)
	if ok || n != 0 {
		t.Fatalf("a file over the row cap must be refused, got ok=%v rows=%d", ok, n)
	}
	if code != http.StatusBadRequest {
		t.Fatalf("expected 400 for a file over the row cap, got %d", code)
	}
}

// TestReadReportedCSVUploadNotUTF8 checks a reported CSV with a Latin-1 line
// is read with the file and line of that row on postgres, for the service to
// refuse after its authorization check, and read as before on sqlite
func TestReadReportedCSVUploadNotUTF8(t *testing.T) {
	// opens the engine of the run, the check follows it
	if _, err := testdb.Open(t, t.TempDir()+"/engine.db"); err != nil {
		t.Fatal(err)
	}
	body := &bytes.Buffer{}
	mw := multipart.NewWriter(body)
	fw, err := mw.CreateFormFile("file", "reported.csv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write([]byte("email,name\na@example.com,Ann\nb@example.com,S\xf8ren\nc@example.com,J\xf8rn\n")); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	g, _ := gin.CreateTestContext(rec)
	g.Request = httptest.NewRequest(http.MethodPost, "/", body)
	g.Request.Header.Set("Content-Type", mw.FormDataContentType())
	_, rows, notUTF8, ok := readReportedCSVUpload(g, api.NewJSONResponseHandler())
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
