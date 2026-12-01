package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/registry"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"go.uber.org/zap/zapcore"
)

// TestUpdateDeclaredNULPageName updates a package to a version that adds a
// page whose name holds a NUL (a YAML "\0" escape) and a campaign template
// naming it. The plan finds the page among the names the version declares on
// both engines, and the template is wired to it.
func TestUpdateDeclaredNULPageName(t *testing.T) {
	h := newRegFixture(t)
	ip := h.withUpdateDeps("ns/kit")
	pkg, docs := pageDocs("Login", "login.html", "<html>v1</html>")
	if _, err := h.reconcile(pkg, docs, nil); err != nil {
		t.Fatalf("install: %v", err)
	}
	v2 := yamlPackage("ns/kit", "1.1.0", `
pages:
  - name: Login
    file: login.html
  - name: "Portal\0"
    file: portal.html
campaignTemplates:
  - name: Kit
    landingPage: "Portal\0"
`, map[string]string{"login.html": "<html>v1</html>", "portal.html": "<html>portal</html>"})
	if _, _, err := h.apply(ip, v2, nil); err != nil {
		t.Fatalf("update adding a page with a NUL in its name: %v", err)
	}
	portalID, ok := h.pageIDByName("Portal\x00")
	if !ok {
		t.Fatal("page Portal not created")
	}
	rows := h.campaignTemplateRows()
	if len(rows) != 1 {
		t.Fatalf("campaign template rows = %d", len(rows))
	}
	ct, err := h.s.CampaignTemplateRepository.GetByID(h.ctx, rows[0].ResourceID, &repository.CampaignTemplateOption{})
	if err != nil {
		t.Fatalf("template: %v", err)
	}
	if lp, lerr := ct.LandingPageID.Get(); lerr != nil || lp.String() != portalID.String() {
		t.Fatal("template not wired to the new page")
	}
}

// TestUpdateDeclaredNULOAuthProvider updates an api sender package to a
// version that adds an oauth provider whose name holds a NUL and a sender
// naming it. The plan finds the provider among the names the version
// declares on both engines, and the sender is bound to it.
func TestUpdateDeclaredNULOAuthProvider(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	regID := uuid.New()
	ip := h.install(&regID, "ns/graph", nil, fetchFrom(oauthSenderPackage()))
	v2 := typedPackage("ns/graph", "apisender", "1.1.0",
		oauthProviderYAML("Graph", `"Graph\0Two"`)+graphSenderYAML("Graph")+`  - name: Graph Sender Two
    requestMethod: POST
    requestURL: https://graph.example.test/send
    requestBody: "{}"
    expectedResponseStatusCode: 202
    oauthProvider: "Graph\0Two"
`, nil)
	if _, _, err := h.apply(ip, v2, fetchFrom(v2)); err != nil {
		t.Fatalf("update adding an oauth provider with a NUL in its name: %v", err)
	}
	twoID, err := h.resolveOAuthProviderID("Graph\x00Two")
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}
	if got := h.senderProvider("Graph Sender Two"); got == nil || *got != *twoID {
		t.Fatal("new sender not bound to the new provider")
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
