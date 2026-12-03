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
