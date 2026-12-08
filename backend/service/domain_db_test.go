package service

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/certmagic"
	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/vo"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

const testAdminHost = "admin.example.test"

type domainFixture struct {
	t       *testing.T
	db      *gorm.DB
	ctx     context.Context
	session *model.Session
	domain  *Domain
	proxy   *Proxy
	oauth   *OAuthProvider
}

func newDomainFixture(t *testing.T) *domainFixture {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "domain.db") + "?_foreign_keys=OFF"
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&database.Domain{}, &database.OAuthState{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	common := Common{Logger: zap.NewNop().Sugar()}
	domainRepo := &repository.Domain{DB: db}
	domainSvc := &Domain{
		Common:           common,
		DomainRepository: domainRepo,
		TemplateService:  &Template{Common: common},
		AdminHosts:       func() []string { return []string{testAdminHost} },
	}
	session := &model.Session{
		IP: "127.0.0.1",
		User: &model.User{
			ID:   nullable.NewNullableWithValue(uuid.New()),
			Role: &model.Role{ID: uuid.New(), Name: data.RoleSuperAdministrator},
		},
	}
	return &domainFixture{
		t:       t,
		db:      db,
		ctx:     context.Background(),
		session: session,
		domain:  domainSvc,
		proxy: &Proxy{
			Common:           common,
			DomainRepository: domainRepo,
			DomainService:    domainSvc,
		},
		oauth: &OAuthProvider{
			Common:               common,
			OAuthStateRepository: &repository.OAuthState{DB: db},
		},
	}
}

func newRegularDomain(name, redirect string) *model.Domain {
	return &model.Domain{
		Name:                nullable.NewNullableWithValue(*vo.NewString255Must(name)),
		Type:                nullable.NewNullableWithValue(*vo.NewString32Must("regular")),
		HostWebsite:         nullable.NewNullableWithValue(true),
		ManagedTLS:          nullable.NewNullableWithValue(false),
		OwnManagedTLS:       nullable.NewNullableWithValue(false),
		SelfSignedTLS:       nullable.NewNullableWithValue(false),
		PageContent:         nullable.NewNullableWithValue(*vo.NewOptionalString1MBMust("")),
		PageNotFoundContent: nullable.NewNullableWithValue(*vo.NewOptionalString1MBMust("")),
		RedirectURL:         nullable.NewNullableWithValue(*vo.NewOptionalString1024Must(redirect)),
	}
}

// insertLegacyDomain stores a domain directly, as rows from before the name
// format rules exist in older installs
func (f *domainFixture) insertLegacyDomain(name, domainType string, proxyID *uuid.UUID, redirect string) uuid.UUID {
	f.t.Helper()
	now := time.Now()
	id := uuid.New()
	row := &database.Domain{
		ID:          id,
		CreatedAt:   &now,
		UpdatedAt:   &now,
		Name:        name,
		Type:        domainType,
		ProxyID:     proxyID,
		HostWebsite: true,
		RedirectURL: redirect,
	}
	if domainType == "proxy" {
		row.ProxyTargetDomain = "login.example.com"
		row.HostWebsite = false
	}
	if err := f.db.Create(row).Error; err != nil {
		f.t.Fatalf("insert legacy domain: %v", err)
	}
	return id
}

func (f *domainFixture) storedDomain(id uuid.UUID) *database.Domain {
	f.t.Helper()
	var row database.Domain
	if err := f.db.Where("id = ?", id).First(&row).Error; err != nil {
		f.t.Fatalf("get domain: %v", err)
	}
	return &row
}

// TestDomainCreateNormalizesName checks create trims, lowercases and drops one
// trailing dot before validating (16)
func TestDomainCreateNormalizesName(t *testing.T) {
	f := newDomainFixture(t)
	id, err := f.domain.Create(f.ctx, f.session, newRegularDomain("  Phish.Example.TEST.  ", ""))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if got := f.storedDomain(*id).Name; got != "phish.example.test" {
		t.Fatalf("stored name = %q, want phish.example.test", got)
	}
	// still rejected after normalizing
	for _, n := range []string{"bad_name.test", "two.dots..", " ADMIN.example.test. "} {
		if _, err := f.domain.Create(f.ctx, f.session, newRegularDomain(n, "")); err == nil {
			t.Errorf("expected %q to be rejected", n)
		}
	}
}

// TestDomainUpdateKeepsLegacyNameEditable checks an existing domain whose name
// fails the format rules can still be updated (15), the reserved host check
// still applies, and the redirect is only checked when a new value is sent (17)
func TestDomainUpdateKeepsLegacyNameEditable(t *testing.T) {
	f := newDomainFixture(t)
	id := f.insertLegacyDomain("Legacy_Name.test", "regular", nil, "")

	incoming := &model.Domain{
		HostWebsite: nullable.NewNullableWithValue(false),
	}
	if err := f.domain.UpdateByID(f.ctx, f.session, &id, incoming); err != nil {
		t.Fatalf("update legacy domain: %v", err)
	}
	if f.storedDomain(id).HostWebsite {
		t.Fatal("expected host website to be updated")
	}

	// a relative redirect is accepted again
	incoming = &model.Domain{
		RedirectURL: nullable.NewNullableWithValue(*vo.NewOptionalString1024Must("/landing")),
	}
	if err := f.domain.UpdateByID(f.ctx, f.session, &id, incoming); err != nil {
		t.Fatalf("update relative redirect: %v", err)
	}
	if got := f.storedDomain(id).RedirectURL; got != "/landing" {
		t.Fatalf("redirect = %q, want /landing", got)
	}

	// a bad incoming redirect is refused
	for _, bad := range []string{"//evil.test", "javascript:alert(1)", "/\\evil.test"} {
		incoming = &model.Domain{
			RedirectURL: nullable.NewNullableWithValue(*vo.NewOptionalString1024Must(bad)),
		}
		if err := f.domain.UpdateByID(f.ctx, f.session, &id, incoming); err == nil {
			t.Errorf("expected redirect %q to be rejected", bad)
		}
	}

	// a stored redirect from before the rules does not block other edits
	legacyRedirect := f.insertLegacyDomain("old-redirect.test", "regular", nil, "legacy-value")
	incoming = &model.Domain{HostWebsite: nullable.NewNullableWithValue(false)}
	if err := f.domain.UpdateByID(f.ctx, f.session, &legacyRedirect, incoming); err != nil {
		t.Fatalf("update with stored legacy redirect: %v", err)
	}

	// a stored name equal to the admin host is still refused
	reserved := f.insertLegacyDomain(testAdminHost, "regular", nil, "")
	incoming = &model.Domain{HostWebsite: nullable.NewNullableWithValue(true)}
	if err := f.domain.UpdateByID(f.ctx, f.session, &reserved, incoming); err == nil {
		t.Fatal("expected reserved admin host to be rejected on update")
	}
}

// TestDomainUpdateResentRedirectNotChecked checks that the client sending the
// stored redirect back unchanged does not block an edit, while a changed value
// is still checked (8)
func TestDomainUpdateResentRedirectNotChecked(t *testing.T) {
	f := newDomainFixture(t)
	id := f.insertLegacyDomain("resend.example.test", "regular", nil, "legacy-value")

	incoming := &model.Domain{
		HostWebsite: nullable.NewNullableWithValue(false),
		RedirectURL: nullable.NewNullableWithValue(*vo.NewOptionalString1024Must("legacy-value")),
	}
	if err := f.domain.UpdateByID(f.ctx, f.session, &id, incoming); err != nil {
		t.Fatalf("update with resent stored redirect: %v", err)
	}
	if f.storedDomain(id).HostWebsite {
		t.Fatal("expected host website to be updated")
	}

	incoming = &model.Domain{
		RedirectURL: nullable.NewNullableWithValue(*vo.NewOptionalString1024Must("javascript:alert(1)")),
	}
	if err := f.domain.UpdateByID(f.ctx, f.session, &id, incoming); err == nil {
		t.Fatal("expected changed javascript redirect to be rejected")
	}
	if got := f.storedDomain(id).RedirectURL; got != "legacy-value" {
		t.Fatalf("redirect = %q, want legacy-value", got)
	}
}

// A domain name that the certificate key cleaning reduces to nothing, "." or
// ".." must not be used as a site folder, since storage Delete would then
// remove the shared certificates folder or its parent.
func TestSafeCertSiteName(t *testing.T) {
	for _, name := range []string{"", " ", ".", "..", "...", "....", "!!", ".!.", "/", "../"} {
		safe := certmagic.StorageKeys.Safe(name)
		if safe == "" || safe == "." || safe == ".." {
			if safeCertSiteName(name) {
				t.Errorf("%q cleans to %q and must be refused", name, safe)
			}
		}
	}
	for _, name := range []string{"example.com", "phishing.club.microsoft.test", "xn--bcher-kva.example", "*.example.com"} {
		if !safeCertSiteName(name) {
			t.Errorf("%q must be allowed", name)
		}
	}
	// the refused names are exactly those whose site folder is not its own
	prefix := certmagic.StorageKeys.CertsPrefix("issuer")
	for _, name := range []string{".", "..", ".!.", "example.com"} {
		site := certmagic.StorageKeys.CertsSitePrefix("issuer", name)
		ownFolder := strings.HasPrefix(site, prefix+"/") && site != prefix
		if ownFolder != safeCertSiteName(name) {
			t.Errorf("%q: site folder %q own=%v, safeCertSiteName=%v", name, site, ownFolder, safeCertSiteName(name))
		}
	}
}

func newPortalDomain(name string) *model.Domain {
	d := newRegularDomain(name, "https://example.com/next")
	d.Type = nullable.NewNullableWithValue(*vo.NewString32Must(model.DomainTypePortal))
	d.PageContent = nullable.NewNullableWithValue(*vo.NewOptionalString1MBMust("<p>site</p>"))
	return d
}

// TestPortalDomainRules checks a portal domain stores no website, redirect
// or proxy fields, a domain in use can not become portal, a portal domain a
// company uses can not be retyped or deleted, and pickers, templates and
// SCIM leave portal domains out
func TestPortalDomainRules(t *testing.T) {
	f := newPortalFixture(t)

	id, err := f.domains.Create(f.ctx, f.session, newPortalDomain("portal.example.test"))
	if err != nil {
		t.Fatalf("create portal domain: %v", err)
	}
	var stored database.Domain
	if err := f.db.Where("id = ?", id.String()).First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Type != model.DomainTypePortal || stored.HostWebsite || stored.PageContent != "" || stored.RedirectURL != "" {
		t.Fatalf("portal domain must store no website or redirect, got %+v", stored)
	}

	// a domain a template uses can not become portal, the error names it
	lure := f.domainOfType("lure.example.test", model.DomainTypeRegular, nil)
	tmplID := uuid.New()
	urlIdentifier, stateIdentifier := uuid.New(), uuid.New()
	f.create(&database.CampaignTemplate{
		ID: &tmplID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "Invoice lure", DomainID: &lure,
		URLIdentifierID: &urlIdentifier, StateIdentifierID: &stateIdentifier,
	})
	toPortal := &model.Domain{Type: nullable.NewNullableWithValue(*vo.NewString32Must(model.DomainTypePortal))}
	err = f.domains.UpdateByID(f.ctx, f.session, &lure, toPortal)
	if !isValidationError(err) || !strings.Contains(err.Error(), "Invoice lure") {
		t.Fatalf("a domain in use must not become portal, got %v", err)
	}
	// so can the SCIM domain
	scim := f.domainOfType("scim.example.test", model.DomainTypeRegular, nil)
	if _, err := f.options.Insert(f.ctx, &model.Option{
		Key:   *vo.NewString127Must(data.OptionKeyScimDomain),
		Value: *vo.NewOptionalString1MBMust("scim.example.test"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.domains.UpdateByID(f.ctx, f.session, &scim, toPortal); !isValidationError(err) {
		t.Fatalf("the SCIM domain must not become portal, got %v", err)
	}
	// stored website content or a redirect is refused, so the retype never
	// wipes it without the operator removing it first
	free := f.domainOfType("free.example.test", model.DomainTypeRegular, nil)
	f.db.Model(&database.Domain{}).Where("id = ?", free.String()).Updates(map[string]any{"host_website": true, "redirect_url": "/x"})
	err = f.domains.UpdateByID(f.ctx, f.session, &free, toPortal)
	if !isValidationError(err) || !strings.Contains(err.Error(), "a redirect") {
		t.Fatalf("a domain with website content must not become portal, got %v", err)
	}
	// an unused domain without content can
	f.db.Model(&database.Domain{}).Where("id = ?", free.String()).Updates(map[string]any{"host_website": false, "redirect_url": ""})
	if err := f.domains.UpdateByID(f.ctx, f.session, &free, toPortal); err != nil {
		t.Fatalf("an unused domain should become portal: %v", err)
	}
	stored = database.Domain{}
	if err := f.db.Where("id = ?", free.String()).First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Type != model.DomainTypePortal {
		t.Fatalf("domain must be portal, got %+v", stored)
	}

	// assigned to a company: no retype, no delete, the error names the company
	if _, err := f.policy.Upsert(f.ctx, f.session, &f.c1, &model.CompanyPortalPolicy{DomainID: id}); err != nil {
		t.Fatalf("assign: %v", err)
	}
	toRegular := &model.Domain{Type: nullable.NewNullableWithValue(*vo.NewString32Must(model.DomainTypeRegular))}
	err = f.domains.UpdateByID(f.ctx, f.session, id, toRegular)
	if !isValidationError(err) || !strings.Contains(err.Error(), "company c1") {
		t.Fatalf("an assigned portal domain must not be retyped, got %v", err)
	}
	err = f.domains.DeleteByID(f.ctx, f.session, id)
	if !isValidationError(err) || !strings.Contains(err.Error(), "company c1") {
		t.Fatalf("an assigned portal domain must not be deleted, got %v", err)
	}
	// not assigned: it can go back to regular
	if err := f.domains.UpdateByID(f.ctx, f.session, &free, toRegular); err != nil {
		t.Fatalf("an unassigned portal domain should be retyped: %v", err)
	}
	if len(f.changes) == 0 {
		t.Fatal("portal domain changes must reach the listeners")
	}

	// pickers, templates and SCIM leave portal domains out
	picks, err := f.domains.GetAllOverviewWithoutProxies(nil, f.ctx, f.session, &vo.QueryArgs{})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range picks.Rows {
		if d.Type == model.DomainTypePortal {
			t.Fatalf("picker lists portal domain %s", d.Name)
		}
	}
	if err := f.domains.CampaignTemplateService.refusePortalDomain(f.ctx, nullable.NewNullableWithValue(*id)); !isValidationError(err) {
		t.Fatalf("a template must not use a portal domain, got %v", err)
	}
	if err := f.domains.CampaignTemplateService.refusePortalDomain(f.ctx, nullable.NewNullableWithValue(lure)); err != nil {
		t.Fatalf("a template may use a regular domain: %v", err)
	}
	options := &Option{Common: f.domains.Common, OptionRepository: f.options, DomainRepository: f.domains.DomainRepository}
	if err := options.SetScimDomain(f.ctx, f.session, "portal.example.test"); !isValidationError(err) {
		t.Fatalf("SCIM must not use a portal domain, got %v", err)
	}
}

// TestDomainOverviewNamesPortalCompany checks the domain list names the
// company using each portal domain as its login host, and only on portal
// domains
func TestDomainOverviewNamesPortalCompany(t *testing.T) {
	f := newPortalFixture(t)
	hostC1 := f.domainOfType("portal-c1.test", model.DomainTypePortal, nil)
	hostC2 := f.domainOfType("portal-c2.test", model.DomainTypePortal, &f.c2)
	free := f.domainOfType("portal-free.test", model.DomainTypePortal, nil)
	regular := f.domainOfType("lure.test", model.DomainTypeRegular, nil)
	for company, host := range map[uuid.UUID]uuid.UUID{f.c1: hostC1, f.c2: hostC2} {
		c, h := company, host
		if _, err := f.policy.Upsert(f.ctx, f.session, &c, &model.CompanyPortalPolicy{DomainID: &h}); err != nil {
			t.Fatalf("assign login host: %v", err)
		}
	}

	result, err := f.domains.GetAllOverview(&f.c2, f.ctx, f.session, &vo.QueryArgs{Limit: 50})
	if err != nil {
		t.Fatalf("overview: %v", err)
	}
	got := map[uuid.UUID]*model.DomainOverview{}
	for _, row := range result.Rows {
		got[row.ID] = row
	}
	want := map[uuid.UUID]uuid.UUID{hostC1: f.c1, hostC2: f.c2}
	for id, company := range want {
		row := got[id]
		if row == nil || row.PortalCompanyID == nil || *row.PortalCompanyID != company || row.PortalCompanyName == "" {
			t.Fatalf("domain %s should name company %s, got %+v", id, company, row)
		}
	}
	for _, id := range []uuid.UUID{free, regular} {
		if row := got[id]; row == nil || row.PortalCompanyID != nil || row.PortalCompanyName != "" {
			t.Fatalf("domain %s should name no company, got %+v", id, row)
		}
	}
	if _, err := f.domains.GetAllOverview(nil, f.ctx, sessionWithRole(data.RoleCompanyUser), &vo.QueryArgs{Limit: 50}); err == nil {
		t.Fatal("a session without the global permission must be refused")
	}
}

// TestPortalSharedHostDomainRules checks the shared login host domain can
// not be retyped or deleted while it is set and is marked in the list
func TestPortalSharedHostDomainRules(t *testing.T) {
	f := newPortalFixture(t)
	shared := f.domainOfType("clients.example.test", model.DomainTypePortal, nil)
	f.domainOfType("portal.example.test", model.DomainTypePortal, nil)
	if _, err := f.policy.SetSharedHost(f.ctx, f.session, &shared); err != nil {
		t.Fatal(err)
	}
	toRegular := &model.Domain{Type: nullable.NewNullableWithValue(*vo.NewString32Must(model.DomainTypeRegular))}
	if err := f.domains.UpdateByID(f.ctx, f.session, &shared, toRegular); !isValidationError(err) || !strings.Contains(err.Error(), "shared portal login host") {
		t.Fatalf("the shared host must not be retyped, got %v", err)
	}
	if err := f.domains.DeleteByID(f.ctx, f.session, &shared); !isValidationError(err) || !strings.Contains(err.Error(), "shared portal login host") {
		t.Fatalf("the shared host must not be deleted, got %v", err)
	}
	result, err := f.domains.GetAllOverview(nil, f.ctx, f.session, &vo.QueryArgs{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range result.Rows {
		if row.PortalShared != (row.ID == shared) {
			t.Fatalf("portalShared of %s: %v", row.Name, row.PortalShared)
		}
	}
	// once removed the domain is free again
	if _, err := f.policy.SetSharedHost(f.ctx, f.session, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.domains.UpdateByID(f.ctx, f.session, &shared, toRegular); err != nil {
		t.Fatalf("a former shared host should be retyped: %v", err)
	}
}
