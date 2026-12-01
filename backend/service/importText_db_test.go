package service

import (
	"archive/zip"
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/registry"
	"github.com/phishingclub/phishingclub/testdb"
)

// zipBytes packs files into a zip archive
func zipBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestTemplateZipNotUTF8 imports a template zip with a clean page, a page in
// Latin-1 and a data.yaml with a NUL escape. On postgres the two bad files are
// refused with an error naming the file and the clean page is imported. On
// sqlite all three pages are imported as they are.
func TestTemplateZipNotUTF8(t *testing.T) {
	h := newRegFixture(t)
	im := &Import{Common: h.s.Common, Page: h.s.Page, PageRepository: h.s.PageRepository}
	gin.SetMode(gin.TestMode)
	g, _ := gin.CreateTestContext(httptest.NewRecorder())
	g.Request = httptest.NewRequest("POST", "/", nil)

	latin := "<html>caf\xe9</html>"
	summary, err := im.importFromBytes(g, h.session, zipBytes(t, map[string]string{
		"t1/data.yaml":  "name: t1\npages:\n  - name: Good\n    file: good.html\n  - name: Latin\n    file: latin.html\n",
		"t1/good.html":  "<html>good</html>",
		"t1/latin.html": latin,
		"t2/data.yaml":  "name: \"t2\\0\"\npages:\n  - name: Other\n    file: other.html\n",
		"t2/other.html": "<html>other</html>",
	}), false, nil)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	_, latinStored := h.pageIDByName("Latin")
	_, otherStored := h.pageIDByName("Other")
	if _, ok := h.pageIDByName("Good"); !ok {
		t.Fatal("the clean page was not imported")
	}
	if !testdb.IsPostgres() {
		if summary.PagesCreated != 3 || !latinStored || !otherStored || len(summary.Errors) != 0 {
			t.Fatalf("sqlite imports every page: %+v", summary)
		}
		id, _ := h.pageIDByName("Latin")
		if got := h.pageContent(id); got != latin {
			t.Fatalf("sqlite stored %q, want the bytes as they are", got)
		}
		return
	}
	if summary.PagesCreated != 1 || latinStored || otherStored {
		t.Fatalf("postgres imported a file that is not UTF-8: %+v", summary)
	}
	if len(summary.PagesErrorsList) != 1 ||
		summary.PagesErrorsList[0].Message != `file "t1/latin.html" is not UTF-8, save it as UTF-8 and import again` {
		t.Fatalf("page errors %+v", summary.PagesErrorsList)
	}
	if len(summary.Errors) != 1 ||
		summary.Errors[0].Message != `file "t2/data.yaml" is not UTF-8, save it as UTF-8 and import again` {
		t.Fatalf("data.yaml errors %+v", summary.Errors)
	}
}

// TestImportTextHelpers checks the CSV row and client reported checks: on
// postgres they name the file and line, on sqlite they refuse nothing
func TestImportTextHelpers(t *testing.T) {
	_ = newRegFixture(t)
	// rowErr is the error the service gives for the issue of one CSV row
	rowErr := func(line int, fields ...string) error {
		issue := ImportTextRowIssue("reported.csv", line, fields)
		if issue == nil {
			return nil
		}
		return importTextIssuesErr([]ImportTextIssue{*issue})
	}
	nulErr := rowErr(3, "a\x00b")
	cleanErr := rowErr(2, "Søren", "café")
	latinErr := rowErr(7, "a@example.com", "S\xf8ren")
	issueErr := importTextIssuesErr([]ImportTextIssue{{File: "people.csv", Line: 12}})
	if cleanErr != nil || importTextIssuesErr(nil) != nil {
		t.Fatalf("clean text refused: %v", cleanErr)
	}
	if !testdb.IsPostgres() {
		if latinErr != nil || nulErr != nil || issueErr != nil {
			t.Fatalf("sqlite refused text: %v %v %v", latinErr, nulErr, issueErr)
		}
		return
	}
	for _, c := range []struct {
		err  error
		want string
	}{
		{latinErr, `file "reported.csv" line 7 is not UTF-8, save it as UTF-8 and import again`},
		{nulErr, `file "reported.csv" line 3 is not UTF-8, save it as UTF-8 and import again`},
		{issueErr, `file "people.csv" line 12 is not UTF-8, save it as UTF-8 and import again`},
	} {
		if c.err == nil || c.err.Error() != c.want {
			t.Errorf("got %v, want %s", c.err, c.want)
		}
	}
}

// TestRecipientImportNotUTF8 checks a recipient import whose file the
// browser found not UTF-8 is refused on postgres before anything is saved,
// and imports as before on sqlite
func TestRecipientImportNotUTF8(t *testing.T) {
	f := newPoolFixture(t)
	svc := f.recipientService()
	rows := []*model.Recipient{recipientWithLanguage("a@utf8.test", "")}
	issues := []ImportTextIssue{{File: "people.csv", Line: 4}}
	result, err := svc.Import(f.ctx, f.session, rows, false, nil, issues)
	if !testdb.IsPostgres() {
		if err != nil || result.Summary.Created != 1 {
			t.Fatalf("sqlite import: %v %+v", err, result)
		}
		return
	}
	if !isValidationError(err) ||
		err.Error() != `file "people.csv" line 4 is not UTF-8, save it as UTF-8 and import again` {
		t.Fatalf("postgres import: want the not UTF-8 error, got %v", err)
	}
	var n int64
	if err := f.db.Model(&database.Recipient{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("recipients saved after the refusal: %d %v", n, err)
	}
}

// TestPackageTextNotUTF8 checks the Bait Box check: a page file in Latin-1 or a
// NUL escape in data.yaml refuses the package on postgres, naming the file; an
// attachment, stored as a file, is not checked; sqlite refuses nothing
func TestPackageTextNotUTF8(t *testing.T) {
	_ = newRegFixture(t)
	pkg := func(dataYAML string, files map[string]string) *registry.VerifiedPackage {
		return yamlPackage("acme/text", "1.0.0", dataYAML, files)
	}
	latinPage := pkg("pages:\n  - name: Login\n    file: index.html\n",
		map[string]string{"index.html": "<html>caf\xe9</html>"})
	nulName := pkg("pages:\n  - name: \"Login\\0\"\n    file: index.html\n",
		map[string]string{"index.html": "<html>ok</html>"})
	binaryAttachment := pkg(
		"emails:\n  - name: Invoice\n    file: email.html\n    attachments:\n      - name: scan.jpg\n        file: scan.jpg\n",
		map[string]string{"email.html": "<html>mail</html>", "scan.jpg": "\xff\xd8\xff\xe0\x00\x10JFIF"})
	clean := pkg("pages:\n  - name: Login\n    file: index.html\n",
		map[string]string{"index.html": "<html>Søren</html>"})

	if err := packageTextErr(binaryAttachment); err != nil {
		t.Fatalf("a binary attachment was checked as text: %v", err)
	}
	if err := packageTextErr(clean); err != nil {
		t.Fatalf("clean package refused: %v", err)
	}
	latinErr, nulErr := packageTextErr(latinPage), packageTextErr(nulName)
	if !testdb.IsPostgres() {
		if latinErr != nil || nulErr != nil {
			t.Fatalf("sqlite refused a package: %v %v", latinErr, nulErr)
		}
		return
	}
	want := `file "content/main/index.html" of package acme/text is not UTF-8, save it as UTF-8 and publish the package again`
	if latinErr == nil || latinErr.Error() != want {
		t.Errorf("latin page: got %v, want %s", latinErr, want)
	}
	want = `file "content/main/data.yaml" of package acme/text is not UTF-8, save it as UTF-8 and publish the package again`
	if nulErr == nil || nulErr.Error() != want {
		t.Errorf("NUL in data.yaml: got %v, want %s", nulErr, want)
	}
}

// TestInstallPackageNotUTF8 installs a package with a Latin-1 page through a
// Bait Box: postgres refuses it naming the file and installs nothing, sqlite
// installs it with the bytes as they are
func TestInstallPackageNotUTF8(t *testing.T) {
	h := newOwnershipFixture(t)
	if err := h.db.AutoMigrate(&database.InstalledPackageMember{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	srv := fakeRegistry(t, map[string]fakeArchive{
		"acme/latin": buildFakeArchive(t, "acme/latin", "page", nil, map[string]string{
			"content/login/data.yaml":  "pages:\n  - name: Latin Login\n    file: index.html\n",
			"content/login/index.html": "<html>caf\xe9</html>",
		}),
	})
	regID, err := h.s.RegistryRepository.InsertRegistry(
		h.ctx, &database.Registry{Name: "fake", URL: srv.URL, InsecureTLS: true},
	)
	if err != nil {
		t.Fatalf("insert registry: %v", err)
	}
	_, err = h.s.Install(h.ctx, h.session, regID, "acme", "latin", nil, nil)
	_, stored := h.pageIDByName("Latin Login")
	if !testdb.IsPostgres() {
		if err != nil || !stored {
			t.Fatalf("sqlite install: %v, page stored %v", err, stored)
		}
		return
	}
	if !isValidationError(err) || !strings.Contains(err.Error(),
		`file "content/login/index.html" of package acme/latin is not UTF-8, save it as UTF-8 and publish the package again`) {
		t.Fatalf("postgres install: want the not UTF-8 error, got %v", err)
	}
	if stored || h.isInstalled(regID, "acme/latin") {
		t.Fatal("postgres installed a package that is not UTF-8")
	}
}
