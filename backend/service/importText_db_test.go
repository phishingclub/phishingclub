package service

import (
	"archive/zip"
	"bytes"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/registry"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"go.uber.org/zap/zapcore"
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

// textCheckedFetch answers a fetch from a fixed set of packages the way
// fetchPackage answers from a Bait Box: a package packageTextErr refuses
// comes back together with a packageTextError
func textCheckedFetch(pkgs ...*registry.VerifiedPackage) func(string) (*registry.VerifiedPackage, error) {
	inner := fetchFrom(pkgs...)
	return func(id string) (*registry.VerifiedPackage, error) {
		p, err := inner(id)
		if err != nil {
			return nil, err
		}
		return textChecked(p)
	}
}

// TestBundleReusesPackageWithBadText installs a page package with a variable
// default while its text is clean. Its author then publishes a version with a
// Latin-1 page. A bundle that reuses the installed package, with a campaign
// template naming its page, still installs and updates on both engines, and
// the manifest of the reused package is still read for its variable
// defaults: the reused package is only read, never written. A bundle that
// would install such a package is refused on postgres naming the file, and
// installs on sqlite.
func TestBundleReusesPackageWithBadText(t *testing.T) {
	h := newRegFixture(t)
	h.withUpdateDeps("ns/unused")
	regID := uuid.New()
	def := "A page"
	pageVar := []registry.Variable{{Name: "PAGE", Type: "text", Default: &def}}
	clean := typedPackage("ns/a", "page", "1.0.0", pageYAML("A page", "a.html"),
		map[string]string{"a.html": "<p>a</p>"})
	clean.Manifest.Variables = pageVar
	h.install(&regID, "ns/a", nil, textCheckedFetch(clean))
	pageID, ok := h.pageIDByName("A page")
	if !ok {
		t.Fatal("page of ns/a not created")
	}
	latin := typedPackage("ns/a", "page", "1.1.0", pageYAML("A page", "a.html"),
		map[string]string{"a.html": "<p>caf\xe9</p>"})
	latin.Manifest.Variables = pageVar

	// install: the bundle reuses ns/a, the Bait Box has the Latin-1 version
	v1 := typedPackage("ns/bundle", "bundle", "1.0.0", kitYAML("A page"), nil, "ns/a")
	plan, err := h.s.planInstall(h.ctx, &regID, "ns", "bundle", nil, nil, newPackageCache(textCheckedFetch(v1, latin)).get)
	if err != nil {
		t.Fatalf("plan bundle reusing ns/a: %v", err)
	}
	ae := NewAuditEvent("Registry.Install", h.session)
	if _, err := h.s.applyInstall(h.ctx, h.session, ae, &regID, plan, nil); err != nil {
		t.Fatalf("install bundle reusing ns/a: %v", err)
	}
	bundle := h.installed(&regID, "ns/bundle")
	assertLanding := func(step string) {
		t.Helper()
		var ctID *uuid.UUID
		all, _ := h.s.RegistryRepository.GetInstalledResourcesByPackage(h.ctx, bundle.ID)
		for _, r := range all {
			if r.ResourceType == "campaigntemplate" {
				ctID = r.ResourceID
			}
		}
		if ctID == nil {
			t.Fatalf("%s: no campaign template", step)
		}
		ct, err := h.s.CampaignTemplateRepository.GetByID(h.ctx, ctID, &repository.CampaignTemplateOption{})
		if err != nil {
			t.Fatalf("%s: template: %v", step, err)
		}
		if lp, lerr := ct.LandingPageID.Get(); lerr != nil || lp.String() != pageID.String() {
			t.Fatalf("%s: template not wired to the page of ns/a", step)
		}
	}
	assertLanding("install")
	// the reused package keeps its installed content, and its manifest is read
	// for the variable defaults although the version on the Bait Box has bad text
	if got := h.pageContent(pageID); got != "<p>a</p>" {
		t.Fatalf("the reused page was written: %q", got)
	}
	aIP := h.installed(&regID, "ns/a")
	mv, err := h.s.memberVarsFor(h.ctx, newPackageCache(textCheckedFetch(latin)).get, []*uuid.UUID{aIP.ID})
	if err != nil || mv["PAGE"] != "A page" {
		t.Fatalf("member values of ns/a: %v %v", mv, err)
	}
	if p, err := newPackageCache(textCheckedFetch(latin)).getManifest("ns/a"); err != nil || p == nil || p.Manifest == nil {
		t.Fatalf("manifest of ns/a: %v", err)
	}

	// update: the new bundle version changes its template, so the references
	// are checked again, with ns/a read for its manifest only
	v2 := typedPackage("ns/bundle", "bundle", "2.0.0",
		kitYAML("A page")+"    afterLandingPage: A page\n", nil, "ns/a")
	cache := newPackageCache(textCheckedFetch(v2, latin))
	if err := h.s.prefetchUpdate(h.ctx, bundle, v2, cache); err != nil {
		t.Fatalf("prefetch: %v", err)
	}
	cache.offline = true
	if _, _, err := h.apply(bundle, v2, cache.get); err != nil {
		t.Fatalf("update bundle reusing ns/a: %v", err)
	}
	if got := h.installed(&regID, "ns/bundle").Version; got != "2.0.0" {
		t.Fatalf("bundle version = %s", got)
	}
	assertLanding("update")

	// a bundle that would install a package with bad text
	d := typedPackage("ns/d", "page", "1.0.0", pageYAML("D page", "d.html"),
		map[string]string{"d.html": "<p>caf\xe9</p>"})
	other := typedPackage("ns/other", "bundle", "1.0.0", "", nil, "ns/d")
	_, err = h.s.planInstall(h.ctx, &regID, "ns", "other", nil, nil, newPackageCache(textCheckedFetch(other, d)).get)
	if !testdb.IsPostgres() {
		if err != nil {
			t.Fatalf("sqlite install of a bundle writing ns/d: %v", err)
		}
		return
	}
	if !isValidationError(err) || !strings.Contains(err.Error(),
		`file "content/main/d.html" of package ns/d is not UTF-8, save it as UTF-8 and publish the package again`) {
		t.Fatalf("postgres install of a bundle writing ns/d: want the not UTF-8 error, got %v", err)
	}
}

// TestReportedCSVNotUTF8AfterAuthorization checks a reported CSV upload with
// a row that is not UTF-8: a company user gets the authorization error on
// both engines, and an authorized user gets the not UTF-8 refusal on
// postgres, written to the audit log as failed. sqlite imports as before.
func TestReportedCSVNotUTF8AfterAuthorization(t *testing.T) {
	issues := []ImportTextIssue{{File: "reported.csv", Line: 3}}
	const want = `file "reported.csv" line 3 is not UTF-8, save it as UTF-8 and import again`

	t.Run("campaign", func(t *testing.T) {
		f := newReportInboxFixture(t)
		logger, buf := bufferLogger(zapcore.InfoLevel)
		f.svc.CampaignService.AuditLogger = logger
		camp := f.campaign(&f.c1, false)
		rows := []ReportedCSVRow{{Line: 2, Fields: []string{"alice@c1.example", "2024-03-05"}}}
		_, err := f.svc.CampaignService.ProcessReportedCSV(
			f.ctx, sessionWithRole(data.RoleCompanyUser), &camp, []string{"e", "d"}, rows, 0, 1, issues,
		)
		if !errors.Is(err, errs.ErrAuthorizationFailed) {
			t.Fatalf("company user: want the authorization error, got %v", err)
		}
		_, err = f.svc.CampaignService.ProcessReportedCSV(
			f.ctx, sessionWithRole(data.RoleSuperAdministrator), &camp, []string{"e", "d"}, rows, 0, 1, issues,
		)
		checkReportedNotUTF8(t, err, buf.String(), "Campaign.ProcessReportedCSV", want)
	})

	t.Run("program", func(t *testing.T) {
		p := newProgramServiceTest(t)
		logger, buf := bufferLogger(zapcore.InfoLevel)
		p.svc.AuditLogger = logger
		programID := p.program(model.ProgramLoopComplete)
		header, rows := reportedRows([][]string{{"email"}, {"alice@example.com"}})
		_, err := p.svc.ProcessReportedCSV(p.ctx, unauthorizedSession(t), &programID, header, rows, 0, -1, issues)
		if !errors.Is(err, errs.ErrAuthorizationFailed) {
			t.Fatalf("company user: want the authorization error, got %v", err)
		}
		_, err = p.svc.ProcessReportedCSV(p.ctx, authorizedSession(t), &programID, header, rows, 0, -1, issues)
		checkReportedNotUTF8(t, err, buf.String(), "Program.ReportedCSV", want)
	})
}

// checkReportedNotUTF8 checks the result of an authorized reported CSV upload
// with a row that is not UTF-8
func checkReportedNotUTF8(t *testing.T, err error, audit, event, want string) {
	t.Helper()
	if strings.Count(audit, `"result":"denied"`) != 1 {
		t.Fatalf("the refused company user was not audited as denied: %s", audit)
	}
	if !testdb.IsPostgres() {
		if err != nil && strings.Contains(err.Error(), "UTF-8") {
			t.Fatalf("sqlite refused the upload: %v", err)
		}
		return
	}
	if !isValidationError(err) || err.Error() != want {
		t.Fatalf("authorized upload: want %q, got %v", want, err)
	}
	if !strings.Contains(audit, `"name":"`+event+`"`) || !strings.Contains(audit, `"result":"failed"`) {
		t.Fatalf("the refusal was not audited as failed: %s", audit)
	}
}
