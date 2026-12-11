package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/password"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/vo"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"gorm.io/gorm"
)

// fakePortalSessions records which portal sessions were ended
type fakePortalSessions struct {
	mu        sync.Mutex
	users     []uuid.UUID
	companies []uuid.UUID
}

func (f *fakePortalSessions) ExpireByUserID(_ context.Context, userID *uuid.UUID, _ *uuid.UUID) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.users = append(f.users, *userID)
	return 1, nil
}

func (f *fakePortalSessions) ExpireByCompanyID(_ context.Context, companyID *uuid.UUID) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.companies = append(f.companies, *companyID)
	return 1, nil
}

func (f *fakePortalSessions) ListByUserID(context.Context, *uuid.UUID, *vo.QueryArgs) (*model.Result[model.PortalUserSession], error) {
	return model.NewEmptyResult[model.PortalUserSession](), nil
}

func (f *fakePortalSessions) expiredUser(id uuid.UUID) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u == id {
			return true
		}
	}
	return false
}

func (f *fakePortalSessions) expiredCompany(id uuid.UUID) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.companies {
		if c == id {
			return true
		}
	}
	return false
}

// portalFixture has two companies, the portal services and the tables they
// use
type portalFixture struct {
	*companyScopeFixture
	audit    *bytes.Buffer
	hooks    *PortalHooks
	sessions *fakePortalSessions
	changes  []PortalChange
	domains  *Domain
	policy   *PortalPolicy
	admins   *CompanyAdmin
	options  *repository.Option
	users    *repository.User
}

func newPortalFixture(t *testing.T) *portalFixture {
	t.Helper()
	base := newCompanyScopeFixture(t)
	if err := base.db.AutoMigrate(
		&database.Option{},
		&database.Role{},
		&database.User{},
		&database.Passkey{},
		&database.CompanyPortalPolicy{},
		&database.CompanyPortalPolicyAllowDeny{},
		&database.CompanyPortalSSO{},
		&database.CompanyPortalSSODomain{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := (&database.CompanyPortalPolicy{}).Migrate(base.db); err != nil {
		t.Fatalf("extra migrate: %v", err)
	}
	for _, name := range []string{data.RoleSuperAdministrator, data.RoleCompanyUser} {
		id := uuid.New()
		if err := base.db.Create(&database.Role{ID: &id, Name: name}).Error; err != nil {
			t.Fatalf("role: %v", err)
		}
	}
	audit := &bytes.Buffer{}
	common := Common{
		Logger: zap.NewNop().Sugar(),
		AuditLogger: zap.New(zapcore.NewCore(
			zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()),
			zapcore.Lock(zapcore.AddSync(audit)),
			zapcore.InfoLevel,
		)).Sugar(),
	}
	sessions := &fakePortalSessions{}
	hooks := NewPortalHooks()
	hooks.SetSessionStore(sessions)
	f := &portalFixture{
		companyScopeFixture: base,
		audit:               audit,
		hooks:               hooks,
		sessions:            sessions,
		options:             &repository.Option{DB: base.db},
		users:               &repository.User{DB: base.db},
	}
	hooks.OnChange(func(_ context.Context, change PortalChange) {
		f.changes = append(f.changes, change)
	})
	policyRepo := &repository.CompanyPortalPolicy{DB: base.db}
	companyRepo := &repository.Company{DB: base.db}
	domainRepo := &repository.Domain{DB: base.db}
	f.domains = &Domain{
		Common:                 common,
		DomainRepository:       domainRepo,
		CompanyRepository:      companyRepo,
		OptionRepository:       f.options,
		TemplateService:        &Template{Common: common},
		PortalPolicyRepository: policyRepo,
		PortalHooks:            hooks,
		CampaignTemplateService: &CampaignTemplate{
			Common:                     common,
			CampaignTemplateRepository: &repository.CampaignTemplate{DB: base.db},
		},
		AdminHosts: func() []string { return []string{testAdminHost} },
	}
	f.policy = &PortalPolicy{
		Common:                 common,
		PortalPolicyRepository: policyRepo,
		CompanyRepository:      companyRepo,
		DomainRepository:       domainRepo,
		DomainService:          f.domains,
		SSORepository:          &repository.CompanyPortalSSO{DB: base.db},
		PortalHooks:            hooks,
		AllowDenyRepository:    &repository.AllowDeny{DB: base.db},
	}
	f.admins = &CompanyAdmin{
		Common:            common,
		UserRepository:    f.users,
		RoleRepository:    &repository.Role{DB: base.db},
		CompanyRepository: companyRepo,
		PasswordHasher:    password.NewHasherWithDefaultValues(),
		PortalHooks:       hooks,
		PasskeyService:    &Passkey{Common: common, Repository: &repository.Passkey{DB: base.db}},
	}
	return f
}

// domainOfType stores a domain of the type, owned by companyID or global
func (f *portalFixture) domainOfType(name string, domainType string, companyID *uuid.UUID) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	f.create(&database.Domain{
		ID: id, CreatedAt: &f.now, UpdatedAt: &f.now, Name: name, Type: domainType, CompanyID: companyID,
	})
	return id
}

func boolp(v bool) *bool           { return &v }
func strp(v string) *string        { return &v }
func uuidp(v uuid.UUID) *uuid.UUID { return &v }

// TestPortalPolicyResolveAndInherit checks the company value wins, an unset
// field comes from global, then built in, and the login host is never
// inherited
func TestPortalPolicyResolveAndInherit(t *testing.T) {
	f := newPortalFixture(t)
	host := f.domainOfType("portal.example.test", model.DomainTypePortal, nil)

	got, err := f.policy.Resolve(f.ctx, &f.c1)
	if err != nil {
		t.Fatalf("resolve empty: %v", err)
	}
	if got.Enabled || got.ResultsDetail != model.PortalResultsAggregate || !got.ViewPrograms ||
		got.Sources[model.PortalPolicyFieldEnabled] != model.PortalPolicySourceBuiltin || got.DomainID != nil {
		t.Fatalf("nothing stored should resolve to built in values, got %+v", got)
	}
	// upcoming is shown and test campaigns are not by default; event times
	// are on by default but need named detail
	if !got.ShowUpcoming || got.ShowTestCampaigns || got.ShowEventTimes ||
		got.Sources[model.PortalPolicyFieldShowTestCampaigns] != model.PortalPolicySourceBuiltin {
		t.Fatalf("built in upcoming, test campaigns or event times, got %+v", got)
	}
	if got.CampaignDetails != model.PortalCampaignDetailsAlways ||
		got.Sources[model.PortalPolicyFieldCampaignDetails] != model.PortalPolicySourceBuiltin {
		t.Fatalf("campaign details are always shown by default, got %+v", got)
	}

	if _, err := f.policy.Upsert(f.ctx, f.session, nil, &model.CompanyPortalPolicy{
		ResultsDetail:   strp(model.PortalResultsNamed),
		ShowEventTimes:  boolp(true),
		ViewPrograms:    boolp(false),
		CampaignDetails: strp(model.PortalCampaignDetailsOff),
	}); err != nil {
		t.Fatalf("upsert global: %v", err)
	}
	view, err := f.policy.Upsert(f.ctx, f.session, &f.c1, &model.CompanyPortalPolicy{
		Enabled:           boolp(true),
		DomainID:          &host,
		ShowEventClient:   boolp(true),
		ShowTestCampaigns: boolp(true),
		CampaignDetails:   strp(model.PortalCampaignDetailsAfterClose),
	})
	if err != nil {
		t.Fatalf("upsert company: %v", err)
	}
	r := view.Resolved
	if r.CampaignDetails != model.PortalCampaignDetailsAfterClose ||
		r.Sources[model.PortalPolicyFieldCampaignDetails] != model.PortalPolicySourceCompany {
		t.Fatalf("campaign details should come from the company, got %+v", r)
	}
	if !r.ShowTestCampaigns || r.Sources[model.PortalPolicyFieldShowTestCampaigns] != model.PortalPolicySourceCompany {
		t.Fatalf("test campaigns should come from the company, got %+v", r)
	}
	if !r.Enabled || r.Sources[model.PortalPolicyFieldEnabled] != model.PortalPolicySourceCompany {
		t.Fatalf("enabled should come from the company, got %+v", r)
	}
	if r.ResultsDetail != model.PortalResultsNamed || r.Sources[model.PortalPolicyFieldResultsDetail] != model.PortalPolicySourceGlobal {
		t.Fatalf("results detail should come from global, got %+v", r)
	}
	if !r.ShowEventTimes || !r.ShowEventClient || r.ViewPrograms || !r.ViewRecipients ||
		r.Sources[model.PortalPolicyFieldViewRecipients] != model.PortalPolicySourceBuiltin {
		t.Fatalf("unexpected resolve %+v", r)
	}
	if r.DomainID == nil || *r.DomainID != host || !r.IsActive() {
		t.Fatalf("login host should be the company one, got %+v", r)
	}
	// another company sees the global values and no login host
	r2, err := f.policy.Resolve(f.ctx, &f.c2)
	if err != nil {
		t.Fatalf("resolve c2: %v", err)
	}
	if r2.Enabled || r2.DomainID != nil || r2.ResultsDetail != model.PortalResultsNamed || r2.ShowTestCampaigns ||
		r2.CampaignDetails != model.PortalCampaignDetailsOff {
		t.Fatalf("c2 should only see global, got %+v", r2)
	}

	// a parent turned off later narrows the inherited dependent on read
	if _, err := f.policy.Upsert(f.ctx, f.session, nil, &model.CompanyPortalPolicy{
		ResultsDetail: strp(model.PortalResultsGrouped),
	}); err != nil {
		t.Fatalf("upsert global again: %v", err)
	}
	r, err = f.policy.Resolve(f.ctx, &f.c1)
	if err != nil {
		t.Fatalf("resolve after narrowing: %v", err)
	}
	if r.ShowEventTimes || r.ShowEventClient {
		t.Fatalf("event times need named, got %+v", r)
	}
	// named alone shows event times, the built in value
	if _, err := f.policy.Upsert(f.ctx, f.session, nil, &model.CompanyPortalPolicy{
		ResultsDetail: strp(model.PortalResultsNamed),
	}); err != nil {
		t.Fatalf("upsert global named: %v", err)
	}
	if r2, _ = f.policy.Resolve(f.ctx, &f.c2); !r2.ShowEventTimes || r2.ShowEventClient ||
		r2.Sources[model.PortalPolicyFieldShowEventTimes] != model.PortalPolicySourceBuiltin {
		t.Fatalf("named should show event times by default, got %+v", r2)
	}

	// deleting the company row drops the login host and ends its sessions
	if err := f.policy.Delete(f.ctx, f.session, &f.c1); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if !f.sessions.expiredCompany(f.c1) {
		t.Fatal("removing the login host must end the company portal sessions")
	}
	r, _ = f.policy.Resolve(f.ctx, &f.c1)
	if r.DomainID != nil || r.Enabled {
		t.Fatalf("company row should be gone, got %+v", r)
	}
	if len(f.changes) == 0 || f.changes[len(f.changes)-1].Kind != PortalChangePolicy {
		t.Fatalf("listeners should hear of policy changes, got %+v", f.changes)
	}
}

// TestPortalPolicyGuards checks field and dependent validation, the login
// host rules, unknown companies and the permission check
func TestPortalPolicyGuards(t *testing.T) {
	f := newPortalFixture(t)
	globalHost := f.domainOfType("portal.example.test", model.DomainTypePortal, nil)
	c1Host := f.domainOfType("portal.c1.test", model.DomainTypePortal, &f.c1)
	c2Host := f.domainOfType("portal.c2.test", model.DomainTypePortal, &f.c2)
	regular := f.domainOfType("lure.example.test", model.DomainTypeRegular, nil)

	for name, tc := range map[string]struct {
		company *uuid.UUID
		in      *model.CompanyPortalPolicy
	}{
		"unknown detail":             {&f.c1, &model.CompanyPortalPolicy{ResultsDetail: strp("everything")}},
		"unknown campaign details":   {nil, &model.CompanyPortalPolicy{CampaignDetails: strp("sometimes")}},
		"global with a login host":   {nil, &model.CompanyPortalPolicy{DomainID: &globalHost}},
		"global turned on":           {nil, &model.CompanyPortalPolicy{Enabled: boolp(true)}},
		"global turned off":          {nil, &model.CompanyPortalPolicy{Enabled: boolp(false)}},
		"on without a login host":    {&f.c1, &model.CompanyPortalPolicy{Enabled: boolp(true)}},
		"times without named":        {&f.c1, &model.CompanyPortalPolicy{ShowEventTimes: boolp(true)}},
		"client without times":       {&f.c1, &model.CompanyPortalPolicy{ResultsDetail: strp(model.PortalResultsNamed), ShowEventTimes: boolp(false), ShowEventClient: boolp(true)}},
		"global times without named": {nil, &model.CompanyPortalPolicy{ShowEventTimes: boolp(true)}},
		"regular domain":             {&f.c1, &model.CompanyPortalPolicy{DomainID: &regular}},
		"other company domain":       {&f.c1, &model.CompanyPortalPolicy{DomainID: &c2Host}},
		"missing domain":             {&f.c1, &model.CompanyPortalPolicy{DomainID: uuidp(uuid.New())}},
	} {
		if _, err := f.policy.Upsert(f.ctx, f.session, tc.company, tc.in); !isValidationError(err) {
			t.Errorf("%s: want validation error, got %v", name, err)
		}
	}
	// the whole chain at once is fine
	if _, err := f.policy.Upsert(f.ctx, f.session, &f.c1, &model.CompanyPortalPolicy{
		DomainID:        &c1Host,
		ResultsDetail:   strp(model.PortalResultsNamed),
		ShowEventTimes:  boolp(true),
		ShowEventClient: boolp(true),
	}); err != nil {
		t.Fatalf("valid company row: %v", err)
	}
	// a login host serves one company only
	if _, err := f.policy.Upsert(f.ctx, f.session, &f.c2, &model.CompanyPortalPolicy{DomainID: &globalHost}); err != nil {
		t.Fatalf("global portal domain for c2: %v", err)
	}
	if _, err := f.policy.Upsert(f.ctx, f.session, &f.c1, &model.CompanyPortalPolicy{DomainID: &globalHost}); !isValidationError(err) {
		t.Fatalf("a login host of another company must be refused, got %v", err)
	}
	// saving the same row again keeps its own login host
	if _, err := f.policy.Upsert(f.ctx, f.session, &f.c2, &model.CompanyPortalPolicy{DomainID: &globalHost, Enabled: boolp(true)}); err != nil {
		t.Fatalf("resave c2: %v", err)
	}
	// clearing the login host of a portal that is on is refused, the row
	// keeps its host
	_, err := f.policy.Upsert(f.ctx, f.session, &f.c2, &model.CompanyPortalPolicy{Enabled: boolp(true)})
	if !isValidationError(err) || !strings.Contains(err.Error(), "pick a login host") {
		t.Fatalf("clearing the host of a portal that is on: want validation error, got %v", err)
	}
	if r, _ := f.policy.Resolve(f.ctx, &f.c2); !r.IsActive() || *r.DomainID != globalHost {
		t.Fatalf("a refused save must keep the portal, got %+v", r)
	}
	// turned off, the host may be cleared
	if _, err := f.policy.Upsert(f.ctx, f.session, &f.c2, &model.CompanyPortalPolicy{Enabled: boolp(false)}); err != nil {
		t.Fatalf("off without a host: %v", err)
	}

	unknown := uuid.New()
	if _, err := f.policy.Upsert(f.ctx, f.session, &unknown, &model.CompanyPortalPolicy{}); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("unknown company upsert: want not found, got %v", err)
	}
	if _, err := f.policy.Get(f.ctx, f.session, &unknown); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("unknown company get: want not found, got %v", err)
	}
	companyUser := sessionWithRole(data.RoleCompanyUser)
	if _, err := f.policy.Get(f.ctx, companyUser, &f.c1); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("company admin get: want refused, got %v", err)
	}
	if _, err := f.policy.Upsert(f.ctx, companyUser, nil, &model.CompanyPortalPolicy{}); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("company admin upsert: want refused, got %v", err)
	}
	if !strings.Contains(f.audit.String(), "PortalPolicy.Upsert") {
		t.Fatal("policy saves must be audited")
	}
}

// TestPortalPolicyDisableEndsSessions checks turning a portal off ends that
// company's portal sessions, and a change that keeps access does not
func TestPortalPolicyDisableEndsSessions(t *testing.T) {
	f := newPortalFixture(t)
	host := f.domainOfType("portal.example.test", model.DomainTypePortal, nil)
	if _, err := f.policy.Upsert(f.ctx, f.session, &f.c1, &model.CompanyPortalPolicy{Enabled: boolp(true), DomainID: &host}); err != nil {
		t.Fatalf("company: %v", err)
	}
	if _, err := f.policy.Upsert(f.ctx, f.session, &f.c1, &model.CompanyPortalPolicy{Enabled: boolp(true), DomainID: &host, ViewPrograms: boolp(false)}); err != nil {
		t.Fatalf("company change: %v", err)
	}
	if _, err := f.policy.Upsert(f.ctx, f.session, nil, &model.CompanyPortalPolicy{ViewRecipients: boolp(false)}); err != nil {
		t.Fatalf("global change: %v", err)
	}
	if f.sessions.expiredCompany(f.c1) {
		t.Fatal("a change that keeps the portal on must not end sessions")
	}
	if _, err := f.policy.Upsert(f.ctx, f.session, &f.c1, &model.CompanyPortalPolicy{Enabled: boolp(false), DomainID: &host}); err != nil {
		t.Fatalf("company off: %v", err)
	}
	if !f.sessions.expiredCompany(f.c1) {
		t.Fatal("turning the portal off must end the company sessions")
	}
}

// TestPortalPolicyGlobalEnabledIgnored checks a company is never turned on
// by the global row: a global enabled left in the database is ignored on
// resolve and the global view leaves the company only fields out
func TestPortalPolicyGlobalEnabledIgnored(t *testing.T) {
	f := newPortalFixture(t)
	host := f.domainOfType("portal.example.test", model.DomainTypePortal, nil)
	if _, err := f.policy.Upsert(f.ctx, f.session, &f.c1, &model.CompanyPortalPolicy{DomainID: &host}); err != nil {
		t.Fatalf("company: %v", err)
	}
	// written past the service, which refuses it
	if _, err := f.policy.PortalPolicyRepository.Upsert(f.ctx, nil, &model.CompanyPortalPolicy{Enabled: boolp(true)}); err != nil {
		t.Fatalf("global row: %v", err)
	}
	r, err := f.policy.Resolve(f.ctx, &f.c1)
	if err != nil {
		t.Fatal(err)
	}
	if r.Enabled || r.IsActive() || r.Sources[model.PortalPolicyFieldEnabled] != model.PortalPolicySourceBuiltin {
		t.Fatalf("a global enabled must not turn a company on, got %+v", r)
	}
	auth := &PortalAuth{
		PortalPolicyRepository: f.policy.PortalPolicyRepository,
		DomainRepository:       f.policy.DomainRepository,
		CompanyRepository:      f.policy.CompanyRepository,
	}
	if hosts, err := auth.LoadHosts(f.ctx); err != nil || len(hosts) != 0 {
		t.Fatalf("no host may be served from a global enabled: %v %v", hosts, err)
	}

	view, err := f.policy.Get(f.ctx, f.session, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var parts map[string]map[string]any
	if err := json.Unmarshal(raw, &parts); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"policy", "resolved"} {
		for _, key := range []string{"enabled", "domainID", "useSharedHost", "loginDomainID", "companyID"} {
			if _, ok := parts[part][key]; ok {
				t.Fatalf("the global view must leave out %s.%s: %s", part, key, raw)
			}
		}
	}
	if !strings.Contains(string(raw), `"resultsDetail"`) {
		t.Fatalf("the global view must keep the shared fields: %s", raw)
	}
	view, err = f.policy.Get(f.ctx, f.session, &f.c1)
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ = json.Marshal(view); !strings.Contains(string(raw), `"enabled"`) || !strings.Contains(string(raw), `"domainID"`) {
		t.Fatalf("the company view must keep enabled and the login host: %s", raw)
	}

}

// TestPortalDomainCheck checks the registrable domain warning lists other
// non portal domains on the same registrable domain only, and refuses a
// domain of another company
func TestPortalDomainCheck(t *testing.T) {
	f := newPortalFixture(t)
	host := f.domainOfType("portal.example.co.uk", model.DomainTypePortal, nil)
	f.domainOfType("login.example.co.uk", model.DomainTypeRegular, nil)
	f.domainOfType("other.example.co.uk", model.DomainTypePortal, nil)
	f.domainOfType("example.org", model.DomainTypeRegular, nil)
	foreign := f.domainOfType("portal.c2.test", model.DomainTypePortal, &f.c2)

	check, err := f.policy.GetDomainCheck(f.ctx, f.session, &f.c1, &host)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if check.RegistrableDomain != "example.co.uk" || check.SharedCount != 1 ||
		len(check.SharedWith) != 1 || check.SharedWith[0] != "login.example.co.uk" {
		t.Fatalf("unexpected check %+v", check)
	}
	if _, err := f.policy.GetDomainCheck(f.ctx, f.session, &f.c1, &foreign); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("a domain of another company must be not found, got %v", err)
	}
	empty, err := f.policy.GetDomainCheck(f.ctx, f.session, &f.c1, nil)
	if err != nil || empty.RegistrableDomain != "" {
		t.Fatalf("no login host should give an empty check, got %+v %v", empty, err)
	}
}

// TestPortalSharedHostSetting checks the shared login host rules: only a
// global portal domain that is no company's own host, a company picks
// either its own host or the shared one, removal is refused while a
// company picks it, and the sessions of companies that lose their host end
func TestPortalSharedHostSetting(t *testing.T) {
	f := newPortalFixture(t)
	shared := f.domainOfType("clients.example.test", model.DomainTypePortal, nil)
	shared2 := f.domainOfType("clients2.example.test", model.DomainTypePortal, nil)
	own := f.domainOfType("portal.example.test", model.DomainTypePortal, nil)
	ofCompany := f.domainOfType("portal.c1.example.test", model.DomainTypePortal, &f.c1)
	regular := f.domainOfType("lure.example.test", model.DomainTypeRegular, nil)

	// a company picks the shared host only while one is set
	if _, err := f.policy.Upsert(f.ctx, f.session, &f.c2, &model.CompanyPortalPolicy{
		Enabled: boolp(true), UseSharedHost: boolp(true),
	}); !isValidationError(err) || !strings.Contains(err.Error(), "no shared login host") {
		t.Fatalf("shared host without one set: %v", err)
	}
	if _, err := f.policy.Upsert(f.ctx, f.session, &f.c1, &model.CompanyPortalPolicy{Enabled: boolp(true), DomainID: &own}); err != nil {
		t.Fatal(err)
	}
	for name, id := range map[string]uuid.UUID{
		"regular domain":    regular,
		"domain of company": ofCompany,
		"own host of c1":    own,
		"unknown domain":    uuid.New(),
	} {
		if _, err := f.policy.SetSharedHost(f.ctx, f.session, &id); !isValidationError(err) {
			t.Errorf("%s as shared host: %v", name, err)
		}
	}
	if _, err := f.policy.SetSharedHost(f.ctx, sessionWithRole(data.RoleCompanyUser), &shared); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("shared host without the global permission: %v", err)
	}
	view, err := f.policy.SetSharedHost(f.ctx, f.session, &shared)
	if err != nil || view.SharedHost == nil || view.SharedHost.Name != "clients.example.test" || view.SharedHost.Companies != 0 {
		t.Fatalf("set shared host: %+v %v", view, err)
	}
	if !strings.Contains(f.audit.String(), "PortalPolicy.SetSharedHost") {
		t.Fatal("the shared host change must be audited")
	}
	// the shared host is no company's own host, and a company has one host
	if _, err := f.policy.Upsert(f.ctx, f.session, &f.c2, &model.CompanyPortalPolicy{Enabled: boolp(true), DomainID: &shared}); !isValidationError(err) {
		t.Fatalf("shared host as own host: %v", err)
	}
	if _, err := f.policy.Upsert(f.ctx, f.session, &f.c2, &model.CompanyPortalPolicy{
		Enabled: boolp(true), UseSharedHost: boolp(true), DomainID: &shared2,
	}); !isValidationError(err) {
		t.Fatalf("own and shared host together: %v", err)
	}
	// the global row never takes the company fields or the shared host
	if _, err := f.policy.Upsert(f.ctx, f.session, nil, &model.CompanyPortalPolicy{UseSharedHost: boolp(true)}); !isValidationError(err) {
		t.Fatalf("global useSharedHost: %v", err)
	}
	if _, err := f.policy.Upsert(f.ctx, f.session, nil, &model.CompanyPortalPolicy{SharedDomainID: &shared2}); !isValidationError(err) {
		t.Fatalf("global sharedDomainID through the policy: %v", err)
	}
	cview, err := f.policy.Upsert(f.ctx, f.session, &f.c2, &model.CompanyPortalPolicy{Enabled: boolp(true), UseSharedHost: boolp(true)})
	if err != nil {
		t.Fatal(err)
	}
	r := cview.Resolved
	if !r.IsActive() || !r.UseSharedHost || r.DomainID != nil || r.LoginDomainID == nil || *r.LoginDomainID != shared {
		t.Fatalf("company on the shared host: %+v", r)
	}
	// a global policy save or delete keeps the shared host
	if _, err := f.policy.Upsert(f.ctx, f.session, nil, &model.CompanyPortalPolicy{ResultsDetail: strp(model.PortalResultsNamed)}); err != nil {
		t.Fatal(err)
	}
	if err := f.policy.Delete(f.ctx, f.session, nil); err != nil {
		t.Fatal(err)
	}
	gview, err := f.policy.Get(f.ctx, f.session, nil)
	if err != nil || gview.SharedHost.DomainID == nil || *gview.SharedHost.DomainID != shared || gview.SharedHost.Companies != 1 {
		t.Fatalf("global policy delete must keep the shared host: %+v %v", gview.SharedHost, err)
	}
	if gview.Resolved.ResultsDetail != model.PortalResultsAggregate {
		t.Fatal("global policy delete must clear the policy fields")
	}
	// removal is refused while a company picks it
	if _, err := f.policy.SetSharedHost(f.ctx, f.session, nil); !isValidationError(err) || !strings.Contains(err.Error(), "1 companies") {
		t.Fatalf("removal while in use: %v", err)
	}
	// moving the shared host ends the sessions of the companies on it, not
	// of the company on its own host
	f.sessions.companies = nil
	if _, err := f.policy.SetSharedHost(f.ctx, f.session, &shared2); err != nil {
		t.Fatal(err)
	}
	if !f.sessions.expiredCompany(f.c2) || f.sessions.expiredCompany(f.c1) {
		t.Fatalf("moved shared host: ended %v", f.sessions.companies)
	}
	if r, _ := f.policy.Resolve(f.ctx, &f.c2); r.LoginDomainID == nil || *r.LoginDomainID != shared2 {
		t.Fatalf("company follows the moved shared host: %+v", r)
	}
	// a company that moves to its own host loses its shared host sessions
	f.sessions.companies = nil
	if _, err := f.policy.Upsert(f.ctx, f.session, &f.c2, &model.CompanyPortalPolicy{Enabled: boolp(true), DomainID: &shared}); err != nil {
		t.Fatal(err)
	}
	if !f.sessions.expiredCompany(f.c2) {
		t.Fatal("moving to an own host must end the shared host sessions")
	}
	// with no company on it the shared host can go, a company left picking
	// it fails closed
	view, err = f.policy.SetSharedHost(f.ctx, f.session, nil)
	if err != nil || view.SharedHost.DomainID != nil {
		t.Fatalf("removal when unused: %+v %v", view, err)
	}
	if err := f.db.Model(&database.CompanyPortalPolicy{}).Where("company_id = ?", f.c2.String()).
		Updates(map[string]any{"domain_id": nil, "use_shared_host": true}).Error; err != nil {
		t.Fatal(err)
	}
	if r, _ := f.policy.Resolve(f.ctx, &f.c2); r.IsActive() {
		t.Fatalf("a company on a removed shared host must be off: %+v", r)
	}
	if len(f.changes) == 0 || f.changes[len(f.changes)-1].Kind != PortalChangePolicy {
		t.Fatal("shared host changes must reach the listeners")
	}
}

// TestPortalSharedHostRefusesSSOOnlyWithoutEmailDomain checks a company
// with SSO only and no SSO email domain can not move to the shared login
// host, where the email domain picks the company and no one of it could
// sign in, and can once it has a domain
func TestPortalSharedHostRefusesSSOOnlyWithoutEmailDomain(t *testing.T) {
	f := newPortalFixture(t)
	shared := f.domainOfType("clients.example.test", model.DomainTypePortal, nil)
	if _, err := f.policy.SetSharedHost(f.ctx, f.session, &shared); err != nil {
		t.Fatal(err)
	}
	ssoRepo := f.policy.SSORepository
	if _, err := ssoRepo.Upsert(f.ctx, f.c1, &model.CompanyPortalSSO{
		Enabled: true, Preset: model.PortalSSOPresetOIDC, IssuerURL: "https://idp.example.test", ClientID: "c", SSOOnly: true,
	}); err != nil {
		t.Fatal(err)
	}
	move := func(enabled bool) error {
		_, err := f.policy.Upsert(f.ctx, f.session, &f.c1, &model.CompanyPortalPolicy{
			Enabled: boolp(enabled), UseSharedHost: boolp(true),
		})
		return err
	}
	for _, enabled := range []bool{true, false} {
		if err := move(enabled); !isValidationError(err) || !strings.Contains(err.Error(), "SSO only") {
			t.Fatalf("shared host with SSO only and no email domain (portal on %v): %v", enabled, err)
		}
	}
	if r, _ := f.policy.Resolve(f.ctx, &f.c1); r.UseSharedHost {
		t.Fatal("the refused move was stored")
	}
	if err := ssoRepo.ReplaceEmailDomains(f.ctx, f.c1, []string{"c1.example.test"}); err != nil {
		t.Fatal(err)
	}
	if err := move(true); err != nil {
		t.Fatalf("shared host with an email domain: %v", err)
	}
	// SSO on but not only, without a domain, may use the shared host
	if _, err := ssoRepo.Upsert(f.ctx, f.c2, &model.CompanyPortalSSO{
		Enabled: true, Preset: model.PortalSSOPresetOIDC, IssuerURL: "https://idp.example.test", ClientID: "c",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.policy.Upsert(f.ctx, f.session, &f.c2, &model.CompanyPortalPolicy{
		Enabled: boolp(true), UseSharedHost: boolp(true),
	}); err != nil {
		t.Fatal(err)
	}
}
