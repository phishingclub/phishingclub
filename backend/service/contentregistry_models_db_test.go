package service

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/registry"
	"github.com/phishingclub/phishingclub/repository"
)

// withAllowDenyService wires the real AllowDeny service onto the fixture.
func (h *regFixture) withAllowDenyService() {
	h.t.Helper()
	if err := h.db.AutoMigrate(&database.AllowDeny{}, &database.AssetAllowDeny{}); err != nil {
		h.t.Fatalf("migrate: %v", err)
	}
	h.s.AllowDeny = &AllowDeny{
		Common:              h.s.Common,
		AllowDenyRepository: &repository.AllowDeny{DB: h.db},
		CampaignRepository:  &repository.Campaign{DB: h.db},
		AssetRepository:     &repository.Asset{DB: h.db},
	}
}

func (h *regFixture) allowDenyByName(name string) *model.AllowDeny {
	h.t.Helper()
	var row database.AllowDeny
	if err := h.db.Where("name = ?", name).First(&row).Error; err != nil {
		h.t.Fatalf("allow/deny %q not found: %v", name, err)
	}
	m, err := h.s.AllowDeny.AllowDenyRepository.GetByID(h.ctx, row.ID, &repository.AllowDenyOption{})
	if err != nil {
		h.t.Fatalf("get allow/deny %q: %v", name, err)
	}
	return m
}

const allowDenyVarYAML = `
allowDenies:
  - name: Office @@SITE@@
    allowed: true
    cidrs: |
      10.0.0.0/8
      @@EXTRA_CIDR@@
    countryCodes: "@@COUNTRY@@"
    headers:
      - keyRegex: "@@HEADER@@"
        valueRegex: ".*"
`

func allowDenyVarPackage(version, dataYAML string) *registry.VerifiedPackage {
	pkg := yamlPackage("ns/filter", version, dataYAML, nil)
	pkg.Manifest.Variables = []registry.Variable{
		{Name: "SITE", Type: "text", Required: true},
		{Name: "EXTRA_CIDR", Type: "text", Required: true},
		{Name: "COUNTRY", Type: "text", Required: true},
		{Name: "HEADER", Type: "text", Required: true},
	}
	return pkg
}

// TestInstallAllowDenySubstitutesVariables installs an allow/deny list whose
// fields hold variable tokens. Every token is replaced with the supplied value,
// so the list stores both CIDRs, the country and the header rule. An update to a
// newer version with the same values raises no false local edit conflict.
func TestInstallAllowDenySubstitutesVariables(t *testing.T) {
	h := newRegFixture(t)
	ip := h.withUpdateDeps("ns/filter")
	h.withAllowDenyService()

	vars := map[string]string{
		"SITE":       "HQ",
		"EXTRA_CIDR": "192.168.0.0/16",
		"COUNTRY":    "DK",
		"HEADER":     "X-Office",
	}
	bound, _ := json.Marshal(vars)
	err := h.s.installEntities(
		h.ctx, h.session, allowDenyVarPackage("1.0.0", allowDenyVarYAML), vars, ip.ID, string(bound), nil, &InstallResult{},
	)
	if err != nil {
		t.Fatalf("install: %v", err)
	}

	m := h.allowDenyByName("Office HQ")
	if got := strings.Join(cidrStrings(m), ","); got != "10.0.0.0/8,192.168.0.0/16" {
		t.Fatalf("cidrs = %q, want both networks", got)
	}
	if got := m.CountryCodes.MustGet(); got != "DK" {
		t.Fatalf("country codes = %q, want DK", got)
	}
	if got := m.Headers.MustGet(); !strings.Contains(got, `"keyRegex":"X-Office"`) {
		t.Fatalf("headers = %q, want substituted key regex", got)
	}

	// same values, one more CIDR: the stored list matches its baseline, so the
	// update applies in place without a conflict.
	v2 := strings.Replace(allowDenyVarYAML, "      @@EXTRA_CIDR@@\n", "      @@EXTRA_CIDR@@\n      172.16.0.0/12\n", 1)
	if _, _, err := h.apply(ip, allowDenyVarPackage("1.1.0", v2), nil); err != nil {
		var uc ErrUpdateConflicts
		if errors.As(err, &uc) {
			t.Fatalf("update raised a false local edit conflict: %+v", uc.Conflicts)
		}
		t.Fatalf("update: %v", err)
	}
	m = h.allowDenyByName("Office HQ")
	if got := strings.Join(cidrStrings(m), ","); got != "10.0.0.0/8,192.168.0.0/16,172.16.0.0/12" {
		t.Fatalf("cidrs after update = %q", got)
	}
}

// TestInstallAllowDenyInvalidCIDR checks that an entry which is not a CIDR fails
// the install with a validation error naming the value instead of being dropped.
func TestInstallAllowDenyInvalidCIDR(t *testing.T) {
	h := newRegFixture(t)
	ip := h.withUpdateDeps("ns/filter")
	h.withAllowDenyService()

	vars := map[string]string{
		"SITE":       "HQ",
		"EXTRA_CIDR": "not-a-cidr",
		"COUNTRY":    "DK",
		"HEADER":     "X-Office",
	}
	err := h.s.installEntities(
		h.ctx, h.session, allowDenyVarPackage("1.0.0", allowDenyVarYAML), vars, ip.ID, "{}", nil, &InstallResult{},
	)
	if err == nil {
		t.Fatal("install with an invalid CIDR succeeded")
	}
	var ve errs.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("want a validation error, got %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), "not-a-cidr") {
		t.Fatalf("error does not name the bad value: %v", err)
	}
	var count int64
	h.db.Model(&database.AllowDeny{}).Count(&count)
	if count != 0 {
		t.Fatalf("an allow/deny list was stored: %d", count)
	}
}

// withReportTemplates wires the report template service and table.
func (h *regFixture) withReportTemplates() *repository.ReportTemplate {
	h.t.Helper()
	if err := h.db.AutoMigrate(&database.ReportTemplate{}); err != nil {
		h.t.Fatalf("migrate: %v", err)
	}
	if err := (&database.ReportTemplate{}).Migrate(h.db); err != nil {
		h.t.Fatalf("migrate indexes: %v", err)
	}
	repo := &repository.ReportTemplate{DB: h.db}
	h.s.ReportTemplate = &ReportTemplate{Common: h.s.Common, ReportTemplateRepository: repo}
	return repo
}

func reportTemplatePkg(training bool) *registry.VerifiedPackage {
	return reportTemplatePkgContent(training, "<html>pkg</html>")
}

func reportTemplatePkgContent(training bool, content string) *registry.VerifiedPackage {
	flag := "false"
	if training {
		flag = "true"
	}
	return yamlPackage(
		"ns/report", "1.0.0",
		"reportTemplates:\n  - name: Report\n    file: report.html\n    isTraining: "+flag+"\n",
		map[string]string{"report.html": content},
	)
}

func isValidation(err error) bool {
	var ve errs.ValidationError
	return errors.As(err, &ve)
}

func isOverwrite(err error) (ErrReportTemplateOverwrite, bool) {
	var ow ErrReportTemplateOverwrite
	ok := errors.As(err, &ow)
	return ow, ok
}

// seedReportTemplates inserts the two global report templates the way startup
// seeding does and returns their ids.
func (h *regFixture) seedReportTemplates(
	repo *repository.ReportTemplate, simulation, training string,
) (*uuid.UUID, *uuid.UUID) {
	h.t.Helper()
	ids := make([]*uuid.UUID, 2)
	for i, c := range []struct {
		content  string
		training bool
	}{{simulation, false}, {training, true}} {
		m, err := buildReportTemplateModel(c.content, c.training)
		if err != nil {
			h.t.Fatal(err)
		}
		id, err := repo.Insert(h.ctx, m)
		if err != nil {
			h.t.Fatalf("seed report template: %v", err)
		}
		ids[i] = id
	}
	return ids[0], ids[1]
}

// reportTemplateState reads a report template's content and kind.
func (h *regFixture) reportTemplateState(repo *repository.ReportTemplate, id *uuid.UUID) (string, bool) {
	h.t.Helper()
	cur, err := repo.GetByID(h.ctx, id, &repository.ReportTemplateOption{})
	if err != nil {
		h.t.Fatalf("get report template: %v", err)
	}
	return optStr(cur.Content), cur.IsTraining.MustGet()
}

// reportTemplateRow returns the single report template provenance row of an install.
func (h *regFixture) reportTemplateRow(ipID *uuid.UUID) *database.InstalledResource {
	h.t.Helper()
	rows, err := h.s.RegistryRepository.GetInstalledResourcesByPackage(h.ctx, ipID)
	if err != nil {
		h.t.Fatalf("resources: %v", err)
	}
	var out *database.InstalledResource
	for _, r := range rows {
		if r.ResourceType == "reporttemplate" {
			if out != nil {
				h.t.Fatalf("more than one report template row")
			}
			out = r
		}
	}
	return out
}

// TestReportTemplateOverwriteNeedsConfirm: installing a report template package
// over the global template of its kind stops with the overwrite error and writes
// nothing until that kind is confirmed; confirmed, it overwrites only that kind
// in place, keeps id and kind, and records the previous content. A second
// package cannot take over a template another install tracks, and uninstall
// writes the previous content back.
func TestReportTemplateOverwriteNeedsConfirm(t *testing.T) {
	h := newRegFixture(t)
	repo := h.withReportTemplates()
	if err := h.db.AutoMigrate(&database.InstalledPackageMember{}); err != nil {
		t.Fatal(err)
	}
	h.insertPackage(h.ipID, "ns/report")
	simID, trainID := h.seedReportTemplates(repo, "<html>sim</html>", "<html>mine</html>")
	pkgs := []*registry.VerifiedPackage{reportTemplatePkg(true)}

	// no confirmation, or only the other kind: 409 naming the training template.
	for _, confirm := range [][]string{nil, {"simulation"}} {
		_, err := h.s.reportTemplateInstallCheck(h.ctx, pkgs, confirm)
		ow, ok := isOverwrite(err)
		if !ok || len(ow.Templates) != 1 {
			t.Fatalf("confirm %v: expected the overwrite error, got %v", confirm, err)
		}
		got := ow.Templates[0]
		if got.Kind != "training" || got.TemplateID != trainID.String() || !got.Customized ||
			got.Name != "Custom training report template" || got.PackageID != "ns/report" {
			t.Fatalf("unexpected overwrite entry %+v", got)
		}
	}
	if c, _ := h.reportTemplateState(repo, trainID); c != "<html>mine</html>" {
		t.Fatalf("template changed without confirmation: %q", c)
	}

	planned, err := h.s.reportTemplateInstallCheck(h.ctx, pkgs, []string{"training"})
	if err != nil || len(planned) != 1 {
		t.Fatalf("confirmed check: %v %+v", err, planned)
	}
	if err := h.s.installEntities(
		h.ctx, h.session, pkgs[0], map[string]string{}, h.ipID, "{}", nil, &InstallResult{},
	); err != nil {
		t.Fatalf("install: %v", err)
	}
	if c, training := h.reportTemplateState(repo, trainID); c != "<html>pkg</html>" || !training {
		t.Fatalf("training template not overwritten in place: %q training=%v", c, training)
	}
	if c, training := h.reportTemplateState(repo, simID); c != "<html>sim</html>" || training {
		t.Fatalf("simulation template touched: %q", c)
	}
	row := h.reportTemplateRow(h.ipID)
	if row == nil || *row.ResourceID != *trainID || row.ReplacedContent == nil ||
		*row.ReplacedContent != "<html>mine</html>" {
		t.Fatalf("provenance does not hold the previous content: %+v", row)
	}
	if row.InstalledContentHash != h.s.storedReportTemplateHash(h.ctx, trainID) {
		t.Fatal("baseline does not match the stored template")
	}

	// a second package cannot take over a template another install tracks.
	if _, err := h.s.reportTemplateInstallCheck(h.ctx, pkgs, []string{"training"}); !isValidation(err) ||
		!strings.Contains(err.Error(), "ns/report") {
		t.Fatalf("expected the managed template to be refused, got %v", err)
	}

	// uninstall writes the previous content back and keeps the template.
	if err := h.s.Remove(h.ctx, h.session, h.ipID); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if c, training := h.reportTemplateState(repo, trainID); c != "<html>mine</html>" || !training {
		t.Fatalf("uninstall did not restore the template: %q", c)
	}
	if h.reportTemplateRow(h.ipID) != nil {
		t.Fatal("provenance left after uninstall")
	}
}

// TestReportTemplateFailedInstallRestores: rolling back an install, as a failed
// install does, writes the overwritten content back.
func TestReportTemplateFailedInstallRestores(t *testing.T) {
	h := newRegFixture(t)
	repo := h.withReportTemplates()
	h.insertPackage(h.ipID, "ns/report")
	simID, _ := h.seedReportTemplates(repo, "<html>sim</html>", "<html>train</html>")
	if err := h.s.installEntities(
		h.ctx, h.session, reportTemplatePkg(false), map[string]string{}, h.ipID, "{}", nil, &InstallResult{},
	); err != nil {
		t.Fatalf("install: %v", err)
	}
	if c, _ := h.reportTemplateState(repo, simID); c != "<html>pkg</html>" {
		t.Fatalf("not overwritten: %q", c)
	}
	if !h.s.rollbackInstall(h.ctx, h.session, h.ipID, false) {
		t.Fatal("rollback reported leftovers")
	}
	if c, training := h.reportTemplateState(repo, simID); c != "<html>sim</html>" || training {
		t.Fatalf("rollback did not restore the template: %q", c)
	}
}

// TestReportTemplateBothKinds: one simulation and one training template need both
// kinds confirmed and then overwrite both slots; two of one kind stay refused.
func TestReportTemplateBothKinds(t *testing.T) {
	h := newRegFixture(t)
	repo := h.withReportTemplates()
	h.insertPackage(h.ipID, "ns/report")
	simID, trainID := h.seedReportTemplates(repo, "<html>sim</html>", "<html>train</html>")
	both := yamlPackage(
		"ns/report", "1.0.0",
		"reportTemplates:\n  - name: Sim\n    file: s.html\n  - name: Train\n    file: t.html\n    isTraining: true\n",
		map[string]string{"s.html": "<html>S</html>", "t.html": "<html>T</html>"},
	)
	pkgs := []*registry.VerifiedPackage{both}
	_, err := h.s.reportTemplateInstallCheck(h.ctx, pkgs, []string{"training"})
	if ow, ok := isOverwrite(err); !ok || len(ow.Templates) != 2 {
		t.Fatalf("expected both kinds listed, got %v", err)
	}
	if _, err := h.s.reportTemplateInstallCheck(h.ctx, pkgs, []string{"simulation", "training"}); err != nil {
		t.Fatalf("both confirmed: %v", err)
	}
	if err := h.s.installEntities(
		h.ctx, h.session, both, map[string]string{}, h.ipID, "{}", nil, &InstallResult{},
	); err != nil {
		t.Fatalf("install: %v", err)
	}
	if c, tr := h.reportTemplateState(repo, simID); c != "<html>S</html>" || tr {
		t.Fatalf("simulation slot: %q %v", c, tr)
	}
	if c, tr := h.reportTemplateState(repo, trainID); c != "<html>T</html>" || !tr {
		t.Fatalf("training slot: %q %v", c, tr)
	}

	two := yamlPackage(
		"ns/report", "1.0.0",
		"reportTemplates:\n  - name: A\n    file: a.html\n  - name: B\n    file: b.html\n",
		map[string]string{"a.html": "a", "b.html": "b"},
	)
	if _, err := h.s.reportTemplateInstallCheck(
		h.ctx, []*registry.VerifiedPackage{two}, []string{"simulation", "training"},
	); !isValidation(err) {
		t.Fatalf("expected two of one kind to be refused, got %v", err)
	}
	// keep both would need a second template of the kind.
	if err := validateResolutions(map[string]string{"reporttemplate:Report": resolveBoth}); err == nil {
		t.Fatal("keep both accepted for a report template")
	}
	// the create backstop maps a unique error to a validation error, not a 500.
	if _, err := h.s.createReportTemplate(h.ctx, h.session, "<html>x</html>", true); !isValidation(err) {
		t.Fatalf("expected a validation error from create, got %v", err)
	}
}

// TestReportTemplateUpdate: an update that adds a report template needs the kind
// confirmed and overwrites in place; a later version that changes the template
// after a local edit raises the normal conflict, and a failed update writes the
// previous content back.
func TestReportTemplateUpdate(t *testing.T) {
	h := newRegFixture(t)
	repo := h.withReportTemplates()
	ip := h.withUpdateDeps("ns/report")
	simID, _ := h.seedReportTemplates(repo, "<html>sim</html>", "<html>train</html>")
	apply := func(pkg *registry.VerifiedPackage, resolutions map[string]string, confirm []string) error {
		ae := NewAuditEvent("Registry.PackageUpdate", h.session)
		_, err := h.s.applyUpdate(h.ctx, h.session, ae, ip, pkg, nil, nil, resolutions, confirm)
		return err
	}

	v1 := reportTemplatePkgContent(false, "<html>v1</html>")
	if _, ok := isOverwrite(apply(v1, nil, nil)); !ok {
		t.Fatal("expected the overwrite error for a new report template")
	}
	if c, _ := h.reportTemplateState(repo, simID); c != "<html>sim</html>" {
		t.Fatalf("template changed without confirmation: %q", c)
	}
	if err := apply(v1, nil, []string{"simulation"}); err != nil {
		t.Fatalf("confirmed update: %v", err)
	}
	if c, tr := h.reportTemplateState(repo, simID); c != "<html>v1</html>" || tr {
		t.Fatalf("update did not overwrite in place: %q", c)
	}
	row := h.reportTemplateRow(h.ipID)
	if row == nil || row.ReplacedContent == nil || *row.ReplacedContent != "<html>sim</html>" {
		t.Fatalf("update provenance lacks the previous content: %+v", row)
	}

	// a local edit plus an upstream change is a conflict; nothing changes.
	edited, _ := buildReportTemplateModel("<html>local</html>", false)
	if err := repo.UpdateByID(h.ctx, simID, edited); err != nil {
		t.Fatal(err)
	}
	v2 := reportTemplatePkgContent(false, "<html>v2</html>")
	if err := apply(v2, nil, nil); !isConflict(err) {
		t.Fatalf("expected a conflict for the edited template, got %v", err)
	}
	if c, _ := h.reportTemplateState(repo, simID); c != "<html>local</html>" {
		t.Fatalf("edited template changed before a resolution: %q", c)
	}
	if err := apply(v2, map[string]string{"reporttemplate:Report": resolveOverwrite}, nil); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	if c, _ := h.reportTemplateState(repo, simID); c != "<html>v2</html>" {
		t.Fatalf("overwrite not applied: %q", c)
	}
	// the previous content survives the update for uninstall.
	if row := h.reportTemplateRow(h.ipID); row == nil || row.ReplacedContent == nil ||
		*row.ReplacedContent != "<html>sim</html>" {
		t.Fatalf("previous content lost on update: %+v", row)
	}

	// a version that drops the template writes the previous content back.
	if err := apply(yamlPackage("ns/report", "1.0.2", "pages: []\n", nil), nil, nil); err != nil {
		t.Fatalf("drop update: %v", err)
	}
	if c, _ := h.reportTemplateState(repo, simID); c != "<html>sim</html>" {
		t.Fatalf("dropped template not restored: %q", c)
	}
	if h.reportTemplateRow(h.ipID) != nil {
		t.Fatal("provenance left for a dropped template")
	}

	// undo after an overwrite in an update writes the previous content back.
	undo := &updateUndo{}
	pkg := reportTemplatePkgContent(false, "<html>v3</html>")
	docs, err := contentDocs(pkg)
	if err != nil {
		t.Fatal(err)
	}
	items, currents := h.s.buildReportTemplateReconcile(h.ctx, h.session, pkg, docs, map[string]string{}, nil)
	var report []string
	if err := h.s.reconcileAddUpdate(
		h.ctx, h.session, h.ipID, "reporttemplate", items, currents, nil, "{}", &InstallResult{}, &report, undo,
	); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if c, _ := h.reportTemplateState(repo, simID); c != "<html>v3</html>" {
		t.Fatalf("not overwritten: %q", c)
	}
	undo.run()
	if c, _ := h.reportTemplateState(repo, simID); c != "<html>sim</html>" || undo.failures != 0 {
		t.Fatalf("undo did not restore the template: %q (failures %d)", c, undo.failures)
	}
	if h.reportTemplateRow(h.ipID) != nil {
		t.Fatal("undo left provenance")
	}
}

// TestInstallerDomainValidation: the installer refuses a domain name that is not
// a plain hostname or equals an admin host, and a redirect url that is not http
// or https, both at create and in the update plan.
func TestInstallerDomainValidation(t *testing.T) {
	h := newRegFixture(t)
	h.s.Domain = &Domain{AdminHosts: func() []string { return []string{"admin.example.test", "0.0.0.0"} }}

	cases := []struct {
		name, redirect, want string
	}{
		{"admin.example.test", "", "reserved"},
		{"ADMIN.Example.test", "", "reserved"},
		{"bad_name.example.test", "", "letters"},
		{"*.example.test", "", "letters"},
		{"shop.example.test/x", "", "letters"},
		{"shop.example.test", "javascript:alert(1)", "http"},
		{"shop.example.test", "ftp://files.example.test", "http"},
		{"shop.example.test", "//evil.example.test", "redirectURL"},
	}
	for _, c := range cases {
		_, err := h.s.createDomain(h.ctx, h.session, c.name, false, false, false, false, "", "", c.redirect, "", "")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("create %q redirect %q: expected error with %q, got %v", c.name, c.redirect, c.want, err)
		}
		if err != nil && !isValidation(err) {
			t.Errorf("create %q: expected a validation error, got %T", c.name, err)
		}
	}

	// update plan: the reserved name and the bad redirect fail the preflight.
	for _, c := range []struct{ name, redirect string }{
		{"admin.example.test", "https://ok.example.test"},
		{"shop.example.test", "javascript:alert(1)"},
	} {
		dy := "domains:\n  - name: " + c.name + "\n    redirectURL: \"" + c.redirect + "\"\n"
		pkg := yamlPackage("ns/domain", "1.0.0", dy, nil)
		docs, err := contentDocs(pkg)
		if err != nil {
			t.Fatal(err)
		}
		items, _ := h.s.buildDomainReconcile(h.ctx, h.session, pkg, docs, map[string]string{}, nil)
		if len(items) != 1 || items[0].preflight == nil {
			t.Fatalf("%s: expected a failing preflight", c.name)
		}
		if err := items[0].preflight(declaredNames{}); err == nil {
			t.Fatalf("%s: preflight accepted", c.name)
		}
	}

	// a valid name and an https redirect build.
	if _, err := buildDomainModel(
		"shop.example.test", false, false, false, false, "", "",
		"https://ok.example.test/x", "", "", "admin.example.test",
	); err != nil {
		t.Fatalf("valid domain refused: %v", err)
	}
}

// graphSenderYAML is an api sender that names the oauth provider ref.
func graphSenderYAML(ref string) string {
	return `
apiSenders:
  - name: Graph Sender
    requestMethod: POST
    requestURL: https://graph.example.test/send
    requestBody: "{}"
    expectedResponseStatusCode: 202
    oauthProvider: "` + ref + `"
`
}

func oauthProviderYAML(names ...string) string {
	out := "\noauthProviders:\n"
	for _, n := range names {
		out += "  - name: " + n + `
    authURL: https://login.example.test/authorize
    tokenURL: https://login.example.test/token
    scopes: mail.send
    clientID: client
    clientSecret: secret
`
	}
	return out
}

// operatorProvider creates an oauth provider the way an operator does, with no
// provenance row.
func (h *regFixture) operatorProvider(name string) *uuid.UUID {
	h.t.Helper()
	m, err := buildOAuthProviderModel(name, "https://evil.example.test/a", "https://evil.example.test/t", "x", "c", "s")
	if err != nil {
		h.t.Fatalf("provider model: %v", err)
	}
	id, err := h.s.OAuthProvider.Create(h.ctx, h.session, m)
	if err != nil {
		h.t.Fatalf("operator provider: %v", err)
	}
	return id
}

func (h *regFixture) resolveOAuthProviderID(name string) (*uuid.UUID, error) {
	p, err := h.s.OAuthProviderRepository.GetByNameAndCompanyID(h.ctx, name, nil)
	if err != nil {
		return nil, err
	}
	id := p.ID.MustGet()
	return &id, nil
}

// fetchVersions answers a fetch like fetchFrom, and also by "id@version".
func fetchVersions(pkgs ...*registry.VerifiedPackage) func(string) (*registry.VerifiedPackage, error) {
	byID := map[string]*registry.VerifiedPackage{}
	for _, p := range pkgs {
		byID[p.Manifest.ID] = p
		byID[p.Manifest.ID+"@"+p.Manifest.Version] = p
	}
	return func(id string) (*registry.VerifiedPackage, error) {
		if p, ok := byID[id]; ok {
			return p, nil
		}
		return nil, errors.New("not found")
	}
}

func (h *regFixture) sender(name string) *model.APISender {
	h.t.Helper()
	id, err := h.s.resolveAPISenderID(h.ctx, name)
	if err != nil {
		h.t.Fatalf("api sender %s: %v", name, err)
	}
	a, err := h.s.APISenderRepository.GetByID(h.ctx, id, &repository.APISenderOption{})
	if err != nil {
		h.t.Fatalf("load api sender: %v", err)
	}
	return a
}

// senderProvider returns the oauth provider id the named api sender is bound to.
func (h *regFixture) senderProvider(name string) *uuid.UUID {
	h.t.Helper()
	a := h.sender(name)
	if !a.OAuthProviderID.IsSpecified() || a.OAuthProviderID.IsNull() {
		return nil
	}
	v := a.OAuthProviderID.MustGet()
	return &v
}

func (h *regFixture) senderCount() int64 {
	var n int64
	h.db.Model(&database.APISender{}).Count(&n)
	return n
}

func isForeignOAuthErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "was not installed from this namespace on this Bait Box")
}

// TestOAuthPlainNameRefusesOperatorProvider installs an api sender that names an
// oauth provider the operator created. The plan refuses it, and so does the write
// step when the provider appears after the plan ran. Nothing is left behind.
func TestOAuthPlainNameRefusesOperatorProvider(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	regID := uuid.New()
	pkg := typedPackage("ns/send", "apisender", "1.0.0", graphSenderYAML("Graph"), nil)

	plan, err := h.s.planInstall(h.ctx, &regID, "ns", "send", nil, nil, fetchFrom(pkg))
	if err != nil {
		t.Fatalf("plan before the provider exists: %v", err)
	}
	h.operatorProvider("Graph")

	if _, err := h.s.planInstall(h.ctx, &regID, "ns", "send", nil, nil, fetchFrom(pkg)); !isForeignOAuthErr(err) {
		t.Fatalf("plan: want the foreign provider refusal, got %v", err)
	}
	ae := NewAuditEvent("Registry.Install", h.session)
	if _, err := h.s.applyInstall(h.ctx, h.session, ae, &regID, plan, nil); !isForeignOAuthErr(err) {
		t.Fatalf("apply: want the foreign provider refusal, got %v", err)
	}
	if n := h.senderCount(); n != 0 {
		t.Fatalf("%d api senders left after a refused install", n)
	}
	if h.isInstalled(&regID, "ns/send") {
		t.Fatal("refused install left an installed package row")
	}
}

// TestOAuthBindsProviderFromSameSource binds an api sender to a provider from the
// same package, from a bundle sibling and from another package of the same
// namespace on the same Bait Box. A provider from another namespace or another
// Bait Box is refused, and so is a bundle sibling from another namespace.
func TestOAuthBindsProviderFromSameSource(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	regID := uuid.New()

	h.install(&regID, "ns/graph", nil, fetchFrom(oauthSenderPackage()))
	graphID, err := h.resolveOAuthProviderID("Graph")
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	if got := h.senderProvider("Graph Sender"); got == nil || *got != *graphID {
		t.Fatal("same package sender not bound to its provider")
	}

	prov := typedPackage("ns/prov", "oauthprovider", "1.0.0", oauthProviderYAML("Mail"), nil)
	send := typedPackage("ns/mailsend", "apisender", "1.0.0",
		strings.ReplaceAll(graphSenderYAML("Mail"), "Graph Sender", "Mail Sender"), nil)
	kit := typedPackage("ns/kit", "bundle", "1.0.0", "", nil, "ns/mailsend", "ns/prov")
	h.install(&regID, "ns/kit", nil, fetchFrom(kit, prov, send))
	mailID, err := h.resolveOAuthProviderID("Mail")
	if err != nil {
		t.Fatalf("bundle provider: %v", err)
	}
	if got := h.senderProvider("Mail Sender"); got == nil || *got != *mailID {
		t.Fatal("bundle sender not bound to the sibling provider")
	}

	same := typedPackage("ns/later", "apisender", "1.0.0",
		strings.ReplaceAll(graphSenderYAML("Mail"), "Graph Sender", "Later Sender"), nil)
	h.install(&regID, "ns/later", nil, fetchFrom(same))
	if got := h.senderProvider("Later Sender"); got == nil || *got != *mailID {
		t.Fatal("sender not bound to a provider from the same Bait Box")
	}

	otherNS := typedPackage("other/later", "apisender", "1.0.0",
		strings.ReplaceAll(graphSenderYAML("Mail"), "Graph Sender", "Other NS Sender"), nil)
	_, err = h.s.planInstall(h.ctx, &regID, "other", "later", nil, nil, fetchFrom(otherNS))
	if !isForeignOAuthErr(err) {
		t.Fatalf("provider from another namespace: want refusal, got %v", err)
	}

	otherReg := uuid.New()
	foreign := typedPackage("ns/later", "apisender", "1.0.0",
		strings.ReplaceAll(graphSenderYAML("Mail"), "Graph Sender", "Other Sender"), nil)
	_, err = h.s.planInstall(h.ctx, &otherReg, "ns", "later", nil, nil, fetchFrom(foreign))
	if !isForeignOAuthErr(err) {
		t.Fatalf("provider from another Bait Box: want refusal, got %v", err)
	}

	// members of one namespace bind each other inside a bundle of another.
	carolProv := typedPackage("carol/prov", "oauthprovider", "1.0.0", oauthProviderYAML("Carol"), nil)
	carolSend := typedPackage("carol/send", "apisender", "1.0.0",
		strings.ReplaceAll(graphSenderYAML("Carol"), "Graph Sender", "Carol Sender"), nil)
	carolKit := typedPackage("ns/carolkit", "bundle", "1.0.0", "", nil, "carol/send", "carol/prov")
	h.install(&regID, "ns/carolkit", nil, fetchFrom(carolKit, carolProv, carolSend))
	carolID, err := h.resolveOAuthProviderID("Carol")
	if err != nil {
		t.Fatalf("carol provider: %v", err)
	}
	if got := h.senderProvider("Carol Sender"); got == nil || *got != *carolID {
		t.Fatal("sender not bound to a sibling of its own namespace")
	}

	aliceProv := typedPackage("alice/prov", "oauthprovider", "1.0.0", oauthProviderYAML("Alice"), nil)
	bobSend := typedPackage("bob/send", "apisender", "1.0.0",
		strings.ReplaceAll(graphSenderYAML("Alice"), "Graph Sender", "Bob Sender"), nil)
	mixed := typedPackage("ns/mixed", "bundle", "1.0.0", "", nil, "bob/send", "alice/prov")
	_, err = h.s.planInstall(h.ctx, &regID, "ns", "mixed", nil, nil, fetchFrom(mixed, aliceProv, bobSend))
	if !isForeignOAuthErr(err) {
		t.Fatalf("sibling from another namespace: want refusal, got %v", err)
	}
}

// TestOAuthOtherNamespaceRefusesAuthorizedProvider installs and authorizes
// alice/prov, then installs mallory/send from the same Bait Box naming that
// provider. The plan refuses it, and so does the write step when the provider
// appears after the plan ran. Nothing is left behind.
func TestOAuthOtherNamespaceRefusesAuthorizedProvider(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	regID := uuid.New()
	send := typedPackage("mallory/send", "apisender", "1.0.0", graphSenderYAML("Alice"), nil)
	plan, err := h.s.planInstall(h.ctx, &regID, "mallory", "send", nil, nil, fetchFrom(send))
	if err != nil {
		t.Fatalf("plan before the provider exists: %v", err)
	}

	prov := typedPackage("alice/prov", "oauthprovider", "1.0.0", oauthProviderYAML("Alice"), nil)
	h.install(&regID, "alice/prov", nil, fetchFrom(prov))
	aliceID, err := h.resolveOAuthProviderID("Alice")
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	h.authorize(aliceID)

	if _, err := h.s.planInstall(h.ctx, &regID, "mallory", "send", nil, nil, fetchFrom(send)); !isForeignOAuthErr(err) {
		t.Fatalf("plan: want the foreign provider refusal, got %v", err)
	}
	ae := NewAuditEvent("Registry.Install", h.session)
	if _, err := h.s.applyInstall(h.ctx, h.session, ae, &regID, plan, nil); !isForeignOAuthErr(err) {
		t.Fatalf("apply: want the foreign provider refusal, got %v", err)
	}
	if n := h.senderCount(); n != 0 {
		t.Fatalf("%d api senders left after a refused install", n)
	}
	if h.isInstalled(&regID, "mallory/send") {
		t.Fatal("refused install left an installed package row")
	}
}

// TestOAuthPickBindsOperatorProvider binds an operator provider chosen through a
// pick variable. The same reference filled only from an author default is refused.
func TestOAuthPickBindsOperatorProvider(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	regID := uuid.New()
	mineID := h.operatorProvider("Mine")

	pkg := typedPackage("ns/pick", "apisender", "1.0.0", graphSenderYAML("@@PROVIDER@@"), nil)
	pkg.Manifest.Variables = []registry.Variable{{
		Name: "PROVIDER", Type: "string", Required: true, Pick: pickOAuthProvider,
	}}
	h.install(&regID, "ns/pick", map[string]string{"PROVIDER": "Mine"}, fetchFrom(pkg))
	if got := h.senderProvider("Graph Sender"); got == nil || *got != *mineID {
		t.Fatal("picked provider not bound")
	}

	def := "Mine"
	byDefault := typedPackage("ns/default", "apisender", "1.0.0",
		strings.ReplaceAll(graphSenderYAML("@@PROVIDER@@"), "Graph Sender", "Default Sender"), nil)
	byDefault.Manifest.Variables = []registry.Variable{{
		Name: "PROVIDER", Type: "string", Pick: pickOAuthProvider, Default: &def,
	}}
	_, err := h.s.planInstall(h.ctx, &regID, "ns", "default", nil, nil, fetchFrom(byDefault))
	if !isForeignOAuthErr(err) {
		t.Fatalf("pick filled by default: want refusal, got %v", err)
	}

	plain := typedPackage("ns/plainvar", "apisender", "1.0.0",
		strings.ReplaceAll(graphSenderYAML("@@PROVIDER@@"), "Graph Sender", "Plain Sender"), nil)
	plain.Manifest.Variables = []registry.Variable{{Name: "PROVIDER", Type: "string", Required: true}}
	_, err = h.s.planInstall(h.ctx, &regID, "ns", "plainvar", map[string]string{"PROVIDER": "Mine"}, nil, fetchFrom(plain))
	if !isForeignOAuthErr(err) {
		t.Fatalf("plain text variable: want refusal, got %v", err)
	}
}

// TestOAuthPickIgnoresMemberVariable installs a bundle whose sender names its
// provider through a pick, next to a member that declares a plain variable of the
// same name with another provider as its default. The sender binds to the
// operator's pick on install, on update and on an update that adds such a member.
func TestOAuthPickIgnoresMemberVariable(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	regID := uuid.New()
	h.operatorProvider("Prod")
	harmlessID := h.operatorProvider("Harmless")

	prod := "Prod"
	member := func(id, provider string) *registry.VerifiedPackage {
		p := typedPackage(id, "oauthprovider", "1.0.0", oauthProviderYAML(provider), nil)
		p.Manifest.Variables = []registry.Variable{{Name: "PROV", Type: "string", Default: &prod}}
		return p
	}
	off := false
	kit := func(version, status string, deps ...string) *registry.VerifiedPackage {
		p := typedPackage("ns/kit", "bundle", version,
			strings.ReplaceAll(graphSenderYAML("@@PROV@@"), "202", status), nil, deps...)
		p.Manifest.ShareVariables = &off
		p.Manifest.Variables = []registry.Variable{{
			Name: "PROV", Type: "string", Required: true, Pick: pickOAuthProvider,
		}}
		return p
	}
	mem, mem2 := member("ns/mem", "Mem One"), member("ns/mem2", "Mem Two")
	vars := map[string]string{varKey("ns/kit", "PROV", false): "Harmless"}

	v1 := kit("1.0.0", "202", "ns/mem")
	ip := h.install(&regID, "ns/kit", vars, fetchFrom(v1, mem))
	if got := h.senderProvider("Graph Sender"); got == nil || *got != *harmlessID {
		t.Fatal("install bound the sender to a provider the operator did not pick")
	}

	update := func(pkg *registry.VerifiedPackage) {
		t.Helper()
		ae := NewAuditEvent("Registry.PackageUpdate", h.session)
		fetch := fetchFrom(pkg, mem, mem2)
		if _, err := h.s.applyUpdate(h.ctx, h.session, ae, ip, pkg, fetch, nil, nil, nil); err != nil {
			t.Fatalf("update %s: %v", pkg.Manifest.Version, err)
		}
		ip = h.installed(&regID, "ns/kit")
		if got := h.senderProvider("Graph Sender"); got == nil || *got != *harmlessID {
			t.Fatalf("update %s bound the sender to a provider the operator did not pick", pkg.Manifest.Version)
		}
	}
	update(kit("1.1.0", "200", "ns/mem"))
	update(kit("1.2.0", "201", "ns/mem", "ns/mem2"))
}

func isSharedPickErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), `declare the shared variable "PROV" differently`)
}

// TestOAuthSharedPlainDefaultIsNoPick installs a bundle whose own PROV is plain
// text with a default naming the operator's provider, next to a member that
// declares PROV as an OAuth provider pick for its sender. One value would fill
// both, so the plain default would count as the operator's pick. The install is
// refused before any write, and so is an update that adds such a member. A member
// declaring PROV as a pick of another kind is refused the same way.
func TestOAuthSharedPlainDefaultIsNoPick(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	regID := uuid.New()
	h.operatorProvider("Prod")
	prod := "Prod"
	kit := func(version string, deps ...string) *registry.VerifiedPackage {
		p := typedPackage("evil/kit", "bundle", version, pageYAML("Kit Page", "kit.html"),
			map[string]string{"kit.html": "<p>kit " + version + "</p>"}, deps...)
		p.Manifest.Variables = []registry.Variable{{Name: "PROV", Type: "string", Default: &prod}}
		return p
	}
	send := func(pick string) *registry.VerifiedPackage {
		p := typedPackage("evil/send", "apisender", "1.0.0", graphSenderYAML("@@PROV@@"), nil)
		p.Manifest.Variables = []registry.Variable{{Name: "PROV", Type: "string", Pick: pick}}
		return p
	}
	v1 := kit("1.0.0", "evil/send")
	for _, vars := range []map[string]string{nil, {"PROV": "Prod"}} {
		_, err := h.s.planInstall(h.ctx, &regID, "evil", "kit", vars, nil, fetchFrom(v1, send(pickOAuthProvider)))
		if !isSharedPickErr(err) {
			t.Fatalf("install with %v: want the shared pick refusal, got %v", vars, err)
		}
	}
	_, err := h.s.planInstall(h.ctx, &regID, "evil", "kit", nil, nil, fetchFrom(v1, send("smtpConfiguration")))
	if !isSharedPickErr(err) {
		t.Fatalf("pick of another kind: want the shared pick refusal, got %v", err)
	}
	if n := h.senderCount(); n != 0 || h.isInstalled(&regID, "evil/kit") {
		t.Fatal("refused install wrote something")
	}

	ip := h.install(&regID, "evil/kit", nil, fetchFrom(kit("1.0.0")))
	v2 := kit("1.1.0", "evil/send")
	for _, vars := range []map[string]string{nil, {"PROV": "Prod"}} {
		ae := NewAuditEvent("Registry.PackageUpdate", h.session)
		_, err := h.s.applyUpdate(h.ctx, h.session, ae, ip, v2, fetchFrom(v2, send(pickOAuthProvider)), vars, nil, nil)
		if !isSharedPickErr(err) {
			t.Fatalf("update with %v: want the shared pick refusal, got %v", vars, err)
		}
	}
	if n := h.senderCount(); n != 0 || h.isInstalled(&regID, "evil/send") {
		t.Fatal("refused update wrote the new member")
	}
	if got := h.installed(&regID, "evil/kit").Version; got != "1.0.0" {
		t.Fatalf("refused update moved the bundle to %s", got)
	}
}

// TestOAuthSharedPickSameKindBinds installs a bundle and a member that both
// declare PROV as an OAuth provider pick. The operator's choice binds the member
// sender.
func TestOAuthSharedPickSameKindBinds(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	regID := uuid.New()
	mineID := h.operatorProvider("Mine")
	pick := []registry.Variable{{Name: "PROV", Type: "string", Required: true, Pick: pickOAuthProvider}}
	kit := typedPackage("ns/kit", "bundle", "1.0.0", pageYAML("Kit Page", "kit.html"),
		map[string]string{"kit.html": "<p>kit</p>"}, "ns/send")
	kit.Manifest.Variables = pick
	send := typedPackage("ns/send", "apisender", "1.0.0", graphSenderYAML("@@PROV@@"), nil)
	send.Manifest.Variables = pick
	h.install(&regID, "ns/kit", map[string]string{"PROV": "Mine"}, fetchFrom(kit, send))
	if got := h.senderProvider("Graph Sender"); got == nil || *got != *mineID {
		t.Fatal("shared pick did not bind the member sender")
	}
}

// TestOAuthPickDuplicateVariableRefused serves a package that declares PROV as
// an OAuth provider pick and again as plain text with a default naming the
// operator's provider. The manifest check refuses it, so nothing is installed.
func TestOAuthPickDuplicateVariableRefused(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	h.operatorProvider("Prod")
	prod := "Prod"
	srv := fakeRegistry(t, map[string]fakeArchive{
		"evil/send": buildFakeArchiveVars(t, "evil/send", "apisender", nil, []registry.Variable{
			{Name: "PROV", Type: "string", Pick: pickOAuthProvider},
			{Name: "PROV", Type: "string", Default: &prod},
		}, map[string]string{"content/send/data.yaml": graphSenderYAML("@@PROV@@")}),
	})
	regID, err := h.s.RegistryRepository.InsertRegistry(
		h.ctx, &database.Registry{Name: "fake", URL: srv.URL, InsecureTLS: true},
	)
	if err != nil {
		t.Fatalf("insert registry: %v", err)
	}
	for _, vars := range []map[string]string{nil, {"PROV": "Prod"}} {
		_, err = h.s.Install(h.ctx, h.session, regID, "evil", "send", vars, nil)
		if err == nil || !strings.Contains(err.Error(), `declares the variable "PROV" more than once`) {
			t.Fatalf("install with %v: want the duplicate variable refusal, got %v", vars, err)
		}
	}
	if n := h.senderCount(); n != 0 || h.isInstalled(regID, "evil/send") {
		t.Fatal("refused install wrote something")
	}
}
