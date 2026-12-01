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
)

// readReportedCSV runs readReportedCSVUpload on an uploaded file named
// reported.csv with the given content
func readReportedCSV(t *testing.T, content string) ([]service.ReportedCSVRow, []service.ImportTextIssue, bool, int) {
	t.Helper()
	body := &bytes.Buffer{}
	mw := multipart.NewWriter(body)
	fw, err := mw.CreateFormFile("file", "reported.csv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write([]byte(content)); err != nil {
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
	return rows, notUTF8, ok, rec.Code
}

// reportedCSVUpload reads a file of the given number of data rows
func reportedCSVUpload(t *testing.T, dataRows int) (int, bool, int) {
	t.Helper()
	rows, _, ok, code := readReportedCSV(t, "email\n"+strings.Repeat("a@example.com\n", dataRows))
	return len(rows), ok, code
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
