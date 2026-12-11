package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/api"
	"github.com/phishingclub/phishingclub/cache"
	"github.com/phishingclub/phishingclub/config"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/middleware"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/password"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/service"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/utils"
	"github.com/phishingclub/phishingclub/vo"
	"github.com/pquerna/otp/totp"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

const (
	portalTestPassword = "portal-test-password-1"
	portalTestSecret   = "JBSWY3DPEHPK3PXP"
)

// portalAppFixture serves the portal of c1 on portal.c1.test and of c2 on
// portal.c2.test through the host dispatch, with a stand in phishing
// engine that records every request it gets
type portalAppFixture struct {
	t        *testing.T
	ctx      context.Context
	db       *gorm.DB
	now      time.Time
	c1, c2   uuid.UUID
	auth     *service.PortalAuth
	sso      *service.PortalSSO
	branding *service.Branding
	dispatch *PortalDispatch
	https    http.Handler
	http     http.Handler
	phished  []string
	roles    map[string]*uuid.UUID
}

func newPortalAppFixture(t *testing.T) *portalAppFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dsn := filepath.Join(t.TempDir(), "portal.db") + "?_foreign_keys=OFF&_busy_timeout=5000"
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := db.AutoMigrate(
		&database.Company{},
		&database.Domain{},
		&database.Role{},
		&database.User{},
		&database.Passkey{},
		&database.Session{},
		&database.CompanyPortalPolicy{},
		&database.CompanyPortalPolicyAllowDeny{},
		&database.AllowDeny{},
		&database.PortalSession{},
		&database.CompanyPortalSSO{},
		&database.CompanyPortalSSODomain{},
		&database.PortalBranding{},
		&database.Option{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := (&database.CompanyPortalPolicy{}).Migrate(db); err != nil {
		t.Fatal(err)
	}
	if err := (&database.PortalBranding{}).Migrate(db); err != nil {
		t.Fatal(err)
	}
	f := &portalAppFixture{t: t, ctx: context.Background(), db: db, now: time.Now().UTC(), roles: map[string]*uuid.UUID{}}
	for _, name := range []string{data.RoleSuperAdministrator, data.RoleCompanyUser} {
		id := uuid.New()
		f.create(&database.Role{ID: &id, Name: name})
		f.roles[name] = &id
	}
	f.c1, f.c2 = uuid.New(), uuid.New()
	f.create(&database.Company{ID: f.c1, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "c1", AssetsKey: "k1"})
	f.create(&database.Company{ID: f.c2, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "c2", AssetsKey: "k2"})
	f.portal(f.c1, "portal.c1.test")
	f.portal(f.c2, "portal.c2.test")

	log := zap.NewNop().Sugar()
	common := service.Common{Logger: log, AuditLogger: log}
	policy := &service.PortalPolicy{
		Common:                 common,
		PortalPolicyRepository: &repository.CompanyPortalPolicy{DB: db},
		CompanyRepository:      &repository.Company{DB: db},
		DomainRepository:       &repository.Domain{DB: db},
	}
	users := &repository.User{DB: db}
	f.auth = &service.PortalAuth{
		Common:                 common,
		SessionRepository:      &repository.PortalSession{DB: db},
		UserRepository:         users,
		CompanyRepository:      &repository.Company{DB: db},
		DomainRepository:       &repository.Domain{DB: db},
		PortalPolicyRepository: &repository.CompanyPortalPolicy{DB: db},
		PolicyService:          policy,
		UserService:            &service.User{Common: common, UserRepository: users, TOTPReplayCache: service.NewTOTPReplayCache()},
		PasswordVerifier:       password.NewArgon2Verifier(),
		PasswordHasher:         password.NewHasherWithDefaultValues(),
		PasskeyService:         &service.Passkey{Common: common, Repository: &repository.Passkey{DB: db}},
	}
	ssoRepo := &repository.CompanyPortalSSO{DB: db}
	policy.SSORepository = ssoRepo
	f.auth.SSORepository = ssoRepo
	f.sso = &service.PortalSSO{
		Common:            common,
		SSORepository:     ssoRepo,
		UserRepository:    users,
		CompanyRepository: &repository.Company{DB: db},
		DomainRepository:  &repository.Domain{DB: db},
		SessionRepository: &repository.PortalSession{DB: db},
		PolicyService:     policy,
		Auth:              f.auth,
	}
	f.branding = &service.Branding{
		Common:                   common,
		RootFolder:               filepath.Join(t.TempDir(), "branding"),
		OptionRepository:         &repository.Option{DB: db},
		FileService:              &service.File{Common: common},
		PortalBrandingRepository: &repository.PortalBranding{DB: db},
		CompanyRepository:        &repository.Company{DB: db},
	}
	f.serve(&config.Config{})
	return f
}

// serve builds the portal engine and the host dispatch with the config. The
// phishing engine behind them answers 418.
func (f *portalAppFixture) serve(conf *config.Config) {
	f.t.Helper()
	log := zap.NewNop().Sugar()
	engine, err := NewPortalEngine(conf, &Services{PortalAuth: f.auth, PortalSSO: f.sso, Branding: f.branding}, log, true)
	if err != nil {
		f.t.Fatal(err)
	}
	f.dispatch = NewPortalDispatch(engine, f.auth.LoadHosts, log)
	if err := f.dispatch.Reload(f.ctx); err != nil {
		f.t.Fatal(err)
	}
	phishing := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.phished = append(f.phished, r.Host+r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	})
	f.https = f.dispatch.Handler(phishing, true)
	f.http = f.dispatch.Handler(phishing, false)
}

func (f *portalAppFixture) create(row any) {
	f.t.Helper()
	if err := f.db.Create(row).Error; err != nil {
		f.t.Fatalf("create %T: %v", row, err)
	}
}

// portal stores a portal domain and an enabled policy for the company
func (f *portalAppFixture) portal(companyID uuid.UUID, host string) {
	domainID := uuid.New()
	f.create(&database.Domain{ID: domainID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: host, Type: "portal"})
	id := uuid.New()
	enabled := true
	f.create(&database.CompanyPortalPolicy{ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now, CompanyID: &companyID, Enabled: &enabled, DomainID: &domainID})
}

func (f *portalAppFixture) user(username string, role string, companyID *uuid.UUID) uuid.UUID {
	f.t.Helper()
	hash, err := password.NewHasherWithDefaultValues().Hash(portalTestPassword)
	if err != nil {
		f.t.Fatal(err)
	}
	id := uuid.New()
	f.create(&database.User{
		ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now, Name: username, Username: username,
		Email: username + "@example.test", PasswordHash: hash, RoleID: f.roles[role], CompanyID: companyID,
		TOTPEnabled: true, TOTPSecret: portalTestSecret,
	})
	return id
}

type portalRequest struct {
	method, host, path string
	body               any
	cookie             *http.Cookie
	header             map[string]string
	plain              bool // no X-Portal and no Origin
	remote             string
}

// deadlineRecorder is a recorder that takes a write deadline, as the
// connection of a real server does
type deadlineRecorder struct {
	*httptest.ResponseRecorder
}

func (deadlineRecorder) SetWriteDeadline(time.Time) error { return nil }

func (f *portalAppFixture) do(r portalRequest) *httptest.ResponseRecorder {
	f.t.Helper()
	var body *bytes.Reader
	if r.body != nil {
		b, _ := json.Marshal(r.body)
		body = bytes.NewReader(b)
	} else {
		body = bytes.NewReader(nil)
	}
	method := r.method
	if method == "" {
		method = http.MethodGet
	}
	req := httptest.NewRequest(method, "https://request.test"+r.path, body)
	req.Host = r.host
	if !r.plain {
		req.Header.Set("X-Portal", "1")
		req.Header.Set("Origin", "https://"+r.host)
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range r.header {
		req.Header.Set(k, v)
	}
	if r.cookie != nil {
		req.AddCookie(r.cookie)
	}
	if r.remote != "" {
		req.RemoteAddr = r.remote
	}
	rec := httptest.NewRecorder()
	f.https.ServeHTTP(deadlineRecorder{rec}, req)
	return rec
}

func portalCookieOf(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == service.PortalCookieName && c.Value != "" {
			return c
		}
	}
	t.Fatalf("no portal cookie in %d %s", rec.Code, rec.Body.String())
	return nil
}

// signIn logs in by password and TOTP over HTTP and returns the full cookie
// A TOTP code is used up once accepted, so a second login of the same user
// passes step 1 for the code of the next 30 seconds.
func (f *portalAppFixture) signIn(username, host string, step int) *http.Cookie {
	f.t.Helper()
	rec := f.do(portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/login",
		body: map[string]string{"username": username, "password": portalTestPassword}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"next":"totp"`) {
		f.t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	pending := portalCookieOf(f.t, rec)
	code, _ := totp.GenerateCode(portalTestSecret, time.Now().Add(time.Duration(step)*30*time.Second))
	rec = f.do(portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/login/totp",
		body: map[string]string{"code": code}, cookie: pending})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"next":"done"`) {
		f.t.Fatalf("totp: %d %s", rec.Code, rec.Body.String())
	}
	return portalCookieOf(f.t, rec)
}

// TestPortalHostDispatch checks a portal host never reaches the phishing
// engine, whatever the path, plain http only redirects, and other hosts
// never reach the portal
func TestPortalHostDispatch(t *testing.T) {
	f := newPortalAppFixture(t)
	for _, p := range []string{
		"/", "/login/", "/rbws/cr/rb", "/rbws/cr/rb/poll", "/api/v1/scim/v2/Users",
		"/lure?id=abc", "/static/logo.png", "/api/v1/session", "/x/y/z.js",
	} {
		for _, host := range []string{"portal.c1.test", "PORTAL.C1.TEST:443"} {
			rec := f.do(portalRequest{host: host, path: p, plain: true})
			if rec.Code == http.StatusTeapot {
				t.Errorf("%s%s reached the phishing engine", host, p)
			}
		}
	}
	if len(f.phished) != 0 {
		t.Fatalf("portal hosts reached the phishing engine: %v", f.phished)
	}
	// plain http on a portal host is only a redirect to https
	req := httptest.NewRequest(http.MethodPost, "http://portal.c1.test/api/portal/v1/login?a=b", nil)
	rec := httptest.NewRecorder()
	f.http.ServeHTTP(rec, req)
	if rec.Code != http.StatusPermanentRedirect || rec.Header().Get("Location") != "https://portal.c1.test/api/portal/v1/login?a=b" {
		t.Fatalf("http: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// other hosts never reach the portal
	for _, host := range []string{"phish.test", "portal.c1.test.evil.test", "", "bad:host:x"} {
		rec := f.do(portalRequest{host: host, path: "/api/portal/v1/session"})
		if rec.Code != http.StatusTeapot {
			t.Errorf("host %q: want the phishing engine, got %d", host, rec.Code)
		}
	}
}

// TestPortalHostDispatchReload checks the host set follows the policy, the
// domain type and the company delete mark after a reload
func TestPortalHostDispatchReload(t *testing.T) {
	f := newPortalAppFixture(t)
	reachesPortal := func() bool {
		f.phished = nil
		f.do(portalRequest{host: "portal.c1.test", path: "/api/portal/v1/session"})
		return len(f.phished) == 0
	}
	if !reachesPortal() {
		t.Fatal("an enabled portal must be served")
	}
	change := func(model any, where string, column string, value any) {
		t.Helper()
		if err := f.db.Model(model).Where(where, f.c1.String()).Update(column, value).Error; err != nil {
			t.Fatal(err)
		}
		f.dispatch.OnChange(f.ctx, service.PortalChange{Kind: service.PortalChangePolicy})
	}
	change(&database.CompanyPortalPolicy{}, "company_id = ?", "enabled", false)
	if reachesPortal() {
		t.Fatal("a disabled portal must fall through to the phishing engine")
	}
	change(&database.CompanyPortalPolicy{}, "company_id = ?", "enabled", true)
	if !reachesPortal() {
		t.Fatal("the portal must be back")
	}
	var policy database.CompanyPortalPolicy
	f.db.Where("company_id = ?", f.c1.String()).First(&policy)
	if err := f.db.Model(&database.Domain{}).Where("id = ?", policy.DomainID.String()).Update("type", "regular").Error; err != nil {
		t.Fatal(err)
	}
	f.dispatch.OnChange(f.ctx, service.PortalChange{Kind: service.PortalChangeDomain})
	if reachesPortal() {
		t.Fatal("a domain that is no longer a portal domain must not be served as one")
	}
	f.db.Model(&database.Domain{}).Where("id = ?", policy.DomainID.String()).Update("type", "portal")
	change(&database.Company{}, "id = ?", "deleting_at", time.Now().UTC())
	if reachesPortal() {
		t.Fatal("a company being deleted must not be served")
	}
	// a failed load serves no portal at all
	broken := NewPortalDispatch(http.NotFoundHandler(), func(context.Context) (map[string]service.PortalHost, error) {
		return nil, errors.New("db down")
	}, zap.NewNop().Sugar())
	if err := broken.Reload(f.ctx); err == nil {
		t.Fatal("want the load error")
	}
	if _, ok := broken.lookup("portal.c2.test"); ok {
		t.Fatal("a failed load must leave no host")
	}
}

// TestPortalHostDispatchRetry checks a failed load is retried in the
// background until it works, without a change event, and that Run stops
// with its context
func TestPortalHostDispatchRetry(t *testing.T) {
	companyID := uuid.New()
	var calls atomic.Int32
	d := NewPortalDispatch(http.NotFoundHandler(), func(context.Context) (map[string]service.PortalHost, error) {
		if calls.Add(1) <= 2 {
			return nil, errors.New("db down")
		}
		return map[string]service.PortalHost{"portal.c1.test": {Host: "portal.c1.test", CompanyID: companyID}}, nil
	}, zap.NewNop().Sugar())
	d.retryEvery = 10 * time.Millisecond
	if err := d.Reload(context.Background()); err == nil {
		t.Fatal("want the load error")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		d.Run(ctx)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if h, ok := d.lookup("portal.c1.test"); ok && h.CompanyID == companyID {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("hosts not restored after %d loads", calls.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	// a good load is not repeated before reloadEvery
	n := calls.Load()
	time.Sleep(50 * time.Millisecond)
	if calls.Load() != n {
		t.Fatal("a good set was loaded again before the full reload interval")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not stop with its context")
	}
}

// TestPortalEngineRequestChecks checks the X-Portal header, the origin
// check, headers, unknown API paths and robots.txt
func TestPortalEngineRequestChecks(t *testing.T) {
	f := newPortalAppFixture(t)
	f.user("alice", data.RoleCompanyUser, &f.c1)
	login := map[string]string{"username": "alice", "password": portalTestPassword}
	host := "portal.c1.test"
	for name, tc := range map[string]struct {
		req  portalRequest
		want int
	}{
		"no X-Portal on GET": {portalRequest{host: host, path: "/api/portal/v1/session", plain: true}, http.StatusForbidden},
		"no X-Portal on POST": {portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/login", body: login,
			plain: true, header: map[string]string{"Origin": "https://" + host}}, http.StatusForbidden},
		"no origin": {portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/login", body: login,
			plain: true, header: map[string]string{"X-Portal": "1"}}, http.StatusForbidden},
		"foreign origin": {portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/login", body: login,
			header: map[string]string{"Origin": "https://lure.c1.test"}}, http.StatusForbidden},
		"http origin": {portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/login", body: login,
			header: map[string]string{"Origin": "http://" + host}}, http.StatusForbidden},
		"null origin": {portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/login", body: login,
			header: map[string]string{"Origin": "null"}}, http.StatusForbidden},
		"other portal origin": {portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/login", body: login,
			header: map[string]string{"Origin": "https://portal.c2.test"}}, http.StatusForbidden},
		"foreign referer": {portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/login", body: login,
			plain: true, header: map[string]string{"X-Portal": "1", "Referer": "https://evil.test/login/"}}, http.StatusForbidden},
		"same referer": {portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/login", body: login,
			plain: true, header: map[string]string{"X-Portal": "1", "Referer": "https://" + host + "/login/"}}, http.StatusOK},
		"POST to a page path": {portalRequest{method: http.MethodPost, host: host, path: "/login/", plain: true}, http.StatusForbidden},
		"unknown API path":    {portalRequest{host: host, path: "/api/portal/v1/nope"}, http.StatusNotFound},
		"admin API path":      {portalRequest{host: host, path: "/api/v1/company"}, http.StatusOK},
		"navigation route":    {portalRequest{host: host, path: "/api/portal/v1/sso/login", plain: true}, http.StatusSeeOther},
		"branding image":      {portalRequest{host: host, path: "/api/portal/v1/branding/image/login-logo", plain: true}, http.StatusNotFound},
		"robots":              {portalRequest{host: host, path: "/robots.txt", plain: true}, http.StatusOK},
	} {
		rec := f.do(tc.req)
		if rec.Code != tc.want {
			t.Errorf("%s: want %d, got %d %s", name, tc.want, rec.Code, rec.Body.String())
		}
	}
	// an admin API path on the portal is only the app shell, never JSON
	rec := f.do(portalRequest{host: host, path: "/api/v1/company"})
	if strings.Contains(rec.Body.String(), `"success"`) || rec.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("admin path: %s", rec.Body.String())
	}
	rec = f.do(portalRequest{host: host, path: "/api/portal/v1/nope"})
	if !strings.Contains(rec.Body.String(), `"success":false`) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unknown API path must be a JSON 404 without detail: %s", rec.Body.String())
	}
	rec = f.do(portalRequest{host: host, path: "/robots.txt", plain: true})
	if !strings.Contains(rec.Body.String(), "Disallow: /") {
		t.Fatal("robots.txt must disallow everything")
	}
	h := rec.Header()
	if h.Get("Strict-Transport-Security") != "max-age=31536000" || h.Get("X-Robots-Tag") != "noindex, nofollow" ||
		!strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatalf("portal headers: %v", h)
	}
}

// TestPortalEngineLoginAndSession runs the login over HTTP and checks the
// cookie, the session routes, a wrong company host and that the API key
// header is ignored
func TestPortalEngineLoginAndSession(t *testing.T) {
	f := newPortalAppFixture(t)
	f.user("alice", data.RoleCompanyUser, &f.c1)
	f.user("root", data.RoleSuperAdministrator, nil)
	host := "portal.c1.test"

	// a company admin of c1 on the portal of c2, and an administrator
	for _, tc := range []struct{ user, host string }{{"alice", "portal.c2.test"}, {"root", host}} {
		rec := f.do(portalRequest{method: http.MethodPost, host: tc.host, path: "/api/portal/v1/login",
			body: map[string]string{"username": tc.user, "password": portalTestPassword}})
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Invalid credentials") {
			t.Errorf("%s on %s: %d %s", tc.user, tc.host, rec.Code, rec.Body.String())
		}
	}

	rec := f.do(portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/login",
		body: map[string]string{"username": "alice", "password": portalTestPassword}})
	raw := rec.Header().Get("Set-Cookie")
	for _, part := range []string{"__Host-portal=", "Path=/", "HttpOnly", "Secure", "SameSite=Strict"} {
		if !strings.Contains(raw, part) {
			t.Errorf("cookie %q misses %s", raw, part)
		}
	}
	if strings.Contains(strings.ToLower(raw), "domain=") {
		t.Errorf("cookie %q must have no domain", raw)
	}
	pending := portalCookieOf(t, rec)
	// a login step cookie is no session
	if rec := f.do(portalRequest{host: host, path: "/api/portal/v1/session", cookie: pending}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("pending cookie on session: %d", rec.Code)
	}
	// the TOTP step takes no recovery code, one is a wrong code
	rec = f.do(portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/login/totp",
		body: map[string]string{"recoveryCode": "anything"}, cookie: pending})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Invalid code") {
		t.Fatalf("recovery code on the totp step: %d %s", rec.Code, rec.Body.String())
	}

	full := f.signIn("alice", host, 0)
	rec = f.do(portalRequest{host: host, path: "/api/portal/v1/session", cookie: full})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"company":{"name":"c1"}`) ||
		rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("session: %d %s", rec.Code, rec.Body.String())
	}
	for _, leak := range []string{"domainID", "sources", "companyID", portalTestSecret} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Errorf("session answer holds %s", leak)
		}
	}
	// the full cookie on another portal host
	if rec := f.do(portalRequest{host: "portal.c2.test", path: "/api/portal/v1/session", cookie: full}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("cookie on another host: %d", rec.Code)
	}
	// that removed the session, sign in again
	full = f.signIn("alice", host, 1)
	// the API key header is never read
	rec = f.do(portalRequest{host: host, path: "/api/portal/v1/session", header: map[string]string{data.APIHeaderKey: "anything"}})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("API key header: %d", rec.Code)
	}
	rec = f.do(portalRequest{host: host, path: "/api/portal/v1/account/sessions?sortBy=token_hash", cookie: full})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("sort outside the allowlist: %d", rec.Code)
	}
	rec = f.do(portalRequest{host: host, path: "/api/portal/v1/account/sessions?sortBy=last_seen_at&sortOrder=desc", cookie: full})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ipAddress"`) || strings.Contains(rec.Body.String(), "tokenHash") {
		t.Fatalf("sessions: %d %s", rec.Code, rec.Body.String())
	}
	rec = f.do(portalRequest{method: http.MethodDelete, host: host, path: "/api/portal/v1/account/sessions/" + uuid.NewString(), cookie: full})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("revoke unknown session: %d", rec.Code)
	}
	rec = f.do(portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/logout", cookie: full})
	if rec.Code != http.StatusOK {
		t.Fatalf("logout: %d", rec.Code)
	}
	if rec := f.do(portalRequest{host: host, path: "/api/portal/v1/session", cookie: full}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("session after logout: %d", rec.Code)
	}
}

// TestPortalSessionStateRoute checks the public session state route
// answers 200 with signedIn alone, for no cookie, a bad cookie, a login
// step, another host's cookie and a full session, and never sets a cookie
// or extends a session
func TestPortalSessionStateRoute(t *testing.T) {
	f := newPortalAppFixture(t)
	aliceID := f.user("alice", data.RoleCompanyUser, &f.c1)
	host := "portal.c1.test"
	state := func(cookie *http.Cookie, onHost string) bool {
		t.Helper()
		rec := f.do(portalRequest{host: onHost, path: "/api/portal/v1/session/state", cookie: cookie})
		if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("state: %d %s", rec.Code, rec.Body.String())
		}
		if raw := rec.Header().Values("Set-Cookie"); len(raw) != 0 {
			t.Fatalf("state must set no cookie: %v", raw)
		}
		var answer struct {
			Data map[string]any `json:"data"`
		}
		portalJSONOf(t, rec, &answer)
		if len(answer.Data) != 1 {
			t.Fatalf("state must answer signedIn only: %s", rec.Body.String())
		}
		for _, leak := range []string{"alice", "c1", "company", "user", "policy", portalTestSecret} {
			if strings.Contains(rec.Body.String(), leak) {
				t.Fatalf("state answer holds %s: %s", leak, rec.Body.String())
			}
		}
		in, ok := answer.Data["signedIn"].(bool)
		if !ok {
			t.Fatalf("signedIn: %s", rec.Body.String())
		}
		return in
	}
	if state(nil, host) {
		t.Fatal("no cookie is signed in")
	}
	if state(&http.Cookie{Name: service.PortalCookieName, Value: "garbage"}, host) {
		t.Fatal("an unknown cookie is signed in")
	}
	rec := f.do(portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/login",
		body: map[string]string{"username": "alice", "password": portalTestPassword}})
	pending := portalCookieOf(t, rec)
	if state(pending, host) {
		t.Fatal("a login step is signed in")
	}

	full := f.signIn("alice", host, 0)
	read := func() database.PortalSession {
		t.Helper()
		var row database.PortalSession
		if err := f.db.Where("user_id = ? AND stage = ?", aliceID.String(), model.PortalStageFull).First(&row).Error; err != nil {
			t.Fatal(err)
		}
		return row
	}
	// a session last seen long ago would be extended by any session route
	past := time.Now().Add(-5 * time.Minute)
	if err := f.db.Model(&database.PortalSession{}).Where("user_id = ?", aliceID.String()).
		Update("last_seen_at", utils.RFC3339UTC(past)).Error; err != nil {
		t.Fatal(err)
	}
	before := read()
	if !state(full, host) {
		t.Fatal("a full session is signed in")
	}
	after := read()
	if !after.LastSeenAt.Equal(*before.LastSeenAt) || !after.ExpiresAt.Equal(*before.ExpiresAt) {
		t.Fatalf("state must not extend the session: %v %v to %v %v", before.LastSeenAt, before.ExpiresAt, after.LastSeenAt, after.ExpiresAt)
	}
	var count int64
	f.db.Model(&database.PortalSession{}).Where("user_id = ?", aliceID.String()).Count(&count)
	// the login step of the first login, the full session
	if count != 2 {
		t.Fatalf("state must make no session: %d", count)
	}
	// the full cookie on the portal of another company
	if state(full, "portal.c2.test") {
		t.Fatal("a cookie of another host is signed in")
	}
}

// TestPortalSessionCheckError checks a session check that fails on the
// database answers 500 and never lets the request through, while a
// refused session stays 401
func TestPortalSessionCheckError(t *testing.T) {
	f := newPortalAppFixture(t)
	f.user("alice", data.RoleCompanyUser, &f.c1)
	host := "portal.c1.test"
	full := f.signIn("alice", host, 0)
	if rec := f.do(portalRequest{host: host, path: "/api/portal/v1/session", cookie: &http.Cookie{Name: full.Name, Value: "unknown"}}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown token: %d", rec.Code)
	}
	if err := f.db.Migrator().DropTable(&database.PortalSession{}); err != nil {
		t.Fatal(err)
	}
	rec := f.do(portalRequest{host: host, path: "/api/portal/v1/session", cookie: full})
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "company") {
		t.Fatalf("database error: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(strings.ToLower(rec.Body.String()), "portal_sessions") {
		t.Fatalf("database error leaks details: %s", rec.Body.String())
	}
}

// TestPortalAndAdminSessionsIsolated checks the admin session handler never
// takes a portal token and the portal never takes an admin session id
func TestPortalAndAdminSessionsIsolated(t *testing.T) {
	f := newPortalAppFixture(t)
	f.user("alice", data.RoleCompanyUser, &f.c1)
	rootID := f.user("root", data.RoleSuperAdministrator, nil)
	full := f.signIn("alice", "portal.c1.test", 0)

	sessions := &repository.Session{DB: f.db}
	log := zap.NewNop().Sugar()
	adminHandler := middleware.NewSessionHandler(
		&service.Session{Common: service.Common{Logger: log, AuditLogger: log}, SessionRepository: sessions},
		&service.User{Common: service.Common{Logger: log}},
		api.NewJSONResponseHandler(),
		log,
	)
	admin := gin.New()
	admin.GET("/api/v1/session", adminHandler, func(c *gin.Context) { c.Status(http.StatusOK) })
	adminDo := func(value string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/session", nil)
		req.AddCookie(&http.Cookie{Name: data.SessionCookieKey, Value: value})
		rec := httptest.NewRecorder()
		admin.ServeHTTP(rec, req)
		return rec.Code
	}
	// a stored admin session of the administrator, by its id as the admin
	// cookie holds it
	adminID := uuid.New()
	later := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	if err := f.db.Model(&database.Session{}).Create(map[string]any{
		"id": adminID.String(), "created_at": later, "updated_at": later, "expires_at": later, "max_age_at": later,
		"ip_address": "192.0.2.1", "user_id": rootID.String(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if code := adminDo(adminID.String()); code != http.StatusOK {
		t.Fatalf("the admin session itself must pass the admin handler: %d", code)
	}
	if code := adminDo(full.Value); code != http.StatusUnauthorized {
		t.Fatalf("a portal token on the admin server: %d", code)
	}
	var portalRow database.PortalSession
	f.db.First(&portalRow)
	if code := adminDo(portalRow.ID.String()); code != http.StatusUnauthorized {
		t.Fatalf("a portal session id on the admin server: %d", code)
	}
	for _, value := range []string{adminID.String(), service.HashPortalToken(adminID.String())} {
		rec := f.do(portalRequest{host: "portal.c1.test", path: "/api/portal/v1/session",
			cookie: &http.Cookie{Name: service.PortalCookieName, Value: value}})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("an admin session on the portal: %d", rec.Code)
		}
	}
	rec := f.do(portalRequest{host: "portal.c1.test", path: "/api/portal/v1/session",
		cookie: &http.Cookie{Name: data.SessionCookieKey, Value: adminID.String()}})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("the admin cookie on the portal: %d", rec.Code)
	}
}

// ssoCookieOf returns the SSO cookie the response sets, nil when none
func ssoCookieOf(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == service.PortalSSOCookieName {
			return c
		}
	}
	return nil
}

// TestPortalSSORoutes checks the SSO routes over HTTP: they need no
// X-Portal header, the cookie attributes, the redirect URL is the request
// host whatever the headers say, every callback outcome clears the cookie,
// and the branding route tells the login page about SSO
func TestPortalSSORoutes(t *testing.T) {
	f := newPortalAppFixture(t)
	var issuer string
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 issuer,
			"authorization_endpoint": issuer + "/authorize",
			"token_endpoint":         issuer + "/token",
			"jwks_uri":               issuer + "/jwks",
		})
	}))
	defer provider.Close()
	issuer = provider.URL
	id := uuid.New()
	f.create(&database.CompanyPortalSSO{
		ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now, CompanyID: &f.c1, Enabled: true, Preset: "oidc",
		IssuerURL: issuer, ClientID: "portal-client", ButtonLabel: "Company login",
	})

	rec := f.do(portalRequest{host: "portal.c1.test", path: "/api/portal/v1/sso/login", plain: true, header: map[string]string{
		"X-Forwarded-Host": "evil.test", "Referer": "https://evil.test/", "Origin": "https://evil.test",
	}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || !strings.HasPrefix(loc.String(), issuer+"/authorize?") {
		t.Fatalf("location %q", rec.Header().Get("Location"))
	}
	if got := loc.Query().Get("redirect_uri"); got != "https://portal.c1.test/api/portal/v1/sso/callback/"+f.c1.String() {
		t.Fatalf("redirect uri %q", got)
	}
	c := ssoCookieOf(rec)
	if c == nil || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" ||
		c.Domain != "" || c.MaxAge != 300 || c.Value == "" {
		t.Fatalf("sso cookie %+v", c)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("login redirect may be cached")
	}

	// wrong state, then no cookie: both clear the cookie and go to the login page
	cb := "/api/portal/v1/sso/callback/" + f.c1.String() + "?state=wrong&code=x"
	rec = f.do(portalRequest{host: "portal.c1.test", path: cb, plain: true, cookie: c})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login/?ssoError=failed" {
		t.Fatalf("wrong state: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if cleared := ssoCookieOf(rec); cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("cookie not cleared: %+v", cleared)
	}
	rec = f.do(portalRequest{host: "portal.c1.test", path: cb, plain: true})
	if rec.Header().Get("Location") != "/login/?ssoError=expired" || ssoCookieOf(rec) == nil {
		t.Fatalf("no cookie: %q", rec.Header().Get("Location"))
	}
	// the cookie of c1 on the host of c2, where SSO is off
	rec = f.do(portalRequest{host: "portal.c2.test", path: "/api/portal/v1/sso/callback/" + f.c1.String() + "?state=" +
		url.QueryEscape(loc.Query().Get("state")) + "&code=x", plain: true, cookie: c})
	if rec.Header().Get("Location") != "/login/?ssoError=failed" {
		t.Fatalf("other host: %q", rec.Header().Get("Location"))
	}
	// the callback of another company with the cookie of c1
	rec = f.do(portalRequest{host: "portal.c1.test", path: "/api/portal/v1/sso/callback/" + f.c2.String() + "?state=" +
		url.QueryEscape(loc.Query().Get("state")) + "&code=x", plain: true, cookie: c})
	if rec.Header().Get("Location") != "/login/?ssoError=failed" {
		t.Fatalf("other company callback: %q", rec.Header().Get("Location"))
	}
	rec = f.do(portalRequest{host: "portal.c2.test", path: "/api/portal/v1/sso/login", plain: true})
	if rec.Header().Get("Location") != "/login/?ssoError=sso_disabled" || ssoCookieOf(rec).MaxAge >= 0 {
		t.Fatalf("SSO off: %q", rec.Header().Get("Location"))
	}

	// branding
	rec = f.do(portalRequest{host: "portal.c1.test", path: "/api/portal/v1/branding"})
	if !strings.Contains(rec.Body.String(), `"sso":{"enabled":true,"label":"Company login","ssoOnly":false,"discover":false}`) {
		t.Fatalf("branding c1: %s", rec.Body.String())
	}
	rec = f.do(portalRequest{host: "portal.c2.test", path: "/api/portal/v1/branding"})
	if !strings.Contains(rec.Body.String(), `"sso":{"enabled":false`) {
		t.Fatalf("branding c2: %s", rec.Body.String())
	}
	if rec := f.do(portalRequest{host: "portal.c1.test", path: "/api/portal/v1/branding", plain: true}); rec.Code != http.StatusForbidden {
		t.Fatalf("branding without X-Portal: %d", rec.Code)
	}
}

// portalTestPNG encodes a small PNG, the width marks the content
func portalTestPNG(t *testing.T, w int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, 2))
	img.Set(0, 0, color.RGBA{R: uint8(w), A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestPortalBrandingRoutes checks the public branding routes: the company
// is always the one of the host, whatever the request names, a company
// image is never served on another company's host, the global image and
// the built in look are the fallbacks, and the image caching headers
func TestPortalBrandingRoutes(t *testing.T) {
	f := newPortalAppFixture(t)
	admin := &model.Session{IP: "127.0.0.1", User: &model.User{
		ID:   nullable.NewNullableWithValue(uuid.New()),
		Role: &model.Role{ID: uuid.New(), Name: data.RoleSuperAdministrator},
	}}
	slot := data.BrandingSlotLoginLogo
	imagePath := "/api/portal/v1/branding/image/" + slot
	own, global := portalTestPNG(t, 11), portalTestPNG(t, 12)
	if err := f.branding.SetPortalImage(f.ctx, admin, &f.c1, slot, own); err != nil {
		t.Fatal(err)
	}
	if err := f.branding.SetPortalImage(f.ctx, admin, nil, slot, global); err != nil {
		t.Fatal(err)
	}
	if _, err := f.branding.SetPortalText(f.ctx, admin, &f.c1, strPtr("C1 portal"), strPtr("#112233"), nil); err != nil {
		t.Fatal(err)
	}

	// a company named by the request is ignored
	sneaky := "?companyID=" + f.c1.String() + "&company=" + f.c1.String() + "&id=" + f.c1.String()
	sneakyHeader := map[string]string{"X-Company-ID": f.c1.String(), "X-Forwarded-Host": "portal.c1.test"}
	rec := f.do(portalRequest{host: "portal.c2.test", path: "/api/portal/v1/branding" + sneaky, header: sneakyHeader})
	var answer struct {
		Data map[string]any `json:"data"`
	}
	portalJSONOf(t, rec, &answer)
	if answer.Data["title"] != "Phishing and awareness portal" || answer.Data["accentColor"] != nil || answer.Data["portalColor"] != nil ||
		answer.Data["loginLogo"] != "custom" || answer.Data["headerLogo"] != "default" {
		t.Fatalf("c2 branding: %s", rec.Body.String())
	}
	if _, ok := answer.Data["sso"]; !ok {
		t.Fatalf("the sso part must stay: %s", rec.Body.String())
	}
	if _, ok := answer.Data["sources"]; ok || strings.Contains(rec.Body.String(), f.c1.String()) {
		t.Fatalf("the public answer must hold no sources or ids: %s", rec.Body.String())
	}
	rec = f.do(portalRequest{host: "portal.c1.test", path: "/api/portal/v1/branding"})
	portalJSONOf(t, rec, &answer)
	// the portal colour is the login colour when no level sets one
	if answer.Data["title"] != "C1 portal" || answer.Data["accentColor"] != "#112233" || answer.Data["portalColor"] != "#112233" {
		t.Fatalf("c1 branding: %s", rec.Body.String())
	}

	// images: no X-Portal needed, the host picks the company
	rec = f.do(portalRequest{host: "portal.c2.test", path: imagePath + sneaky, plain: true, header: sneakyHeader})
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), global) {
		t.Fatalf("c2 must get the global image: %d", rec.Code)
	}
	rec = f.do(portalRequest{host: "portal.c1.test", path: imagePath, plain: true})
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), own) {
		t.Fatalf("c1 must get its own image: %d", rec.Code)
	}
	h := rec.Header()
	if h.Get("Content-Type") != "image/png" || h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Cache-Control") != "no-cache" || h.Get("ETag") == "" {
		t.Fatalf("image headers: %v", h)
	}
	etag := h.Get("ETag")
	rec = f.do(portalRequest{host: "portal.c1.test", path: imagePath, plain: true, header: map[string]string{"If-None-Match": etag}})
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("a current copy must get 304, got %d", rec.Code)
	}
	rec = f.do(portalRequest{host: "portal.c2.test", path: imagePath, plain: true, header: map[string]string{"If-None-Match": etag}})
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), global) {
		t.Fatalf("the tag of c1 must not match on c2, got %d", rec.Code)
	}
	for _, p := range []string{
		"/api/portal/v1/branding/image/header-logo",
		"/api/portal/v1/branding/image/nope",
		"/api/portal/v1/branding/image/" + f.c1.String(),
	} {
		if rec := f.do(portalRequest{host: "portal.c2.test", path: p, plain: true}); rec.Code != http.StatusNotFound {
			t.Errorf("%s: want 404, got %d", p, rec.Code)
		}
	}
	// a path with more segments is refused before any handler
	if rec := f.do(portalRequest{host: "portal.c1.test", path: "/api/portal/v1/branding/image/..%2f..%2flogin-logo", plain: true}); rec.Code == http.StatusOK {
		t.Fatal("a slot with a path must not be served")
	}

	// without the global image c2 has none, c1 keeps its own
	if err := f.branding.ResetPortalImage(f.ctx, admin, nil, slot); err != nil {
		t.Fatal(err)
	}
	if rec := f.do(portalRequest{host: "portal.c2.test", path: imagePath, plain: true}); rec.Code != http.StatusNotFound {
		t.Fatalf("no image at any level must be 404, got %d", rec.Code)
	}
	if rec := f.do(portalRequest{host: "portal.c1.test", path: imagePath, plain: true}); rec.Code != http.StatusOK {
		t.Fatalf("c1 image after the global reset: %d", rec.Code)
	}
	// a host outside the dispatch set never reaches the branding
	if rec := f.do(portalRequest{host: "lure.c1.test", path: imagePath, plain: true}); rec.Code == http.StatusOK {
		t.Fatal("another host must not serve portal branding")
	}
}

func strPtr(v string) *string { return &v }

// portalJSONOf decodes a 200 answer
func portalJSONOf(t *testing.T, rec *httptest.ResponseRecorder, out any) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
		t.Fatalf("decode: %v", err)
	}
}

type busyVerifier struct{}

func (busyVerifier) VerifyContext(context.Context, string, string) (bool, error) {
	return false, password.ErrBusy
}

// TestPortalLoginBusyStatus checks a busy password check answers 429
func TestPortalLoginBusyStatus(t *testing.T) {
	f := newPortalAppFixture(t)
	f.user("alice", data.RoleCompanyUser, &f.c1)
	f.auth.PasswordVerifier = busyVerifier{}
	rec := f.do(portalRequest{method: http.MethodPost, host: "portal.c1.test", path: "/api/portal/v1/login",
		body: map[string]string{"username": "alice", "password": portalTestPassword}})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("busy login: %d %s", rec.Code, rec.Body.String())
	}
}

// portal read API markers: each is stored somewhere the portal must never
// show, so none may appear in any portal response. Domain TLS keys and
// certificates are files on disk, not rows, so they have no marker here.
var portalMarkers = []string{
	"MARK-SUBMITTED-DATA",
	"MARK-METADATA",
	"MARK-LURE-CODE",
	"MARK-MESSAGE-ID",
	"MARK-SMTP-PASSWORD",
	"MARK-SMTP-USER",
	"MARK-API-KEY",
	"MARK-SMTP-HOST",
	"MARK-SMTP-HELO",
	"MARK-SENDING-IPS",
	"MARK-API-CUSTOM",
	"MARK-API-URL",
	"MARK-API-HEADERS",
	"MARK-API-BODY",
	"MARK-API-RESPONSE",
	"MARK-TEMPLATE",
	"markdomain",
	"MARK-PAGE-CONTENT",
	"MARK-NOT-FOUND-CONTENT",
	"MARK-PROXY-TARGET",
	"MARK-REDIRECT",
	"MARK-COMPANY-COMMENT",
	"MARK-STATS-TEMPLATE",
}

// portalReadFixture is the portal of portalAppFixture with the read API and
// the data of three owners: ownco (c1, the signed in company), otherco (c2)
// and globalrow (no company)
type portalReadFixture struct {
	*portalAppFixture
	engine *gin.Engine
	ids    map[string]uuid.UUID
	cookie *http.Cookie
	alice  uuid.UUID
	// bobPasskey is a passkey of a company admin of c2
	bobPasskey uuid.UUID
	calls      int
	remote     string
	svc        *service.Portal
	// host is the portal host alice uses
	host string
	// attachments is the attachment folder of the previews
	attachments string
}

// call sends a request as alice. The engine allows 60 requests at once
// from one address, so every 50 calls the session moves to a new address.
func (f *portalReadFixture) call(method, path string) *httptest.ResponseRecorder {
	f.t.Helper()
	if f.calls%50 == 0 {
		ip := fmt.Sprintf("198.51.100.%d", f.calls/50+1)
		if err := f.db.Model(&database.PortalSession{}).Where("user_id = ?", f.alice.String()).
			Update("ip_address", ip).Error; err != nil {
			f.t.Fatal(err)
		}
		f.remote = ip + ":1234"
	}
	f.calls++
	return f.do(portalRequest{method: method, host: f.host, path: path, cookie: f.cookie, remote: f.remote})
}

func newPortalReadFixture(t *testing.T) *portalReadFixture {
	t.Helper()
	base := newPortalAppFixture(t)
	db := base.db
	if err := db.AutoMigrate(
		&database.Option{},
		&database.APISender{},
		&database.Recipient{},
		&database.RecipientGroup{},
		&database.RecipientGroupRecipient{},
		&database.Page{},
		&database.SMTPConfiguration{},
		&database.Email{},
		&database.Attachment{},
		&database.EmailAttachment{},
		&database.CampaignTemplate{},
		&database.CampaignTemplateLanguage{},
		&database.Campaign{},
		&database.CampaignTemplatePool{},
		&database.CampaignLanguageRoute{},
		&database.CampaignRecipientGroup{},
		&database.CampaignRecipient{},
		&database.Event{},
		&database.CampaignEvent{},
		&database.CampaignStats{},
		&database.ResourceTag{},
		&database.Program{},
		&database.ProgramStep{},
		&database.ProgramRecipientGroup{},
		&database.ProgramEnrollment{},
		&database.ProgramCampaign{},
		&database.ProgramAllowDeny{},
		&database.ProgramWebhook{},
		&database.ProgramLanguageRoute{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, name := range data.Events {
		if cache.EventIDByName[name] == nil {
			id := uuid.New()
			cache.EventIDByName[name] = &id
			cache.EventNameByID[id.String()] = name
		}
		id := *cache.EventIDByName[name]
		base.create(&database.Event{ID: &id, CreatedAt: &base.now, Name: name})
	}
	log := zap.NewNop().Sugar()
	common := service.Common{Logger: log, AuditLogger: log}
	campaigns := &repository.Campaign{DB: db}
	// reports are on; no browser starts in a test, so a PDF ends in a
	// server error after every check and the report data is read directly
	optionID := uuid.New()
	base.create(&database.Option{ID: &optionID, Key: data.OptionKeyReportPDFEnabled, Value: "true"})
	noBrowser := filepath.Join(t.TempDir(), "no-browser")
	campaignService := &service.Campaign{
		Common:                      common,
		CampaignRepository:          campaigns,
		CampaignRecipientRepository: &repository.CampaignRecipient{DB: db},
		RecipientRepository:         &repository.Recipient{DB: db},
		RemoteBrowserExecPath:       noBrowser,
	}
	programService := &service.Program{
		Common:                      common,
		ProgramRepository:           &repository.Program{DB: db},
		CampaignRepository:          campaigns,
		CampaignRecipientRepository: &repository.CampaignRecipient{DB: db},
		RecipientRepository:         &repository.Recipient{DB: db},
		RecipientGroupRepository:    &repository.RecipientGroup{DB: db},
		CampaignService:             campaignService,
		OptionService:               &service.Option{Common: common, OptionRepository: &repository.Option{DB: db}},
		RemoteBrowserExecPath:       noBrowser,
	}
	portal := &service.Portal{
		Common:                     common,
		PortalRepository:           &repository.Portal{DB: db},
		CampaignRepository:         campaigns,
		RecipientGroupRepository:   &repository.RecipientGroup{DB: db},
		CampaignService:            campaignService,
		ProgramService:             programService,
		CampaignTemplateRepository: &repository.CampaignTemplate{DB: db},
		EmailRepository:            &repository.Email{DB: db},
		DomainRepository:           &repository.Domain{DB: db},
		TemplateService:            &service.Template{Common: common},
		PageRepository:             &repository.Page{DB: db},
	}
	portal.AllowListingService = &service.AllowListing{
		Common:                     common,
		CampaignTemplateRepository: portal.CampaignTemplateRepository,
		CampaignRepository:         campaigns,
		ProgramRepository:          programService.ProgramRepository,
		DomainRepository:           portal.DomainRepository,
	}
	attachments := t.TempDir()
	portal.MailService = &service.Email{
		Common:          common,
		EmailRepository: portal.EmailRepository,
		AttachmentService: &service.Attachment{
			Common:               common,
			RootFolder:           attachments,
			AttachmentRepository: &repository.Attachment{DB: db},
		},
	}
	base.auth.ProgramService = programService
	engine, err := NewPortalEngine(&config.Config{}, &Services{PortalAuth: base.auth, PortalSSO: base.sso, Portal: portal, Branding: base.branding}, log, true)
	if err != nil {
		t.Fatal(err)
	}
	base.dispatch = NewPortalDispatch(engine, base.auth.LoadHosts, log)
	if err := base.dispatch.Reload(base.ctx); err != nil {
		t.Fatal(err)
	}
	phishing := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
	base.https = base.dispatch.Handler(phishing, true)
	f := &portalReadFixture{portalAppFixture: base, engine: engine, ids: map[string]uuid.UUID{}, svc: portal, host: "portal.c1.test",
		attachments: attachments}

	c1, c2 := base.c1, base.c2
	f.owner("ownco", &c1)
	f.owner("otherco", &c2)
	f.owner("globalrow", nil)
	f.extras(c1)
	f.crossLinks(c1, c2)
	comment := "MARK-COMPANY-COMMENT"
	if err := db.Model(&database.Company{}).Where("id = ?", c1.String()).Update("comment", comment).Error; err != nil {
		t.Fatal(err)
	}
	f.policy(map[string]any{
		"results_detail": "named", "show_upcoming": true, "show_event_times": true, "show_event_client": true,
		"view_programs": true, "view_recipients": true, "download_reports": true,
	})
	f.alice = base.user("alice", data.RoleCompanyUser, &c1)
	bob := base.user("bob", data.RoleCompanyUser, &c2)
	f.cookie = base.signIn("alice", "portal.c1.test", 0)
	// a passkey of bob, which alice must not reach
	f.bobPasskey = uuid.New()
	f.create(&database.Passkey{
		ID: &f.bobPasskey, CreatedAt: &f.now, UpdatedAt: &f.now, UserID: &bob,
		Name: "bob key", RPID: "portal.c2.test", CredentialID: "bob-credential", Credential: "{}",
	})
	return f
}

// policy sets fields of the c1 policy row; the session reads it on every
// request
func (f *portalReadFixture) policy(fields map[string]any) {
	f.t.Helper()
	if err := f.db.Model(&database.CompanyPortalPolicy{}).Where("company_id = ?", f.c1.String()).Updates(fields).Error; err != nil {
		f.t.Fatal(err)
	}
}

func (f *portalReadFixture) id(name string) uuid.UUID {
	f.t.Helper()
	id, ok := f.ids[name]
	if !ok {
		f.t.Fatalf("no row %s", name)
	}
	return id
}

func (f *portalReadFixture) at(d time.Duration) *time.Time {
	t := f.now.Add(d)
	return &t
}

// recipient stores a recipient of the owner
func (f *portalReadFixture) recipient(name string, owner *uuid.UUID, department string) uuid.UUID {
	id := uuid.New()
	email := name + "@example.test"
	f.create(&database.Recipient{ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now, Email: &email,
		FirstName: name, LastName: "Person", Department: department, Position: "Clerk", CompanyID: owner})
	f.ids[name] = id
	return id
}

// campaign stores a campaign of the owner, its people and their events
func (f *portalReadFixture) campaign(name string, owner *uuid.UUID, template uuid.UUID, row database.Campaign, people []uuid.UUID) uuid.UUID {
	id := uuid.New()
	row.ID, row.CreatedAt, row.UpdatedAt, row.Name, row.CompanyID, row.CampaignTemplateID = &id, &f.now, &f.now, name, owner, &template
	f.create(&row)
	f.ids[name] = id
	for i, rid := range people {
		rid := rid
		crID := uuid.New()
		code := "MARK-LURE-CODE-" + crID.String()
		message := "MARK-MESSAGE-ID-" + crID.String()
		cr := &database.CampaignRecipient{ID: &crID, CreatedAt: &f.now, UpdatedAt: &f.now, CampaignID: &id,
			CampaignTemplateID: &template, LureCode: &code, MessageID: &message, Department: "Finance"}
		if row.AnonymizedAt != nil {
			cr.AnonymizedID = &rid
		} else {
			cr.RecipientID = &rid
		}
		if row.SendStartAt != nil && !row.SendStartAt.After(f.now) {
			cr.SentAt = f.at(-time.Hour)
		}
		f.create(cr)
		if cr.SentAt == nil {
			continue
		}
		events := []string{data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_SENT, data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ}
		if i%2 == 0 {
			events = append(events, data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED, data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA)
		} else {
			events = append(events, data.EVENT_CAMPAIGN_RECIPIENT_REPORTED)
		}
		for j, name := range events {
			eid := uuid.New()
			ev := &database.CampaignEvent{ID: &eid, CreatedAt: f.at(time.Duration(j-50) * time.Minute), UpdatedAt: &f.now,
				CampaignID: &id, EventID: cache.EventIDByName[name], CompanyID: owner,
				Data: "MARK-SUBMITTED-DATA", Metadata: "MARK-METADATA", IPAddress: "192.0.2.10", UserAgent: "TestAgent/1"}
			if row.AnonymizedAt != nil {
				ev.AnonymizedID = &rid
			} else {
				ev.RecipientID = &rid
			}
			f.create(ev)
		}
	}
	return id
}

// owner stores for one owner: infrastructure with markers, recipients, a
// group, a closed campaign with stats and a started program
func (f *portalReadFixture) owner(tag string, owner *uuid.UUID) {
	f.t.Helper()
	smtpID, apiID, domainID, pageID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	f.create(&database.SMTPConfiguration{ID: smtpID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: tag + "-smtp",
		Host: "MARK-SMTP-HOST.test", Port: 25, Username: "MARK-SMTP-USER", Password: "MARK-SMTP-PASSWORD",
		Helo: "MARK-SMTP-HELO", PublicSendingIPs: "MARK-SENDING-IPS", CompanyID: owner})
	f.create(&database.APISender{ID: &apiID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: tag + "-api", APIKey: "MARK-API-KEY", RequestMethod: "POST",
		CustomField1: "MARK-API-CUSTOM", RequestURL: "https://MARK-API-URL.test", RequestHeaders: "X-Mark: MARK-API-HEADERS",
		RequestBody: "MARK-API-BODY", ExpectedResponseBody: "MARK-API-RESPONSE", CompanyID: owner})
	f.create(&database.Domain{ID: domainID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "markdomain" + tag + ".test",
		PageContent: "MARK-PAGE-CONTENT", PageNotFoundContent: "MARK-NOT-FOUND-CONTENT", RedirectURL: "https://MARK-REDIRECT.test",
		ProxyTargetDomain: "MARK-PROXY-TARGET.test", CompanyID: owner})
	f.create(&database.Page{ID: &pageID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: tag + "-page", Content: "<p>MARK-PAGE-CONTENT</p>", CompanyID: owner})
	emailID := uuid.New()
	f.create(&database.Email{ID: &emailID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: tag + "-email", Content: `<p>Hello {{.FirstName}}</p><a href="{{.URL}}">Open</a>{{.Tracker}}`,
		AddTrackingPixel: true, MailFrom: "bounce@example.test", Subject: "Invoice for {{.FirstName}}",
		From: "IT Desk <it-desk@example.test>", CompanyID: owner})
	templateID, urlID := uuid.New(), uuid.New()
	f.create(&database.CampaignTemplate{ID: &templateID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "MARK-TEMPLATE-" + tag,
		URLIdentifierID: &urlID, IsUsable: true, DomainID: &domainID, SMTPConfigurationID: &smtpID, APISenderID: &apiID,
		LandingPageID: &pageID, EmailID: &emailID, CompanyID: owner})
	f.ids[tag+"-template"] = templateID

	people := []uuid.UUID{
		f.recipient(tag+"-alice", owner, "Finance"),
		f.recipient(tag+"-bert", owner, "Finance"),
		f.recipient(tag+"-cara", owner, "Sales"),
		f.recipient(tag+"-dan", owner, "Sales"),
	}
	groupID := uuid.New()
	f.create(&database.RecipientGroup{ID: &groupID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: tag + "-group", CompanyID: owner})
	f.ids[tag+"-group"] = groupID
	for _, rid := range people {
		rid := rid
		f.create(&database.RecipientGroupRecipient{RecipientID: &rid, RecipientGroupID: &groupID})
	}
	done := f.campaign(tag+"-campaign-done", owner, templateID, database.Campaign{
		SendStartAt: f.at(-48 * time.Hour), SendEndAt: f.at(-24 * time.Hour), ClosedAt: f.at(-time.Hour),
	}, people)
	statsID := uuid.New()
	f.create(&database.CampaignStats{ID: &statsID, CreatedAt: &f.now, UpdatedAt: &f.now, CampaignID: &done,
		CampaignName: tag + "-campaign-done", CompanyID: owner, CampaignStartDate: f.at(-48 * time.Hour),
		CampaignClosedAt: f.at(-time.Hour), TotalRecipients: 4, EmailsSent: 4, TrackingPixelLoaded: 4,
		WebsiteVisits: 2, DataSubmissions: 2, Reported: 2, TemplateName: "MARK-STATS-TEMPLATE"})
	f.program(tag+"-program", owner, templateID, database.Program{StartAt: f.at(-72 * time.Hour), StartedAt: f.at(-72 * time.Hour)}, people)
}

// program stores a program with one step, its hidden campaign with sends
// and events, and the people enrolled
func (f *portalReadFixture) program(name string, owner *uuid.UUID, template uuid.UUID, row database.Program, people []uuid.UUID) uuid.UUID {
	id := uuid.New()
	row.ID, row.CreatedAt, row.UpdatedAt, row.Name, row.CompanyID = &id, &f.now, &f.now, name, owner
	row.LoopMode, row.OrderMode, row.TimeZone = "complete", "sequential", "UTC"
	f.create(&row)
	f.ids[name] = id
	if row.StartedAt == nil {
		return id
	}
	stepID := uuid.New()
	f.create(&database.ProgramStep{ID: &stepID, CreatedAt: &f.now, UpdatedAt: &f.now, ProgramID: &id, CampaignTemplateID: &template})
	hidden := f.campaign(name+"-hidden", owner, template, database.Campaign{
		SendStartAt: f.at(-48 * time.Hour), ProgramID: &id, IsAnonymous: row.IsAnonymous,
	}, people)
	linkID := uuid.New()
	f.create(&database.ProgramCampaign{ID: &linkID, CreatedAt: &f.now, ProgramID: &id, ProgramStepID: &stepID, CampaignID: &hidden})
	for _, rid := range people {
		rid := rid
		eid := uuid.New()
		f.create(&database.ProgramEnrollment{ID: &eid, CreatedAt: &f.now, UpdatedAt: &f.now, ProgramID: &id,
			RecipientID: &rid, Status: "active", Position: 1, RoundStartAt: f.at(-48 * time.Hour), NextDueAt: f.at(24 * time.Hour)})
	}
	return id
}

// extras stores the c1 campaigns and programs the policy and the narrowing
// must hide or limit
func (f *portalReadFixture) extras(c1 uuid.UUID) {
	template := f.id("ownco-template")
	people := []uuid.UUID{f.id("ownco-alice"), f.id("ownco-bert"), f.id("ownco-cara"), f.id("ownco-dan")}
	f.campaign("ownco-campaign-anon", &c1, template, database.Campaign{SendStartAt: f.at(-2 * time.Hour), IsAnonymous: true}, people)
	f.campaign("ownco-campaign-anonymized", &c1, template, database.Campaign{
		SendStartAt: f.at(-48 * time.Hour), ClosedAt: f.at(-2 * time.Hour), AnonymizedAt: f.at(-time.Hour),
	}, people)
	f.campaign("ownco-campaign-upcoming", &c1, template, database.Campaign{SendStartAt: f.at(48 * time.Hour)}, people)
	f.campaign("ownco-campaign-test", &c1, template, database.Campaign{SendStartAt: f.at(-2 * time.Hour), IsTest: true}, people)
	f.campaign("ownco-campaign-training", &c1, template, database.Campaign{SendStartAt: f.at(-2 * time.Hour), IsTraining: true}, people)
	f.program("ownco-program-anon", &c1, template, database.Program{
		StartAt: f.at(-72 * time.Hour), StartedAt: f.at(-72 * time.Hour), IsAnonymous: true,
	}, people)
	f.program("ownco-program-draft", &c1, template, database.Program{}, nil)
	f.program("ownco-program-upcoming", &c1, template, database.Program{StartAt: f.at(72 * time.Hour)}, nil)
}

// crossLinks stores rows that link owners: a c1 recipient in a c2 campaign,
// and a global recipient and a global group in a c1 campaign and a c1
// program. In the c1 campaign ownco-dan is the only one of his department.
func (f *portalReadFixture) crossLinks(c1, c2 uuid.UUID) {
	f.t.Helper()
	own := []uuid.UUID{f.id("ownco-alice"), f.id("ownco-bert"), f.id("ownco-cara"), f.id("ownco-dan")}
	f.campaign("otherco-campaign-cross", &c2, f.id("otherco-template"), database.Campaign{
		SendStartAt: f.at(-48 * time.Hour), ClosedAt: f.at(-time.Hour),
	}, []uuid.UUID{f.id("ownco-alice"), f.id("otherco-alice")})
	mixed := f.campaign("ownco-campaign-mixed", &c1, f.id("ownco-template"), database.Campaign{
		SendStartAt: f.at(-48 * time.Hour), SendEndAt: f.at(-24 * time.Hour), ClosedAt: f.at(-time.Hour),
	}, append(append([]uuid.UUID{}, own...), f.id("globalrow-alice")))
	if err := f.db.Model(&database.CampaignRecipient{}).
		Where("campaign_id = ? AND recipient_id = ?", mixed.String(), f.id("ownco-dan").String()).
		Update("department", "Solo").Error; err != nil {
		f.t.Fatal(err)
	}
	group := f.id("globalrow-group")
	f.create(&database.CampaignRecipientGroup{CampaignID: &mixed, RecipientGroupID: &group})
	program := f.program("ownco-program-mixed", &c1, f.id("ownco-template"), database.Program{
		StartAt: f.at(-72 * time.Hour), StartedAt: f.at(-72 * time.Hour),
	}, append(append([]uuid.UUID{}, own...), f.id("globalrow-bert")))
	f.create(&database.ProgramRecipientGroup{ProgramID: &program, RecipientGroupID: &group})
}

// get calls a portal route as alice
func (f *portalReadFixture) get(path string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.call(http.MethodGet, path)
}

// portalPublicRoute reports whether a portal route needs no session: the
// login steps, the session state (signedIn only, see
// TestPortalSessionStateRoute), branding and SSO
func portalPublicRoute(path string) bool {
	switch strings.TrimPrefix(path, ROUTE_PORTAL_V1) {
	case ROUTE_PORTAL_LOGIN, ROUTE_PORTAL_LOGIN_TOTP, ROUTE_PORTAL_LOGIN_TOTP_SETUP, ROUTE_PORTAL_LOGIN_RENEW,
		ROUTE_PORTAL_LOGIN_CANCEL, ROUTE_PORTAL_LOGIN_MFA, ROUTE_PORTAL_LOGIN_PASSKEY, ROUTE_PORTAL_LOGIN_PASSKEY_BEGIN,
		ROUTE_PORTAL_LOGIN_PASSKEY_SETUP, ROUTE_PORTAL_LOGIN_PASSKEY_SETUP_BEGIN,
		ROUTE_PORTAL_SESSION_STATE:
		return true
	}
	rest := strings.TrimPrefix(path, ROUTE_PORTAL_V1)
	return strings.HasPrefix(rest, "/branding") || strings.HasPrefix(rest, "/sso/")
}

// portalRouteCase is how the scope walk and the payload guard call one
// portal route: the paths with ids of other owners, which must be not found,
// and the paths with c1 ids, whose answers are checked
type portalRouteCase struct {
	foreign []string
	own     []string
}

// portalRouteCases returns a case for every portal session route, keyed by
// method and route path
func (f *portalReadFixture) portalRouteCases(otherSession uuid.UUID) map[string]portalRouteCase {
	v := ROUTE_PORTAL_V1
	with := func(pattern string, ids ...uuid.UUID) []string {
		out := []string{}
		for _, id := range ids {
			out = append(out, strings.Replace(pattern, ":id", id.String(), 1))
		}
		return out
	}
	foreignCampaigns := []uuid.UUID{
		f.id("otherco-campaign-done"), f.id("globalrow-campaign-done"),
		f.id("ownco-program-hidden"), f.id("ownco-campaign-test"), uuid.New(),
	}
	ownCampaigns := []uuid.UUID{
		f.id("ownco-campaign-done"), f.id("ownco-campaign-anon"), f.id("ownco-campaign-anonymized"),
		f.id("ownco-campaign-upcoming"), f.id("ownco-campaign-training"), f.id("ownco-campaign-mixed"),
	}
	foreignPrograms := []uuid.UUID{f.id("otherco-program"), f.id("globalrow-program"), f.id("ownco-program-draft"), uuid.New()}
	ownPrograms := []uuid.UUID{
		f.id("ownco-program"), f.id("ownco-program-anon"), f.id("ownco-program-upcoming"), f.id("ownco-program-mixed"),
	}
	foreignRecipients := []uuid.UUID{f.id("otherco-alice"), f.id("globalrow-alice"), uuid.New()}
	ownRecipients := []uuid.UUID{f.id("ownco-alice"), f.id("ownco-dan")}
	foreignGroups := []uuid.UUID{f.id("otherco-group"), f.id("globalrow-group"), uuid.New()}
	ownGroups := []uuid.UUID{f.id("ownco-group")}
	states := func(base string) []string {
		return []string{base + "?state=active", base + "?state=completed", base + "?state=upcoming"}
	}
	byValues := func(paths []string) []string {
		out := []string{}
		for _, p := range paths {
			for _, by := range []string{"department", "position", "language"} {
				out = append(out, p+"?by="+by)
			}
		}
		return out
	}
	// the email and landing page preview of each campaign
	previews := func(ids []uuid.UUID) []string {
		out := []string{}
		for _, p := range with(v+ROUTE_PORTAL_CAMPAIGN_PREVIEW, ids...) {
			out = append(out, strings.Replace(p, ":key", "0-email", 1), strings.Replace(p, ":key", "0-landing", 1))
		}
		return out
	}
	schedule := v + ROUTE_PORTAL_PROGRAM_RECIPIENT_SCHEDULE
	scheduleOf := func(program, recipient uuid.UUID) string {
		p := strings.Replace(schedule, ":id", program.String(), 1)
		return strings.Replace(p, ":recipientID", recipient.String(), 1)
	}
	scheduleForeign := []string{}
	for _, p := range foreignPrograms {
		scheduleForeign = append(scheduleForeign, scheduleOf(p, f.id("ownco-alice")))
	}
	for _, r := range foreignRecipients {
		scheduleForeign = append(scheduleForeign, scheduleOf(f.id("ownco-program"), r))
	}
	return map[string]portalRouteCase{
		"GET " + v + ROUTE_PORTAL_SESSION:          {own: []string{v + ROUTE_PORTAL_SESSION}},
		"GET " + v + ROUTE_PORTAL_ACCOUNT_SESSIONS: {own: []string{v + ROUTE_PORTAL_ACCOUNT_SESSIONS}},
		"DELETE " + v + ROUTE_PORTAL_ACCOUNT_SESSION_ID: {
			foreign: with(v+ROUTE_PORTAL_ACCOUNT_SESSION_ID, otherSession, uuid.New()),
		},
		// no object and no list: they change only the signed in user
		"POST " + v + ROUTE_PORTAL_LOGOUT:                 {},
		"POST " + v + ROUTE_PORTAL_ACCOUNT_PASSWORD:       {},
		"GET " + v + ROUTE_PORTAL_ACCOUNT_PASSKEYS:        {own: []string{v + ROUTE_PORTAL_ACCOUNT_PASSKEYS}},
		"POST " + v + ROUTE_PORTAL_ACCOUNT_PASSKEYS_BEGIN: {},
		"POST " + v + ROUTE_PORTAL_ACCOUNT_PASSKEYS:       {},
		"POST " + v + ROUTE_PORTAL_ACCOUNT_PASSKEY_REMOVE: {
			foreign: with(v+ROUTE_PORTAL_ACCOUNT_PASSKEY_REMOVE, f.bobPasskey, uuid.New()),
		},

		"GET " + v + ROUTE_PORTAL_DASHBOARD: {own: []string{v + ROUTE_PORTAL_DASHBOARD}},
		"GET " + v + ROUTE_PORTAL_CAMPAIGNS: {own: states(v + ROUTE_PORTAL_CAMPAIGNS)},
		"GET " + v + ROUTE_PORTAL_CAMPAIGN_ID: {
			foreign: with(v+ROUTE_PORTAL_CAMPAIGN_ID, foreignCampaigns...),
			own:     with(v+ROUTE_PORTAL_CAMPAIGN_ID, ownCampaigns...),
		},
		"GET " + v + ROUTE_PORTAL_CAMPAIGN_GROUPS: {
			foreign: byValues(with(v+ROUTE_PORTAL_CAMPAIGN_GROUPS, foreignCampaigns...)),
			own:     byValues(with(v+ROUTE_PORTAL_CAMPAIGN_GROUPS, ownCampaigns...)),
		},
		"GET " + v + ROUTE_PORTAL_CAMPAIGN_RECIPIENTS: {
			foreign: with(v+ROUTE_PORTAL_CAMPAIGN_RECIPIENTS, foreignCampaigns...),
			own:     with(v+ROUTE_PORTAL_CAMPAIGN_RECIPIENTS, ownCampaigns...),
		},
		"GET " + v + ROUTE_PORTAL_CAMPAIGN_TIMELINE: {
			foreign: with(v+ROUTE_PORTAL_CAMPAIGN_TIMELINE, foreignCampaigns...),
			own:     with(v+ROUTE_PORTAL_CAMPAIGN_TIMELINE, ownCampaigns...),
		},
		"GET " + v + ROUTE_PORTAL_CAMPAIGN_REPORT: {
			foreign: with(v+ROUTE_PORTAL_CAMPAIGN_REPORT, foreignCampaigns...),
			own:     with(v+ROUTE_PORTAL_CAMPAIGN_REPORT, ownCampaigns...),
		},
		"GET " + v + ROUTE_PORTAL_CAMPAIGN_DETAILS: {
			foreign: with(v+ROUTE_PORTAL_CAMPAIGN_DETAILS, foreignCampaigns...),
			own:     with(v+ROUTE_PORTAL_CAMPAIGN_DETAILS, ownCampaigns...),
		},
		"GET " + v + ROUTE_PORTAL_CAMPAIGN_PREVIEW: {
			foreign: previews(foreignCampaigns),
			own:     previews(ownCampaigns),
		},
		"GET " + v + ROUTE_PORTAL_CAMPAIGN_ALLOW_LISTING: {
			foreign: with(v+ROUTE_PORTAL_CAMPAIGN_ALLOW_LISTING, foreignCampaigns...),
			own:     with(v+ROUTE_PORTAL_CAMPAIGN_ALLOW_LISTING, ownCampaigns...),
		},
		"GET " + v + ROUTE_PORTAL_PROGRAMS: {own: states(v + ROUTE_PORTAL_PROGRAMS)},
		"GET " + v + ROUTE_PORTAL_PROGRAM_ID: {
			foreign: with(v+ROUTE_PORTAL_PROGRAM_ID, foreignPrograms...),
			own:     with(v+ROUTE_PORTAL_PROGRAM_ID, ownPrograms...),
		},
		"GET " + v + ROUTE_PORTAL_PROGRAM_TIMELINE: {
			foreign: with(v+ROUTE_PORTAL_PROGRAM_TIMELINE, foreignPrograms...),
			own:     with(v+ROUTE_PORTAL_PROGRAM_TIMELINE, ownPrograms...),
		},
		"GET " + v + ROUTE_PORTAL_PROGRAM_GROUPS: {
			foreign: byValues(with(v+ROUTE_PORTAL_PROGRAM_GROUPS, foreignPrograms...)),
			own:     byValues(with(v+ROUTE_PORTAL_PROGRAM_GROUPS, ownPrograms...)),
		},
		"GET " + v + ROUTE_PORTAL_PROGRAM_RECIPIENTS: {
			foreign: with(v+ROUTE_PORTAL_PROGRAM_RECIPIENTS, foreignPrograms...),
			own:     with(v+ROUTE_PORTAL_PROGRAM_RECIPIENTS, ownPrograms...),
		},
		"GET " + schedule: {
			foreign: scheduleForeign,
			own:     []string{scheduleOf(f.id("ownco-program"), f.id("ownco-alice"))},
		},
		"GET " + v + ROUTE_PORTAL_PROGRAM_REPORT: {
			foreign: with(v+ROUTE_PORTAL_PROGRAM_REPORT, foreignPrograms...),
			own:     with(v+ROUTE_PORTAL_PROGRAM_REPORT, ownPrograms...),
		},
		"GET " + v + ROUTE_PORTAL_PROGRAM_ALLOW_LISTING: {
			foreign: with(v+ROUTE_PORTAL_PROGRAM_ALLOW_LISTING, foreignPrograms...),
			own:     with(v+ROUTE_PORTAL_PROGRAM_ALLOW_LISTING, ownPrograms...),
		},
		"GET " + v + ROUTE_PORTAL_RECIPIENTS: {own: []string{v + ROUTE_PORTAL_RECIPIENTS, v + ROUTE_PORTAL_RECIPIENTS + "?search=alice"}},
		"GET " + v + ROUTE_PORTAL_RECIPIENT_ID: {
			foreign: with(v+ROUTE_PORTAL_RECIPIENT_ID, foreignRecipients...),
			own:     with(v+ROUTE_PORTAL_RECIPIENT_ID, ownRecipients...),
		},
		"GET " + v + ROUTE_PORTAL_RECIPIENT_HISTORY: {
			foreign: with(v+ROUTE_PORTAL_RECIPIENT_HISTORY, foreignRecipients...),
			own:     with(v+ROUTE_PORTAL_RECIPIENT_HISTORY, ownRecipients...),
		},
		"GET " + v + ROUTE_PORTAL_GROUPS: {own: []string{v + ROUTE_PORTAL_GROUPS}},
		"GET " + v + ROUTE_PORTAL_GROUP_ID: {
			foreign: with(v+ROUTE_PORTAL_GROUP_ID, foreignGroups...),
			own:     with(v+ROUTE_PORTAL_GROUP_ID, ownGroups...),
		},
		"GET " + v + ROUTE_PORTAL_GROUP_RECIPIENTS: {
			foreign: with(v+ROUTE_PORTAL_GROUP_RECIPIENTS, foreignGroups...),
			own:     with(v+ROUTE_PORTAL_GROUP_RECIPIENTS, ownGroups...),
		},
	}
}

// TestPortalReadScope walks every route of the portal engine. A route that
// needs a session must have a case, so a new route fails here until it is
// covered. Every id of another company, a global row, a hidden campaign of a
// program, a test campaign, a draft program or an unknown id is not found,
// and no answer with c1 ids holds a row of another company or a global row.
func TestPortalReadScope(t *testing.T) {
	f := newPortalReadFixture(t)
	f.signIn("bob", "portal.c2.test", 0)
	var other database.PortalSession
	if err := f.db.Where("company_id = ? AND stage = ?", f.c2.String(), "full").First(&other).Error; err != nil {
		t.Fatal(err)
	}
	f.scopeWalk(t, *other.ID)
}

// scopeWalk walks every session route as alice, see TestPortalReadScope.
// otherSession is a session of a company admin of c2.
func (f *portalReadFixture) scopeWalk(t *testing.T, otherSession uuid.UUID) {
	t.Helper()
	cases := f.portalRouteCases(otherSession)
	// the names and ids of every row c1 must never see
	foreign := []string{"otherco", "globalrow"}
	for name, id := range f.ids {
		if strings.HasPrefix(name, "otherco") || strings.HasPrefix(name, "globalrow") ||
			name == "ownco-program-draft" || name == "ownco-campaign-test" || name == "ownco-program-hidden" {
			foreign = append(foreign, id.String())
		}
	}
	walked := 0
	for _, route := range f.engine.Routes() {
		if !strings.HasPrefix(route.Path, ROUTE_PORTAL_V1) || portalPublicRoute(route.Path) {
			continue
		}
		key := route.Method + " " + route.Path
		tc, ok := cases[key]
		if !ok {
			t.Errorf("%s has no scope case, add one to portalRouteCases", key)
			continue
		}
		walked++
		for _, path := range tc.foreign {
			rec := f.call(route.Method, path)
			if rec.Code != http.StatusNotFound {
				t.Errorf("%s %s: want 404, got %d %s", route.Method, path, rec.Code, rec.Body.String())
			}
		}
		for _, path := range tc.own {
			rec := f.call(route.Method, path)
			body := rec.Body.String()
			for _, s := range foreign {
				if strings.Contains(body, s) {
					t.Errorf("%s %s answers a row of another owner (%s): %s", route.Method, path, s, body)
				}
			}
		}
	}
	if walked < len(cases) {
		t.Errorf("walked %d routes, %d cases: a case has no route", walked, len(cases))
	}
}

// TestPortalReadPayloadGuard calls every session route with c1 ids under
// the most open policy and checks no answer holds submitted data, lure
// codes, infrastructure or operator text
func TestPortalReadPayloadGuard(t *testing.T) {
	f := newPortalReadFixture(t)
	cases := f.portalRouteCases(uuid.New())
	ok := 0
	for key, tc := range cases {
		method := strings.SplitN(key, " ", 2)[0]
		if method != http.MethodGet {
			continue
		}
		for _, path := range tc.own {
			rec := f.get(path)
			body := rec.Body.String()
			if rec.Code == http.StatusOK {
				ok++
			}
			// the campaign details and the allow listing name the phishing
			// domain on purpose, and a page preview shows the page
			details := strings.Contains(path, "/details") || strings.Contains(path, "/allow-listing")
			preview := strings.Contains(path, "/details/")
			for _, m := range portalMarkers {
				if (details && m == "markdomain") || (preview && m == "MARK-PAGE-CONTENT") {
					continue
				}
				if strings.Contains(body, m) {
					t.Errorf("%s answers %s: %s", path, m, body)
				}
			}
		}
	}
	if ok < 40 {
		t.Fatalf("only %d answers were 200, the guard read too little", ok)
	}
	// the most open policy does show the event client, which is no secret
	rec := f.get(ROUTE_PORTAL_V1 + "/campaigns/" + f.id("ownco-campaign-done").String() + "/timeline")
	if !strings.Contains(rec.Body.String(), "TestAgent/1") {
		t.Fatalf("timeline: %s", rec.Body.String())
	}
}

// portalJSON decodes the data of a portal answer
func portalJSON(t *testing.T, rec *httptest.ResponseRecorder, out any) {
	t.Helper()
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		t.Fatalf("decode data %s: %v", string(env.Data), err)
	}
}

// TestPortalReadPolicyGates checks each policy field hides its routes and
// fields, and the anonymous, anonymized, upcoming, draft and test rules
func TestPortalReadPolicyGates(t *testing.T) {
	f := newPortalReadFixture(t)
	v := ROUTE_PORTAL_V1
	done := f.id("ownco-campaign-done").String()
	anon := f.id("ownco-campaign-anon").String()
	anonymized := f.id("ownco-campaign-anonymized").String()
	upcoming := f.id("ownco-campaign-upcoming").String()
	program := f.id("ownco-program").String()
	anonProgram := f.id("ownco-program-anon").String()
	upcomingProgram := f.id("ownco-program-upcoming").String()
	alice := f.id("ownco-alice").String()
	want := func(path string, code int) *httptest.ResponseRecorder {
		t.Helper()
		rec := f.get(path)
		if rec.Code != code {
			t.Errorf("%s: want %d, got %d %s", path, code, rec.Code, rec.Body.String())
		}
		return rec
	}

	// lists: hidden campaigns of programs, test campaigns and drafts never
	all := ""
	for _, state := range []string{"active", "completed", "upcoming"} {
		all += want(v+"/campaigns?state="+state, http.StatusOK).Body.String()
		all += want(v+"/programs?state="+state, http.StatusOK).Body.String()
	}
	for _, name := range []string{"ownco-program-hidden", "ownco-campaign-test", "ownco-program-draft"} {
		if strings.Contains(all, name) {
			t.Errorf("a list holds %s", name)
		}
	}
	for _, name := range []string{"ownco-campaign-done", "ownco-campaign-upcoming", "ownco-program-upcoming", "ownco-program-anon"} {
		if !strings.Contains(all, name) {
			t.Errorf("the lists miss %s", name)
		}
	}
	want(v+"/campaigns?state=active&sortBy=lure_code", http.StatusBadRequest)
	want(v+"/campaigns?state=nope", http.StatusBadRequest)
	want(v+"/campaigns/"+done+"/groups?by=template", http.StatusBadRequest)

	// named: outcomes per person with times and client
	var people struct {
		Rows []map[string]any `json:"rows"`
	}
	portalJSON(t, want(v+"/campaigns/"+done+"/recipients?sortBy=name", http.StatusOK), &people)
	if len(people.Rows) != 4 || people.Rows[0]["submittedAt"] == nil || people.Rows[0]["recipientId"] == nil {
		t.Fatalf("named people: %v", people.Rows)
	}
	var history struct {
		Rows []map[string]any `json:"rows"`
	}
	portalJSON(t, want(v+"/recipients/"+alice+"/history", http.StatusOK), &history)
	names := []string{}
	for _, r := range history.Rows {
		names = append(names, r["name"].(string))
	}
	joined := strings.Join(names, ",")
	if !strings.Contains(joined, "ownco-campaign-done") || !strings.Contains(joined, "ownco-program") || !strings.Contains(joined, "ownco-campaign-training") ||
		strings.Contains(joined, "anon") || strings.Contains(joined, "hidden") || strings.Contains(joined, "test") {
		t.Fatalf("history: %v", names)
	}
	for _, r := range history.Rows {
		if r["sentAt"] == nil {
			t.Fatalf("history without send time under show_event_times: %v", r)
		}
		// only the training campaign is a training row
		if training := r["name"] == "ownco-campaign-training"; r["isTraining"] != training {
			t.Fatalf("history training flag: %v", r)
		}
	}
	// sentSchedule returns the sent rows of alice's program schedule
	sentSchedule := func() []map[string]any {
		t.Helper()
		var schedule struct {
			Rows []map[string]any `json:"rows"`
		}
		portalJSON(t, want(v+"/programs/"+program+"/recipients/"+alice+"/schedule", http.StatusOK), &schedule)
		sent := []map[string]any{}
		for _, r := range schedule.Rows {
			if r["status"] == "sent" {
				sent = append(sent, r)
			}
		}
		if len(sent) == 0 {
			t.Fatalf("no sent schedule row: %v", schedule.Rows)
		}
		return sent
	}
	for _, r := range sentSchedule() {
		if r["sentAt"] == nil {
			t.Fatalf("schedule without send time under show_event_times: %v", r)
		}
	}

	// anonymous and anonymized: sizes only, never per person, whatever the
	// detail level
	for _, id := range []string{anon, anonymized} {
		var groups struct {
			OutcomesHidden bool             `json:"outcomesHidden"`
			Rows           []map[string]any `json:"rows"`
		}
		portalJSON(t, want(v+"/campaigns/"+id+"/groups?by=department", http.StatusOK), &groups)
		if !groups.OutcomesHidden || len(groups.Rows) == 0 {
			t.Fatalf("anonymous groups: %+v", groups)
		}
		for _, r := range groups.Rows {
			for _, k := range []string{"clicked", "submitted", "reported", "trainingStarted", "trainingCompleted"} {
				if r[k] != nil {
					t.Errorf("anonymous group row has %s: %v", k, r)
				}
			}
		}
		want(v+"/campaigns/"+id+"/recipients", http.StatusForbidden)
		want(v+"/campaigns/"+id+"/timeline", http.StatusForbidden)
	}
	var programGroups struct {
		Anonymous bool             `json:"anonymous"`
		Rows      []map[string]any `json:"rows"`
	}
	portalJSON(t, want(v+"/programs/"+anonProgram+"/groups?by=department", http.StatusOK), &programGroups)
	if !programGroups.Anonymous || len(programGroups.Rows) != 0 {
		t.Fatalf("anonymous program groups: %+v", programGroups)
	}
	want(v+"/programs/"+anonProgram+"/recipients", http.StatusForbidden)
	want(v+"/programs/"+anonProgram+"/recipients/"+alice+"/schedule", http.StatusForbidden)
	want(v+"/programs/"+program+"/recipients", http.StatusOK)

	// grouped: no per person route
	f.policy(map[string]any{"results_detail": "grouped"})
	want(v+"/campaigns/"+done+"/groups?by=department", http.StatusOK)
	want(v+"/campaigns/"+done+"/recipients", http.StatusForbidden)
	want(v+"/campaigns/"+done+"/timeline", http.StatusForbidden)
	want(v+"/programs/"+program+"/recipients", http.StatusForbidden)
	want(v+"/recipients/"+alice+"/history", http.StatusForbidden)
	// aggregate: no grouping either
	f.policy(map[string]any{"results_detail": "aggregate"})
	want(v+"/campaigns/"+done+"/groups?by=department", http.StatusForbidden)
	want(v+"/programs/"+program+"/groups?by=department", http.StatusForbidden)
	want(v+"/campaigns/"+done, http.StatusOK)
	f.policy(map[string]any{"results_detail": "named"})

	// event times and client
	f.policy(map[string]any{"show_event_client": false})
	rec := want(v+"/campaigns/"+done+"/timeline", http.StatusOK)
	if strings.Contains(rec.Body.String(), "192.0.2.10") || strings.Contains(rec.Body.String(), "TestAgent") {
		t.Fatalf("client without show_event_client: %s", rec.Body.String())
	}
	f.policy(map[string]any{"show_event_times": false})
	want(v+"/campaigns/"+done+"/timeline", http.StatusForbidden)
	portalJSON(t, want(v+"/campaigns/"+done+"/recipients", http.StatusOK), &people)
	for _, r := range people.Rows {
		for _, k := range []string{"sentAt", "readAt", "clickedAt", "submittedAt", "reportedAt"} {
			if r[k] != nil {
				t.Errorf("time %s without show_event_times: %v", k, r)
			}
		}
	}
	portalJSON(t, want(v+"/recipients/"+alice+"/history", http.StatusOK), &history)
	if len(history.Rows) == 0 {
		t.Fatal("no history")
	}
	for _, r := range history.Rows {
		if r["sentAt"] != nil {
			t.Errorf("history send time without show_event_times: %v", r)
		}
	}
	for _, r := range sentSchedule() {
		if r["sentAt"] != nil {
			t.Errorf("schedule send time without show_event_times: %v", r)
		}
	}

	// upcoming
	f.policy(map[string]any{"show_upcoming": false})
	want(v+"/campaigns?state=upcoming", http.StatusForbidden)
	want(v+"/programs?state=upcoming", http.StatusForbidden)
	want(v+"/campaigns/"+upcoming, http.StatusNotFound)
	want(v+"/programs/"+upcomingProgram, http.StatusNotFound)
	want(v+"/programs/"+program+"/recipients/"+alice+"/schedule", http.StatusForbidden)
	var timeline struct {
		Buckets []map[string]any `json:"buckets"`
	}
	portalJSON(t, want(v+"/programs/"+program+"/timeline", http.StatusOK), &timeline)
	for _, b := range timeline.Buckets {
		if b["planned"].(float64) != 0 {
			t.Fatalf("planned sends without show_upcoming: %v", b)
		}
	}
	var dash map[string]any
	portalJSON(t, want(v+"/dashboard", http.StatusOK), &dash)
	if dash["campaigns"].(map[string]any)["upcoming"] != nil || strings.Contains(f.get(v+"/dashboard").Body.String(), "upcoming\",\"") {
		t.Fatalf("dashboard upcoming without show_upcoming: %v", dash)
	}
	if strings.Contains(f.get(v+"/dashboard").Body.String(), "ownco-campaign-upcoming") {
		t.Fatal("dashboard lists an upcoming campaign without show_upcoming")
	}
	f.policy(map[string]any{"show_upcoming": true})
	want(v+"/campaigns/"+upcoming, http.StatusOK)
	want(v+"/programs/"+program+"/recipients/"+alice+"/schedule", http.StatusOK)

	// whole features
	f.policy(map[string]any{"view_programs": false})
	want(v+"/programs?state=active", http.StatusForbidden)
	want(v+"/programs/"+program, http.StatusForbidden)
	want(v+"/programs/"+program+"/timeline", http.StatusForbidden)
	portalJSON(t, want(v+"/dashboard", http.StatusOK), &dash)
	if dash["programs"] != nil || dash["recentPrograms"] != nil {
		t.Fatalf("dashboard programs without view_programs: %v", dash)
	}
	portalJSON(t, want(v+"/recipients/"+alice+"/history", http.StatusOK), &history)
	for _, r := range history.Rows {
		if r["kind"] == "program" {
			t.Fatalf("history program without view_programs: %v", r)
		}
	}
	f.policy(map[string]any{"view_programs": true, "view_recipients": false})
	want(v+"/recipients", http.StatusForbidden)
	want(v+"/recipients/"+alice, http.StatusForbidden)
	want(v+"/groups", http.StatusForbidden)
	want(v+"/groups/"+f.id("ownco-group").String()+"/recipients", http.StatusForbidden)
	f.policy(map[string]any{"view_recipients": true, "download_reports": false})
	want(v+"/campaigns/"+done+"/report.pdf", http.StatusForbidden)
	want(v+"/programs/"+program+"/report.pdf", http.StatusForbidden)
	f.policy(map[string]any{"download_reports": true})
	// an open campaign has no report
	want(v+"/campaigns/"+anon+"/report.pdf", http.StatusForbidden)

	// PDF reports off for the install: the session hides the download
	downloadReports := func() bool {
		t.Helper()
		var body struct {
			Data struct {
				Policy struct {
					DownloadReports bool `json:"downloadReports"`
				} `json:"policy"`
			} `json:"data"`
		}
		if err := json.Unmarshal(want(v+"/session", http.StatusOK).Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.Data.Policy.DownloadReports
	}
	if !downloadReports() {
		t.Error("session hides downloads while reports are on")
	}
	setReports := func(on string) {
		t.Helper()
		if err := f.db.Model(&database.Option{}).Where("key = ?", data.OptionKeyReportPDFEnabled).Update("value", on).Error; err != nil {
			t.Fatal(err)
		}
	}
	setReports("false")
	defer setReports("true")
	if downloadReports() {
		t.Error("session offers downloads while reports are off for the install")
	}
	want(v+"/campaigns/"+done+"/report.pdf", http.StatusNotFound)
}

// TestPortalReadTestCampaigns checks a test campaign is on no read route
// while show_test_campaigns is off, and with it on is listed, counted and
// shown like another campaign with the anonymous rules kept
func TestPortalReadTestCampaigns(t *testing.T) {
	f := newPortalReadFixture(t)
	v := ROUTE_PORTAL_V1
	test := f.id("ownco-campaign-test").String()
	alice := f.id("ownco-alice").String()
	// the newest campaign, so it is one of the recent campaigns of the dashboard
	if err := f.db.Model(&database.Campaign{}).Where("id = ?", test).Update("created_at", f.at(time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	perCampaign := []string{
		v + "/campaigns/" + test,
		v + "/campaigns/" + test + "/groups?by=department",
		v + "/campaigns/" + test + "/recipients",
		v + "/campaigns/" + test + "/timeline",
		v + "/campaigns/" + test + "/report.pdf",
	}
	reads := func() string {
		body := ""
		for _, state := range []string{"active", "completed", "upcoming"} {
			body += f.get(v + "/campaigns?state=" + state).Body.String()
		}
		body += f.get(v + "/dashboard").Body.String()
		body += f.get(v + "/recipients/" + alice + "/history").Body.String()
		return body
	}
	activeCount := func() float64 {
		var dash map[string]any
		portalJSON(t, f.get(v+"/dashboard"), &dash)
		return dash["campaigns"].(map[string]any)["active"].(float64)
	}

	for _, value := range []any{nil, false} {
		f.policy(map[string]any{"show_test_campaigns": value})
		if body := reads(); strings.Contains(body, "ownco-campaign-test") || strings.Contains(body, test) {
			t.Fatalf("show_test_campaigns %v: a read holds the test campaign", value)
		}
		for _, path := range perCampaign {
			if rec := f.get(path); rec.Code != http.StatusNotFound {
				t.Errorf("show_test_campaigns %v: %s want 404, got %d", value, path, rec.Code)
			}
		}
	}
	off := activeCount()

	f.policy(map[string]any{"show_test_campaigns": true})
	var list struct {
		Rows []map[string]any `json:"rows"`
	}
	portalJSON(t, f.get(v+"/campaigns?state=active"), &list)
	found := false
	for _, r := range list.Rows {
		if r["id"] == test {
			found = r["isTest"] == true
		}
	}
	if !found {
		t.Fatalf("the active list must hold the test campaign marked isTest: %v", list.Rows)
	}
	if on := activeCount(); on != off+1 {
		t.Fatalf("dashboard active count with test campaigns: %v, without %v", on, off)
	}
	if body := f.get(v + "/dashboard").Body.String(); !strings.Contains(body, "ownco-campaign-test") {
		t.Fatal("the dashboard must list the test campaign")
	}
	if body := f.get(v + "/recipients/" + alice + "/history").Body.String(); !strings.Contains(body, "ownco-campaign-test") {
		t.Fatal("the history must hold the test campaign")
	}
	for _, path := range perCampaign[:4] {
		if rec := f.get(path); rec.Code != http.StatusOK {
			t.Errorf("%s want 200, got %d %s", path, rec.Code, rec.Body.String())
		}
	}

	// an anonymous test campaign keeps the anonymous rules
	if err := f.db.Model(&database.Campaign{}).Where("id = ?", test).Update("is_anonymous", true).Error; err != nil {
		t.Fatal(err)
	}
	for _, path := range perCampaign[2:4] {
		if rec := f.get(path); rec.Code != http.StatusForbidden {
			t.Errorf("anonymous test campaign %s want 403, got %d", path, rec.Code)
		}
	}
	if body := f.get(v + "/recipients/" + alice + "/history").Body.String(); strings.Contains(body, "ownco-campaign-test") {
		t.Fatal("the history must not hold an anonymous test campaign")
	}
}

// TestPortalReadAllowListing checks the allow listing routes: with the
// policy off they answer 403 before any lookup, the answer holds the lists
// of the admin allow listing of the same campaign or program and nothing
// else (no template names or ids, no sender settings), and a template,
// domain, email or sender of another company is left out
func TestPortalReadAllowListing(t *testing.T) {
	f := newPortalReadFixture(t)
	v := ROUTE_PORTAL_V1
	set := func(model any, where, name, column string, value any) {
		t.Helper()
		if err := f.db.Model(model).Where(where+" = ?", name).Update(column, value).Error; err != nil {
			t.Fatal(err)
		}
	}
	set(&database.SMTPConfiguration{}, "name", "ownco-smtp", "public_sending_ips", "192.0.2.10")
	set(&database.SMTPConfiguration{}, "name", "otherco-smtp", "public_sending_ips", "198.51.100.20")
	set(&database.Email{}, "name", "otherco-email", "mail_from", "bounce@otherco-mail.test")
	campaignPath := func(id uuid.UUID) string {
		return strings.Replace(v+ROUTE_PORTAL_CAMPAIGN_ALLOW_LISTING, ":id", id.String(), 1)
	}
	programPath := func(id uuid.UUID) string {
		return strings.Replace(v+ROUTE_PORTAL_PROGRAM_ALLOW_LISTING, ":id", id.String(), 1)
	}

	// the answer equals the lists of the admin computation
	admin := &model.Session{IP: "127.0.0.1", User: &model.User{
		ID:   nullable.NewNullableWithValue(uuid.New()),
		Role: &model.Role{ID: uuid.New(), Name: data.RoleSuperAdministrator},
	}}
	c1 := f.c1
	campaignID, programID := f.id("ownco-campaign-done"), f.id("ownco-program")
	fromCampaign, err := f.svc.AllowListingService.GetByCampaignID(f.ctx, admin, &campaignID, &c1)
	if err != nil {
		t.Fatal(err)
	}
	fromProgram, err := f.svc.AllowListingService.GetByProgramID(f.ctx, admin, &programID, &c1)
	if err != nil {
		t.Fatal(err)
	}
	for path, full := range map[string]*model.AllowListing{
		campaignPath(campaignID): fromCampaign,
		programPath(programID):   fromProgram,
	} {
		rec := f.get(path)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		var answer struct {
			Data map[string]json.RawMessage `json:"data"`
		}
		portalJSONOf(t, rec, &answer)
		// through a map, so both have the same key order
		var wantMap map[string]json.RawMessage
		raw, _ := json.Marshal(model.ToPortalAllowListing(full))
		_ = json.Unmarshal(raw, &wantMap)
		want, _ := json.Marshal(wantMap)
		got, _ := json.Marshal(answer.Data)
		if string(got) != string(want) {
			t.Errorf("%s: got %s, want %s", path, got, want)
		}
		if len(answer.Data) != 6 || !strings.Contains(string(got), "markdomainownco.test/*") ||
			!strings.Contains(string(got), "192.0.2.10") || !strings.Contains(string(got), "example.test") {
			t.Errorf("%s: the lists are not filled: %s", path, got)
		}
		body := rec.Body.String()
		for _, s := range []string{"MARK-TEMPLATE", f.id("ownco-template").String(), "ownco-smtp", "ownco-api", "MARK-SMTP", "MARK-API",
			"templates", "senderName", "senderID", "missing", "deletedTemplates"} {
			if strings.Contains(body, s) {
				t.Errorf("%s answers %s: %s", path, s, body)
			}
		}
	}

	// a template, domain, email and sender of another company are left out,
	// even when a template of c1 points at them
	var otherDomain database.Domain
	if err := f.db.Where("name = ?", "markdomainotherco.test").First(&otherDomain).Error; err != nil {
		t.Fatal(err)
	}
	var smtp database.SMTPConfiguration
	if err := f.db.Where("name = ?", "otherco-smtp").First(&smtp).Error; err != nil {
		t.Fatal(err)
	}
	var email database.Email
	if err := f.db.Where("name = ?", "otherco-email").First(&email).Error; err != nil {
		t.Fatal(err)
	}
	crossTemplate, urlID := uuid.New(), uuid.New()
	f.create(&database.CampaignTemplate{ID: &crossTemplate, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "MARK-TEMPLATE-crossref",
		URLIdentifierID: &urlID, IsUsable: true, DomainID: &otherDomain.ID, SMTPConfigurationID: &smtp.ID,
		EmailID: email.ID, CompanyID: &c1})
	for _, id := range []uuid.UUID{
		f.campaign("ownco-campaign-crossref", &c1, crossTemplate, database.Campaign{SendStartAt: f.at(-2 * time.Hour)}, nil),
		f.campaign("ownco-campaign-foreigntemplate", &c1, f.id("otherco-template"), database.Campaign{SendStartAt: f.at(-2 * time.Hour)}, nil),
	} {
		rec := f.get(campaignPath(id))
		body := rec.Body.String()
		if rec.Code != http.StatusOK {
			t.Fatalf("cross company template: %d %s", rec.Code, body)
		}
		for _, s := range []string{"markdomainotherco", "198.51.100.20", "otherco-mail.test", "MARK-TEMPLATE"} {
			if strings.Contains(body, s) {
				t.Errorf("a row of another company is answered (%s): %s", s, body)
			}
		}
	}

	// another company's campaign or program is not found
	for _, path := range []string{
		campaignPath(f.id("otherco-campaign-done")), campaignPath(f.id("ownco-program-hidden")), campaignPath(f.id("ownco-campaign-test")),
		programPath(f.id("otherco-program")), programPath(f.id("ownco-program-draft")),
	} {
		if rec := f.get(path); rec.Code != http.StatusNotFound {
			t.Errorf("%s: want 404, got %d", path, rec.Code)
		}
	}

	// policy off: 403 for every id, before any lookup
	f.policy(map[string]any{"allow_listing": false})
	for _, path := range []string{
		campaignPath(campaignID), campaignPath(f.id("otherco-campaign-done")), campaignPath(uuid.New()),
		programPath(programID), programPath(f.id("otherco-program")), programPath(uuid.New()),
	} {
		if rec := f.get(path); rec.Code != http.StatusForbidden {
			t.Errorf("%s with allow listing off: want 403, got %d", path, rec.Code)
		}
	}
	rec := f.get(v + ROUTE_PORTAL_SESSION)
	if !strings.Contains(rec.Body.String(), `"allowListing":false`) {
		t.Fatalf("the session must tell the portal allow listing is off: %s", rec.Body.String())
	}
}

// TestPortalReadCampaignDetails checks the campaign details and previews:
// the policy gate (Off before any lookup, After close only once closed,
// Always), what the list holds, that it has no lure URL, recipient id or
// sender configuration, that proxy domains are named, that only stamped
// languages are listed, and that a preview is a sandboxed document rendered
// with sample data, "#" links and inline cid images
func TestPortalReadCampaignDetails(t *testing.T) {
	f := newPortalReadFixture(t)
	v := ROUTE_PORTAL_V1
	done := f.id("ownco-campaign-done").String()
	anon := f.id("ownco-campaign-anon").String()
	foreign := f.id("otherco-campaign-done").String()
	details := func(id string) string { return v + "/campaigns/" + id + "/details" }
	preview := func(id, key string) string { return details(id) + "/" + key }
	want := func(path string, code int) *httptest.ResponseRecorder {
		t.Helper()
		rec := f.get(path)
		if rec.Code != code {
			t.Fatalf("%s: want %d, got %d %s", path, code, rec.Code, rec.Body.String())
		}
		return rec
	}
	policyOf := func() string {
		var info model.PortalSessionInfo
		portalJSON(t, want(v+ROUTE_PORTAL_SESSION, http.StatusOK), &info)
		return info.Policy.CampaignDetails
	}
	uuidPattern := regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	clean := func(rec *httptest.ResponseRecorder) {
		t.Helper()
		body := rec.Body.String()
		for _, m := range portalMarkers {
			if m != "markdomain" && strings.Contains(body, m) {
				t.Errorf("details hold %s: %s", m, body)
			}
		}
		for _, s := range []string{"https://", "/wf/open", "MARK-LURE-CODE", "bounce@example.test", "otherco"} {
			if strings.Contains(body, s) {
				t.Errorf("details hold %q: %s", s, body)
			}
		}
		if id := uuidPattern.FindString(body); id != "" {
			t.Errorf("details hold an id %s: %s", id, body)
		}
	}

	// built in Always, an open anonymous campaign shows its details
	if got := policyOf(); got != model.PortalCampaignDetailsAlways {
		t.Fatalf("built in campaign details: %s", got)
	}
	rec := want(details(anon), http.StatusOK)
	clean(rec)
	var got model.PortalCampaignDetails
	portalJSON(t, rec, &got)
	if len(got.Emails) != 1 || len(got.Domains) != 1 || got.Domains[0] != "markdomainownco.test" {
		t.Fatalf("details: %+v", got)
	}
	if e := got.Emails[0]; e != (model.PortalDetailEmail{Subject: "Invoice for Rick", FromName: "IT Desk", FromAddress: "it-desk@example.test",
		Preview: model.PortalDetailPreview{Email: "0-email", Landing: "0-landing"}}) {
		t.Fatalf("details email: %+v", e)
	}

	// a preview is its own document under the sandbox policy
	rec = want(preview(anon, "0-email"), http.StatusOK)
	for header, value := range map[string]string{
		"Content-Security-Policy": "sandbox allow-scripts allow-forms allow-popups allow-modals; frame-ancestors 'self'",
		"Content-Type":            "text/html; charset=utf-8",
		"X-Content-Type-Options":  "nosniff",
		"X-Frame-Options":         "SAMEORIGIN",
		"Referrer-Policy":         "no-referrer",
		"Cache-Control":           "no-store",
	} {
		if got := rec.Header().Get(header); got != value {
			t.Errorf("preview %s: %q", header, got)
		}
	}
	if body := rec.Body.String(); body != `<p>Hello Rick</p><a href="#">Open</a>` {
		t.Fatalf("email preview: %s", body)
	}
	if body := want(preview(anon, "0-landing"), http.StatusOK).Body.String(); body != "<p>MARK-PAGE-CONTENT</p>" {
		t.Fatalf("page preview: %s", body)
	}
	// only keys the details give: no after page here, no second email, and
	// nothing that is not a key
	for _, key := range []string{"0-after", "1-email", "00-email", "0-Email", "-0-email", "0-email ", "0-email-x", "1000-email", "0-before", "x"} {
		want(preview(anon, url.PathEscape(key)), http.StatusNotFound)
	}
	want(preview(foreign, "0-email"), http.StatusNotFound)
	want(preview(uuid.New().String(), "0-email"), http.StatusNotFound)
	// a preview is a navigation, it needs no X-Portal header but a session
	if rec := f.do(portalRequest{host: f.host, path: preview(anon, "0-email"), cookie: f.cookie, remote: f.remote, plain: true}); rec.Code != http.StatusOK {
		t.Fatalf("preview without X-Portal: %d", rec.Code)
	}
	if rec := f.do(portalRequest{host: f.host, path: preview(anon, "0-email"), remote: f.remote, plain: true}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("preview without a session: %d", rec.Code)
	}

	// Off refuses before any lookup, so another company's id is refused too
	f.policy(map[string]any{"campaign_details": model.PortalCampaignDetailsOff})
	if got := policyOf(); got != model.PortalCampaignDetailsOff {
		t.Fatalf("session flag: %s", got)
	}
	for _, path := range []string{details(done), details(foreign), details(uuid.New().String()),
		preview(done, "0-email"), preview(foreign, "0-email"), preview(done, "bad")} {
		want(path, http.StatusForbidden)
	}

	// After close shows a closed campaign only
	f.policy(map[string]any{"campaign_details": model.PortalCampaignDetailsAfterClose})
	want(details(done), http.StatusOK)
	want(details(anon), http.StatusForbidden)
	want(details(foreign), http.StatusNotFound)
	want(preview(done, "0-email"), http.StatusOK)
	want(preview(anon, "0-email"), http.StatusForbidden)
	want(preview(foreign, "0-email"), http.StatusNotFound)
	if err := f.db.Model(&database.Campaign{}).Where("id = ?", anon).Update("closed_at", f.now).Error; err != nil {
		t.Fatal(err)
	}
	want(details(anon), http.StatusOK)

	// the domains of a proxy stage are named, the proxy settings are not
	f.policy(map[string]any{"campaign_details": nil})
	if err := f.db.AutoMigrate(&database.Proxy{}); err != nil {
		t.Fatal(err)
	}
	c1 := f.c1
	proxyID, proxyDomain, templateID, urlID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	f.create(&database.Proxy{ID: &proxyID, CreatedAt: &f.now, UpdatedAt: &f.now, CompanyID: &c1, Name: "MARK-TEMPLATE-proxy",
		StartURL: "https://MARK-PROXY-TARGET.test/", ProxyConfig: "MARK-PROXY-TARGET"})
	f.create(&database.Domain{ID: proxyDomain, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "login.proxyhost.test",
		ProxyID: &proxyID, Type: "proxy", ProxyTargetDomain: "MARK-PROXY-TARGET.test", CompanyID: &c1})
	tmpl := database.CampaignTemplate{}
	if err := f.db.Where("id = ?", f.id("ownco-template").String()).First(&tmpl).Error; err != nil {
		t.Fatal(err)
	}
	f.create(&database.CampaignTemplate{ID: &templateID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "MARK-TEMPLATE-aitm",
		URLIdentifierID: &urlID, IsUsable: true, DomainID: tmpl.DomainID, EmailID: tmpl.EmailID,
		LandingProxyID: &proxyID, CompanyID: &c1})
	aitm := f.campaign("ownco-campaign-aitm", &c1, templateID, database.Campaign{
		SendStartAt: f.at(-48 * time.Hour), ClosedAt: f.at(-time.Hour),
	}, nil).String()
	rec = want(details(aitm), http.StatusOK)
	clean(rec)
	got = model.PortalCampaignDetails{}
	portalJSON(t, rec, &got)
	if len(got.Emails) != 1 || strings.Join(got.Domains, ",") != "login.proxyhost.test,markdomainownco.test" {
		t.Fatalf("proxy details: %+v", got)
	}
	// a proxy stage has no preview
	if got.Emails[0].Preview != (model.PortalDetailPreview{Email: "0-email"}) {
		t.Fatalf("proxy previews: %+v", got.Emails[0].Preview)
	}
	want(preview(aitm, "0-landing"), http.StatusNotFound)

	// every recipient value, link, sender setting and tracker of a template
	// renders as sample data or "#", and an inline cid image is shown
	richEmail, beforePage, richPage, afterPage, rich, attachmentID := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	fields := "U[{{.URL}}] B[{{.BaseURL}}] R[{{.rID}}] T[{{.Tracker}}] TU[{{.TrackingURL}}] D[{{.DenyURL}}] " +
		"RU[{{.ReportURL}}] L[{{.BeforeLandingPageURL}}{{.LandingPageURL}}{{.AfterLandingPageURL}}] " +
		"K[{{.APIKey}}{{.CustomField1}}] E[{{.Email}} {{.To}} {{.FirstName}} {{.LastName}}] " +
		"RR[{{.RandomRecipient.Email}}] Q[{{qr .URL 1}}] DC[{{MicrosoftDeviceCode}}]"
	f.create(&database.Email{ID: &richEmail, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "rich-email",
		Content: `<img src="cid:logo.png"><img src="cid:big.png">` + fields, AddTrackingPixel: true, MailFrom: "bounce@example.test",
		Subject: "Rich {{.URL}}", From: "IT Desk <it-desk@example.test>", CompanyID: &c1})
	f.create(&database.Page{ID: &beforePage, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "before-page",
		Content: `<p>BEFORE</p>` + fields, CompanyID: &c1})
	f.create(&database.Page{ID: &richPage, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "rich-page",
		Content: `<form action="{{.URL}}"></form>` + fields, CompanyID: &c1})
	f.create(&database.Page{ID: &afterPage, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "rb-page",
		Content: `{{RemoteBrowserScript "x"}}`, CompanyID: &c1})
	if err := os.MkdirAll(filepath.Join(f.attachments, data.ASSET_GLOBAL_FOLDER), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.attachments, data.ASSET_GLOBAL_FOLDER, "logo.png"), []byte("PNGDATA"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.create(&database.Attachment{ID: &attachmentID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "logo", Filename: "logo.png"})
	f.create(&database.EmailAttachment{EmailID: &richEmail, AttachmentID: &attachmentID, IsInline: true})
	f.create(&database.CampaignTemplate{ID: &rich, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "MARK-TEMPLATE-rich",
		URLIdentifierID: &urlID, IsUsable: true, DomainID: tmpl.DomainID, EmailID: &richEmail, APISenderID: tmpl.APISenderID,
		BeforeLandingPageID: &beforePage, LandingPageID: &richPage, AfterLandingPageID: &afterPage, CompanyID: &c1})
	people := []uuid.UUID{f.id("ownco-alice"), f.id("ownco-bert")}
	richCampaign := f.campaign("ownco-campaign-rich", &c1, rich, database.Campaign{SendStartAt: f.at(-time.Hour)}, people).String()
	rec = want(details(richCampaign), http.StatusOK)
	got = model.PortalCampaignDetails{}
	portalJSON(t, rec, &got)
	// the remote browser after page has no preview
	if len(got.Emails) != 1 || got.Emails[0].Subject != "Rich #" ||
		got.Emails[0].Preview != (model.PortalDetailPreview{Email: "0-email", Before: "0-before", Landing: "0-landing"}) {
		t.Fatalf("rich details: %+v", got)
	}
	want(preview(richCampaign, "0-after"), http.StatusNotFound)
	sample := "U[#] B[https://markdomainownco.test] R[] T[] TU[] D[#] RU[#] L[###] K[] " +
		"E[rick@company.test rick@company.test Rick Xanders] RR[john.smith@example.test] Q[<table"
	for _, key := range []string{"0-email", "0-before", "0-landing"} {
		body := want(preview(richCampaign, key), http.StatusOK).Body.String()
		if !strings.Contains(body, sample) || !strings.Contains(body, "DC[ABCD-1234]") {
			t.Errorf("%s preview fields: %s", key, body)
		}
		for _, s := range []string{"MARK-API", "MARK-LURE-CODE", "ownco-alice", "ownco-bert", "/wf/open", "it-desk", "<script"} {
			if strings.Contains(body, s) {
				t.Errorf("%s preview holds %q: %s", key, s, body)
			}
		}
		if id := uuidPattern.FindString(body); id != "" {
			t.Errorf("%s preview holds an id %s", key, id)
		}
	}
	body := want(preview(richCampaign, "0-email"), http.StatusOK).Body.String()
	if !strings.Contains(body, `<img src="data:image/png;base64,UE5HREFUQQ==">`) || !strings.Contains(body, `<img src="cid:big.png">`) {
		t.Fatalf("inline image: %s", body)
	}
	if body := want(preview(richCampaign, "0-landing"), http.StatusOK).Body.String(); !strings.HasPrefix(body, `<form action="#"></form>`) {
		t.Fatalf("page form: %s", body)
	}

	// with Language by only the languages recipients were stamped with are
	// listed: Danish, not the template language or German
	daEmail, deEmail := uuid.New(), uuid.New()
	for code, id := range map[string]uuid.UUID{"da": daEmail, "de": deEmail} {
		id := id
		f.create(&database.Email{ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "lang-" + code,
			Content: "<p>" + code + " {{.URL}}</p>", MailFrom: "bounce@example.test", Subject: "Subject " + code,
			From: "it-desk@example.test", CompanyID: &c1})
		rowID := uuid.New()
		f.create(&database.CampaignTemplateLanguage{ID: &rowID, CreatedAt: &f.now, UpdatedAt: &f.now, CampaignTemplateID: &rich,
			Language: code, EmailID: &id, BeforeLandingPageID: &beforePage, LandingPageID: &richPage, AfterLandingPageID: &afterPage, IsUsable: true})
	}
	if err := f.db.Model(&database.CampaignTemplate{}).Where("id = ?", rich.String()).Update("language", "en").Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Model(&database.Campaign{}).Where("id = ?", richCampaign).
		Updates(map[string]any{"language_route_by": "country", "language_default": "en"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Model(&database.CampaignRecipient{}).Where("campaign_id = ?", richCampaign).Update("language", "da").Error; err != nil {
		t.Fatal(err)
	}
	got = model.PortalCampaignDetails{}
	portalJSON(t, want(details(richCampaign), http.StatusOK), &got)
	if len(got.Emails) != 1 || got.Emails[0].Language != "Danish" || got.Emails[0].Subject != "Subject da" {
		t.Fatalf("stamped languages: %+v", got.Emails)
	}
	if body := want(preview(richCampaign, "0-email"), http.StatusOK).Body.String(); body != "<p>da #</p>" {
		t.Fatalf("language preview: %s", body)
	}
	// a recipient in the template language adds it, listed first
	if err := f.db.Model(&database.CampaignRecipient{}).Where("campaign_id = ? AND recipient_id = ?", richCampaign, f.id("ownco-bert").String()).
		Update("language", nil).Error; err != nil {
		t.Fatal(err)
	}
	got = model.PortalCampaignDetails{}
	portalJSON(t, want(details(richCampaign), http.StatusOK), &got)
	if len(got.Emails) != 2 || got.Emails[0].Language != "English" || got.Emails[1].Language != "Danish" {
		t.Fatalf("stamped languages with the template language: %+v", got.Emails)
	}

	// a closed campaign whose templates were all deleted shows no emails
	if err := f.db.Where("campaign_id = ?", done).Delete(&database.CampaignTemplatePool{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Model(&database.Campaign{}).Where("id = ?", done).Update("campaign_template_id", nil).Error; err != nil {
		t.Fatal(err)
	}
	got = model.PortalCampaignDetails{}
	portalJSON(t, want(details(done), http.StatusOK), &got)
	if len(got.Emails) != 0 || len(got.Domains) != 0 {
		t.Fatalf("details without a template: %+v", got)
	}
	want(preview(done, "0-email"), http.StatusNotFound)
}

// TestPortalReadListTotals checks each row of the campaign and program lists
// carries the totals its page shows, and no more: the withheld counts of an
// anonymous program stay withheld
func TestPortalReadListTotals(t *testing.T) {
	f := newPortalReadFixture(t)
	v := ROUTE_PORTAL_V1
	f.policy(map[string]any{"show_test_campaigns": true})
	type totals struct {
		Sent              *int `json:"sent"`
		Clicked           *int `json:"clicked"`
		Reported          *int `json:"reported"`
		TrainingSent      *int `json:"trainingSent"`
		TrainingCompleted *int `json:"trainingCompleted"`
	}
	type row struct {
		ID         string  `json:"id"`
		Name       string  `json:"name"`
		State      string  `json:"state"`
		IsTraining bool    `json:"isTraining"`
		Totals     *totals `json:"totals"`
	}
	eq := func(a *int, b *int) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }
	intOf := func(n int64) *int { v := int(n); return &v }
	seen := 0
	for _, state := range []string{"active", "completed", "upcoming"} {
		var list struct {
			Rows []row `json:"rows"`
		}
		portalJSON(t, f.get(v+"/campaigns?state="+state), &list)
		for _, r := range list.Rows {
			if r.State == "upcoming" {
				if r.Totals != nil {
					t.Errorf("%s: an upcoming campaign has no totals", r.Name)
				}
				continue
			}
			var detail struct {
				Stats model.PortalCampaignStats `json:"stats"`
			}
			portalJSON(t, f.get(v+"/campaigns/"+r.ID), &detail)
			s := detail.Stats
			want := totals{Sent: intOf(s.Sent)}
			if r.IsTraining {
				want.TrainingSent, want.TrainingCompleted = intOf(s.Sent), intOf(s.TrainingCompleted)
			} else {
				want.Clicked, want.Reported = intOf(s.Clicked), intOf(s.Reported)
			}
			if r.Totals == nil || !eq(r.Totals.Sent, want.Sent) || !eq(r.Totals.Clicked, want.Clicked) ||
				!eq(r.Totals.Reported, want.Reported) || !eq(r.Totals.TrainingSent, want.TrainingSent) ||
				!eq(r.Totals.TrainingCompleted, want.TrainingCompleted) {
				t.Errorf("%s: list totals %+v, page stats %+v", r.Name, r.Totals, s)
			}
			seen++
		}
	}
	for _, state := range []string{"active", "completed", "upcoming"} {
		var list struct {
			Rows []row `json:"rows"`
		}
		portalJSON(t, f.get(v+"/programs?state="+state), &list)
		for _, r := range list.Rows {
			if r.State == "upcoming" {
				if r.Totals != nil {
					t.Errorf("%s: an upcoming program has no totals", r.Name)
				}
				continue
			}
			var detail struct {
				HasPhishing bool `json:"hasPhishing"`
				HasTraining bool `json:"hasTraining"`
				Results     struct {
					Summary *model.PortalProgramSummary `json:"summary"`
				} `json:"results"`
			}
			portalJSON(t, f.get(v+"/programs/"+r.ID), &detail)
			sm := detail.Results.Summary
			if sm == nil {
				if r.Totals != nil {
					t.Errorf("%s: totals without a summary", r.Name)
				}
				continue
			}
			want := totals{}
			if detail.HasPhishing {
				want.Sent, want.Clicked, want.Reported = sm.Sent, sm.ClickedLink, sm.Reported
			}
			if detail.HasTraining {
				want.TrainingSent, want.TrainingCompleted = sm.TrainingSent, sm.TrainingCompleted
			}
			if r.Totals == nil || !eq(r.Totals.Sent, want.Sent) || !eq(r.Totals.Clicked, want.Clicked) ||
				!eq(r.Totals.Reported, want.Reported) || !eq(r.Totals.TrainingSent, want.TrainingSent) ||
				!eq(r.Totals.TrainingCompleted, want.TrainingCompleted) {
				t.Errorf("%s: list totals %+v, page summary %+v", r.Name, r.Totals, sm)
			}
			seen++
		}
	}
	if seen < 6 {
		t.Fatalf("checked %d rows, the fixture has more", seen)
	}
}

// TestPortalReadCrossOwnerAndSmallGroups checks a global recipient in a
// campaign or program of the company is never named, and that below named
// detail a group of one person shows no outcomes
func TestPortalReadCrossOwnerAndSmallGroups(t *testing.T) {
	f := newPortalReadFixture(t)
	v := ROUTE_PORTAL_V1
	mixed := f.id("ownco-campaign-mixed").String()
	program := f.id("ownco-program-mixed").String()
	want := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		rec := f.get(path)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		return rec
	}
	var list struct {
		Rows []map[string]any `json:"rows"`
	}
	for _, path := range []string{
		v + "/campaigns/" + mixed + "/recipients",
		v + "/campaigns/" + mixed + "/timeline",
		v + "/programs/" + program + "/recipients",
	} {
		rec := want(path)
		if strings.Contains(rec.Body.String(), "globalrow") {
			t.Errorf("%s names a global recipient: %s", path, rec.Body.String())
		}
		portalJSON(t, rec, &list)
		if len(list.Rows) == 0 {
			t.Errorf("%s: no rows", path)
		}
	}
	portalJSON(t, want(v+"/campaigns/"+mixed+"/recipients"), &list)
	if len(list.Rows) != 4 {
		t.Errorf("campaign people: want the 4 of the company, got %v", list.Rows)
	}
	portalJSON(t, want(v+"/programs/"+program+"/recipients"), &list)
	if len(list.Rows) != 4 {
		t.Errorf("program people: want the 4 of the company, got %v", list.Rows)
	}

	groupNames := func(path string, key string) map[string]map[string]any {
		var groups struct {
			Rows []map[string]any `json:"rows"`
		}
		portalJSON(t, want(path), &groups)
		out := map[string]map[string]any{}
		for _, r := range groups.Rows {
			out[r[key].(string)] = r
		}
		return out
	}
	campaignGroups := v + "/campaigns/" + mixed + "/groups?by=department"
	programGroups := v + "/programs/" + program + "/groups?by=department"
	// named: exact groups
	if g := groupNames(campaignGroups, "group"); g["Solo"] == nil || g["Solo"]["reported"] == nil {
		t.Fatalf("named campaign groups: %v", g)
	}
	if g := groupNames(programGroups, "name"); g["Finance"] == nil || g["Sales"] == nil {
		t.Fatalf("named program groups: %v", g)
	}
	// grouped: small groups merged
	f.policy(map[string]any{"results_detail": "grouped"})
	if g := groupNames(campaignGroups, "group"); g["Solo"] != nil || len(g) == 0 {
		t.Fatalf("grouped campaign groups show a group of one: %v", g)
	}
	if g := groupNames(programGroups, "name"); g["Finance"] != nil || g["Sales"] != nil || len(g) == 0 {
		t.Fatalf("grouped program groups show a small group: %v", g)
	}
}

// TestPortalReadReportData checks the data both portal report PDFs are
// rendered from at each detail level: never a template, domain, sender,
// subject, screenshot, recipient group name or global recipient, a row per
// person only at named and small groups merged below named
func TestPortalReadReportData(t *testing.T) {
	f := newPortalReadFixture(t)
	ctx := context.Background()
	mixed := f.id("ownco-campaign-mixed")
	program := f.id("ownco-program-mixed")
	never := append([]string{"globalrow", "otherco"}, portalMarkers...)
	for _, detail := range []string{"aggregate", "grouped", "named"} {
		ps := &model.PortalSession{CompanyID: f.c1, User: &model.User{}, Policy: &model.ResolvedPortalPolicy{
			ResultsDetail: detail, ViewPrograms: true, DownloadReports: true,
		}}
		rd, err := f.svc.CampaignReportData(ctx, ps, mixed)
		if err != nil {
			t.Fatalf("%s campaign report: %v", detail, err)
		}
		body, _ := json.Marshal(rd)
		for _, m := range never {
			if strings.Contains(string(body), m) {
				t.Errorf("%s campaign report holds %s: %s", detail, m, body)
			}
		}
		if len(rd.Templates) != 0 || rd.Domain != "" || rd.EmailFrom != "" || rd.EmailSubject != "" ||
			rd.EmailScreenshot != "" || rd.LandingPageScreenshot != "" || len(rd.TemplateScreenshots) != 0 {
			t.Errorf("%s campaign report holds template details: %s", detail, body)
		}
		if rd.TotalTargets != 5 {
			t.Errorf("%s campaign report counts %d, want every recipient", detail, rd.TotalTargets)
		}
		switch detail {
		case "named":
			if len(rd.Recipients) != 4 || !strings.Contains(string(body), "Solo") {
				t.Errorf("named campaign report: %s", body)
			}
		case "grouped":
			if len(rd.Recipients) != 0 || len(rd.DepartmentGroups) == 0 || strings.Contains(string(body), "Solo") {
				t.Errorf("grouped campaign report: %s", body)
			}
		default:
			if len(rd.Recipients) != 0 || len(rd.DepartmentGroups) != 0 || len(rd.PositionGroups) != 0 || len(rd.Groups) != 0 {
				t.Errorf("aggregate campaign report: %s", body)
			}
		}
		anonymized, err := f.svc.CampaignReportData(ctx, ps, f.id("ownco-campaign-anonymized"))
		if err != nil || len(anonymized.Recipients) != 0 {
			t.Errorf("%s anonymized campaign report: %v %v", detail, err, anonymized)
		}

		d, err := f.svc.ProgramReportData(ctx, ps, program)
		if err != nil {
			t.Fatalf("%s program report: %v", detail, err)
		}
		body, _ = json.Marshal(d)
		for _, m := range never {
			if strings.Contains(string(body), m) {
				t.Errorf("%s program report holds %s: %s", detail, m, body)
			}
		}
		if len(d.Templates) != 0 || d.TemplatesTotal != 0 {
			t.Errorf("%s program report holds results by template: %s", detail, body)
		}
		// the portal program page leaves out repeat offenders, so does its PDF
		if d.HasRepeatOffenders || strings.Contains(string(body), "Repeat offenders") {
			t.Errorf("%s program report holds repeat offenders: %s", detail, body)
		}
	}
}

// TestPortalReadReportBusy checks a company makes one report PDF at a time
func TestPortalReadReportBusy(t *testing.T) {
	f := newPortalReadFixture(t)
	v := ROUTE_PORTAL_V1
	paths := []string{
		v + "/campaigns/" + f.id("ownco-campaign-done").String() + "/report.pdf",
		v + "/programs/" + f.id("ownco-program").String() + "/report.pdf",
	}
	release, ok := f.svc.AcquireReportSlot(f.c1)
	if !ok {
		t.Fatal("slot taken")
	}
	for _, path := range paths {
		if rec := f.get(path); rec.Code != http.StatusTooManyRequests {
			t.Errorf("%s while busy: want 429, got %d %s", path, rec.Code, rec.Body.String())
		}
	}
	// another company is not held up
	other, ok := f.svc.AcquireReportSlot(f.c2)
	if !ok {
		t.Fatal("the slot of another company is taken")
	}
	other()
	release()
	for _, path := range paths {
		// no browser in a test, the render fails after every check
		if rec := f.get(path); rec.Code == http.StatusTooManyRequests || rec.Code == http.StatusOK {
			t.Errorf("%s after release: got %d %s", path, rec.Code, rec.Body.String())
		}
	}
	if _, ok := f.svc.AcquireReportSlot(f.c1); !ok {
		t.Fatal("a finished report keeps the slot")
	}
}

// TestPortalReadStartLaterToday checks a campaign and a program that start
// later today are upcoming and not active. sqlite stores their start in a
// layout that compares as text before a time of the same day.
func TestPortalReadStartLaterToday(t *testing.T) {
	f := newPortalReadFixture(t)
	v := ROUTE_PORTAL_V1
	c1 := f.c1
	soon := f.at(10 * time.Minute)
	campaign := f.campaign("ownco-campaign-soon", &c1, f.id("ownco-template"), database.Campaign{SendStartAt: soon}, nil)
	program := f.program("ownco-program-soon", &c1, f.id("ownco-template"), database.Program{StartAt: soon}, nil)
	for _, list := range []string{"/campaigns", "/programs"} {
		upcoming := f.get(v + list + "?state=upcoming").Body.String()
		active := f.get(v + list + "?state=active").Body.String()
		if !strings.Contains(upcoming, "-soon") || strings.Contains(active, "-soon") {
			t.Errorf("%s: upcoming %s active %s", list, upcoming, active)
		}
	}
	f.policy(map[string]any{"show_upcoming": false})
	if body := f.get(v + "/dashboard").Body.String(); strings.Contains(body, "-soon") {
		t.Errorf("dashboard lists a later start without show_upcoming: %s", body)
	}
	for _, path := range []string{v + "/campaigns/" + campaign.String(), v + "/programs/" + program.String()} {
		if rec := f.get(path); rec.Code != http.StatusNotFound {
			t.Errorf("%s without show_upcoming: %d", path, rec.Code)
		}
	}
}

// TestPortalReadGroupSizes checks the member counts of the group list and
// the group page are the counts the admin shows: a static group leaves out
// a member disabled by SCIM, a dynamic group counts by its filter, and an
// empty static group is 0
func TestPortalReadGroupSizes(t *testing.T) {
	f := newPortalReadFixture(t)
	c1 := f.c1
	static := f.id("ownco-group")
	disabled := f.recipient("ownco-disabled", &c1, "Finance")
	if err := f.db.Model(&database.Recipient{}).Where("id = ?", disabled.String()).
		Update("scim_soft_deleted_at", f.now).Error; err != nil {
		t.Fatal(err)
	}
	f.create(&database.RecipientGroupRecipient{RecipientID: &disabled, RecipientGroupID: &static})
	dynamic, empty := uuid.New(), uuid.New()
	f.create(&database.RecipientGroup{ID: &dynamic, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "ownco-dynamic",
		IsDynamic: true, FilterField: "department", FilterValue: "Finance", CompanyID: &c1})
	f.create(&database.RecipientGroup{ID: &empty, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "ownco-empty", CompanyID: &c1})

	groups := &repository.RecipientGroup{DB: f.db}
	want := map[uuid.UUID]int64{}
	for _, id := range []uuid.UUID{static, dynamic, empty} {
		id := id
		n, err := groups.GetRecipientCount(f.ctx, &id)
		if err != nil {
			t.Fatal(err)
		}
		want[id] = n
	}
	if want[static] != 4 || want[dynamic] != 2 || want[empty] != 0 {
		t.Fatalf("admin counts changed: %v", want)
	}
	var list model.Result[model.PortalGroup]
	portalJSON(t, f.get(ROUTE_PORTAL_V1+"/groups"), &list)
	if len(list.Rows) != len(want) {
		t.Fatalf("want %d groups, got %d", len(want), len(list.Rows))
	}
	for _, g := range list.Rows {
		if g.RecipientCount != want[g.ID] {
			t.Errorf("list %s: want %d, got %d", g.Name, want[g.ID], g.RecipientCount)
		}
		var one model.PortalGroup
		portalJSON(t, f.get(ROUTE_PORTAL_V1+"/groups/"+g.ID.String()), &one)
		if one.RecipientCount != want[g.ID] {
			t.Errorf("page %s: want %d, got %d", g.Name, want[g.ID], one.RecipientCount)
		}
	}
}

// portalPerfRun is one timed portal or admin read of the performance test
type portalPerfRun struct {
	name    string
	path    string
	portal  bool
	call    func() error
	median  time.Duration
	slowest time.Duration
	queries int64
}

// portalPerfData are the ids the performance test reads
type portalPerfData struct {
	recipients []uuid.UUID
	groups     []uuid.UUID
	campaigns  map[string]uuid.UUID
	programs   []uuid.UUID
	companies  []*uuid.UUID
	domains    []*uuid.UUID
}

// portalPerfInsert writes rows in batches small enough for the bind
// parameter limit of both engines
func portalPerfInsert[T any](t *testing.T, db *gorm.DB, rows []T) {
	t.Helper()
	if len(rows) == 0 {
		return
	}
	if err := db.CreateInBatches(rows, 400).Error; err != nil {
		t.Fatalf("insert %T: %v", rows[0], err)
	}
}

// seedPortalPerf stores for c1 a company of 30,000 recipients, 23 groups,
// 200 campaigns in every state with about 600,000 events and three running
// programs, plus 300 other companies with a policy and a portal domain
func seedPortalPerf(f *portalReadFixture) *portalPerfData {
	t := f.t
	c1 := f.c1
	template := f.id("ownco-template")
	rnd := rand.New(rand.NewSource(1))
	out := &portalPerfData{campaigns: map[string]uuid.UUID{}}
	departments := []string{"Finance", "Sales", "IT", "HR", "Legal", "Support", "Marketing", "Operations",
		"Research", "Logistics", "Facilities", "Security", "Procurement", "Quality", "Training", "Board",
		"Treasury", "Audit", "Product", "Design"}
	positions := []string{"Clerk", "Manager", "Director", "Engineer", "Analyst", "Assistant", "Lead", "Officer", "Intern", "Specialist"}
	const people = 30000
	ev := func(name string) *uuid.UUID { return cache.EventIDByName[name] }

	err := f.db.Transaction(func(tx *gorm.DB) error {
		recipients := make([]database.Recipient, 0, people)
		for i := 0; i < people; i++ {
			id := uuid.New()
			email := fmt.Sprintf("person%05d@perf.test", i)
			at := f.now.Add(-time.Duration(people-i) * time.Minute)
			recipients = append(recipients, database.Recipient{ID: &id, CreatedAt: &at, UpdatedAt: &at, Email: &email,
				FirstName: fmt.Sprintf("First%05d", (i*7919)%people), LastName: fmt.Sprintf("Last%05d", (i*104729)%people),
				Department: departments[i%len(departments)], Position: positions[i%len(positions)],
				City: "City" + strconv.Itoa(i%50), Country: "DK", CompanyID: &c1})
			out.recipients = append(out.recipients, id)
		}
		portalPerfInsert(t, tx, recipients)

		groups := []database.RecipientGroup{}
		members := []database.RecipientGroupRecipient{}
		for g := 0; g < 21; g++ {
			id := uuid.New()
			groups = append(groups, database.RecipientGroup{ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now,
				Name: fmt.Sprintf("perf-group-%02d", g), CompanyID: &c1})
			out.groups = append(out.groups, id)
			// group 0 holds everyone, the others 1,500 each
			from, to := 0, people
			if g > 0 {
				from, to = (g-1)*1500, g*1500
			}
			for i := from; i < to; i++ {
				gid, rid := id, out.recipients[i]
				members = append(members, database.RecipientGroupRecipient{RecipientGroupID: &gid, RecipientID: &rid})
			}
		}
		for g, dep := range []string{"Finance", "Sales"} {
			id := uuid.New()
			groups = append(groups, database.RecipientGroup{ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now,
				Name: fmt.Sprintf("perf-dynamic-%02d", g), IsDynamic: true, FilterField: "department", FilterValue: dep, CompanyID: &c1})
		}
		portalPerfInsert(t, tx, groups)
		portalPerfInsert(t, tx, members)

		// sends and events of one campaign; anonymized campaigns hold
		// pseudonyms, upcoming ones have no sends yet
		sends := func(campaignID uuid.UUID, start time.Time, picked []int, sent, anonymized, training bool) {
			crs := make([]database.CampaignRecipient, 0, len(picked))
			events := []database.CampaignEvent{}
			for _, i := range picked {
				rid := out.recipients[i]
				crID := uuid.New()
				cid := campaignID
				code := crID.String()
				cr := database.CampaignRecipient{ID: &crID, CreatedAt: &start, UpdatedAt: &start, CampaignID: &cid,
					CampaignTemplateID: &template, LureCode: &code, Department: departments[i%len(departments)],
					Position: positions[i%len(positions)]}
				var who *uuid.UUID
				if anonymized {
					pseudo := uuid.New()
					cr.AnonymizedID, who = &pseudo, &pseudo
				} else {
					cr.RecipientID, who = &rid, &rid
				}
				if sent {
					at := start.Add(time.Duration(rnd.Intn(3600)) * time.Second)
					cr.SentAt = &at
				}
				crs = append(crs, cr)
				if !sent {
					continue
				}
				add := func(name string, after time.Duration) {
					id := uuid.New()
					at := cr.SentAt.Add(after)
					e := database.CampaignEvent{ID: &id, CreatedAt: &at, UpdatedAt: &at, CampaignID: &cid,
						EventID: ev(name), CompanyID: &c1, IPAddress: "192.0.2.10", UserAgent: "PerfAgent/1"}
					if anonymized {
						e.AnonymizedID = who
					} else {
						e.RecipientID = who
					}
					events = append(events, e)
				}
				add(data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_SENT, 0)
				if rnd.Intn(10) < 6 {
					for n := 1 + rnd.Intn(3); n > 0; n-- {
						add(data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ, time.Duration(rnd.Intn(86400))*time.Second)
					}
				}
				if rnd.Intn(100) < 15 {
					add(data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED, time.Duration(rnd.Intn(86400))*time.Second)
					if training {
						add(data.EVENT_CAMPAIGN_RECIPIENT_TRAINING_STARTED, time.Hour)
						if rnd.Intn(2) == 0 {
							add(data.EVENT_CAMPAIGN_RECIPIENT_TRAINING_COMPLETED, 2*time.Hour)
						}
					} else if rnd.Intn(3) == 0 {
						add(data.EVENT_CAMPAIGN_RECIPIENT_SUBMITTED_DATA, time.Duration(rnd.Intn(86400))*time.Second)
					}
				}
				if rnd.Intn(10) == 0 {
					add(data.EVENT_CAMPAIGN_RECIPIENT_REPORTED, time.Duration(rnd.Intn(86400))*time.Second)
				}
			}
			portalPerfInsert(t, tx, crs)
			portalPerfInsert(t, tx, events)
		}
		// people of campaign k: a window of the recipients, the first person
		// is in every campaign so one history holds about 200 sends
		pick := func(k, size int) []int {
			if size >= people {
				all := make([]int, people)
				for i := range all {
					all[i] = i
				}
				return all
			}
			start := (k * 7333) % people
			picked := []int{0}
			for n := 0; n < size; n++ {
				i := (start + n) % people
				if i != 0 {
					picked = append(picked, i)
				}
			}
			return picked
		}

		campaigns := []database.Campaign{}
		stats := []database.CampaignStats{}
		type plan struct {
			id                   uuid.UUID
			start                time.Time
			picked               []int
			sent, anon, training bool
		}
		plans := []plan{}
		for k := 0; k < 200; k++ {
			id := uuid.New()
			size := 200 + (k*997)%2000
			if k == 0 {
				size = people
			}
			start := f.now.Add(-time.Duration(700-3*k) * 24 * time.Hour)
			row := database.Campaign{ID: &id, CreatedAt: &start, UpdatedAt: &start, Name: fmt.Sprintf("perf-campaign-%03d", k),
				CompanyID: &c1, CampaignTemplateID: &template, SendStartAt: &start}
			end := start.Add(24 * time.Hour)
			row.SendEndAt = &end
			kind := "completed"
			switch {
			case k >= 1 && k <= 20:
				kind = "active"
				s := f.now.Add(-time.Duration(k) * time.Hour)
				e := f.now.Add(time.Duration(k) * 24 * time.Hour)
				row.SendStartAt, row.SendEndAt, start = &s, &e, s
			case k >= 21 && k <= 35:
				kind = "upcoming"
				s := f.now.Add(time.Duration(k) * 24 * time.Hour)
				e := s.Add(24 * time.Hour)
				row.SendStartAt, row.SendEndAt, start = &s, &e, s
			case k >= 36 && k <= 40:
				kind = "anonymous"
				row.IsAnonymous = true
			case k >= 41 && k <= 45:
				kind = "anonymized"
			case k >= 46 && k <= 55:
				kind = "training"
				row.IsTraining = true
			}
			if kind != "active" && kind != "upcoming" {
				closed := start.Add(14 * 24 * time.Hour)
				row.ClosedAt = &closed
				if kind == "anonymized" {
					a := closed.Add(time.Hour)
					row.AnonymizedAt = &a
				}
			}
			campaigns = append(campaigns, row)
			if _, ok := out.campaigns[kind]; !ok {
				out.campaigns[kind] = id
			}
			p := plan{id: id, start: start, picked: pick(k, size), sent: kind != "upcoming", anon: kind == "anonymized", training: row.IsTraining}
			plans = append(plans, p)
			if row.ClosedAt != nil {
				sid := uuid.New()
				n := len(p.picked)
				stats = append(stats, database.CampaignStats{ID: &sid, CreatedAt: row.ClosedAt, UpdatedAt: row.ClosedAt,
					CampaignID: &id, CampaignName: row.Name, CompanyID: &c1, CampaignStartDate: row.SendStartAt,
					CampaignClosedAt: row.ClosedAt, TotalRecipients: n, EmailsSent: n, TrackingPixelLoaded: n * 6 / 10,
					WebsiteVisits: n * 15 / 100, DataSubmissions: n / 20, Reported: n / 10, IsTraining: row.IsTraining})
			}
		}
		out.campaigns["big"] = plans[0].id
		portalPerfInsert(t, tx, campaigns)
		portalPerfInsert(t, tx, stats)
		for _, p := range plans {
			sends(p.id, p.start, p.picked, p.sent, p.anon, p.training)
		}

		// programs: one of 10,000 people with three sent rounds, two of 2,000
		for n, size := range []int{10000, 2000, 2000} {
			id := uuid.New()
			start := f.now.Add(-90 * 24 * time.Hour)
			program := database.Program{ID: &id, CreatedAt: &start, UpdatedAt: &start, Name: fmt.Sprintf("perf-program-%d", n),
				CompanyID: &c1, StartAt: &start, StartedAt: &start, LoopMode: "complete", OrderMode: "sequential", TimeZone: "UTC"}
			portalPerfInsert(t, tx, []database.Program{program})
			out.programs = append(out.programs, id)
			picked := pick(5000+n, size)
			rounds := 1
			if n == 0 {
				rounds = 3
			}
			for r := 0; r < rounds; r++ {
				stepID, hidden, linkID := uuid.New(), uuid.New(), uuid.New()
				sendAt := start.Add(time.Duration(r*30) * 24 * time.Hour)
				pid := id
				portalPerfInsert(t, tx, []database.ProgramStep{{ID: &stepID, CreatedAt: &start, UpdatedAt: &start, ProgramID: &pid,
					CampaignTemplateID: &template, Position: r + 1}})
				portalPerfInsert(t, tx, []database.Campaign{{ID: &hidden, CreatedAt: &sendAt, UpdatedAt: &sendAt,
					Name: fmt.Sprintf("perf-program-%d-round-%d", n, r), CompanyID: &c1, CampaignTemplateID: &template,
					SendStartAt: &sendAt, ProgramID: &pid}})
				portalPerfInsert(t, tx, []database.ProgramCampaign{{ID: &linkID, CreatedAt: &sendAt, ProgramID: &pid,
					ProgramStepID: &stepID, CampaignID: &hidden}})
				sends(hidden, sendAt, picked, true, false, false)
			}
			enrollments := make([]database.ProgramEnrollment, 0, len(picked))
			for _, i := range picked {
				eid, rid, pid := uuid.New(), out.recipients[i], id
				next := f.now.Add(time.Duration(1+i%20) * 24 * time.Hour)
				enrollments = append(enrollments, database.ProgramEnrollment{ID: &eid, CreatedAt: &start, UpdatedAt: &start,
					ProgramID: &pid, RecipientID: &rid, Status: "active", Position: rounds, RoundStartAt: &start, NextDueAt: &next})
			}
			portalPerfInsert(t, tx, enrollments)
		}

		// other companies for the admin lists, each with a portal domain
		companies := []database.Company{}
		domains := []database.Domain{}
		policies := []database.CompanyPortalPolicy{}
		for n := 0; n < 300; n++ {
			cid, did, pid := uuid.New(), uuid.New(), uuid.New()
			enabled := n%2 == 0
			companies = append(companies, database.Company{ID: cid, CreatedAt: &f.now, UpdatedAt: &f.now,
				Name: fmt.Sprintf("perf-company-%03d", n), AssetsKey: "perf" + strconv.Itoa(n)})
			domains = append(domains, database.Domain{ID: did, CreatedAt: &f.now, UpdatedAt: &f.now,
				Name: fmt.Sprintf("portal.perf%03d.test", n), Type: "portal"})
			policies = append(policies, database.CompanyPortalPolicy{ID: &pid, CreatedAt: &f.now, UpdatedAt: &f.now,
				CompanyID: &cid, Enabled: &enabled, DomainID: &did})
			out.companies = append(out.companies, &cid)
			out.domains = append(out.domains, &did)
		}
		portalPerfInsert(t, tx, companies)
		portalPerfInsert(t, tx, domains)
		portalPerfInsert(t, tx, policies)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// portalPerfMigrate runs the extra migration of the tables the portal reads,
// so the test has the indexes of an install and not only those of the
// gorm tags
func portalPerfMigrate(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, table := range []any{
		&database.Recipient{}, &database.RecipientGroup{}, &database.RecipientGroupRecipient{},
		&database.Campaign{}, &database.CampaignRecipient{}, &database.CampaignEvent{},
		&database.CampaignTemplate{}, &database.Program{}, &database.ProgramEnrollment{},
		&database.CompanyPortalPolicy{}, &database.PortalBranding{},
	} {
		if m, ok := table.(database.Migrater); ok {
			if err := m.Migrate(db); err != nil {
				t.Fatalf("migrate %T: %v", table, err)
			}
		}
	}
}

// TestPortalReadPerformance times every read the portal API makes and the
// admin reads of the portal on a company with 30,000 recipients, 200
// campaigns and about 600,000 events. It only runs with PC_PERF=1; the
// times and the statements of each call are logged, calls slower than
// 300 ms are marked SLOW.
func TestPortalReadPerformance(t *testing.T) {
	if os.Getenv("PC_PERF") != "1" {
		t.Skip("set PC_PERF=1 to run")
	}
	f := newPortalReadFixture(t)
	portalPerfMigrate(t, f.db)
	seedStart := time.Now()
	d := seedPortalPerf(f)
	if testdb.IsPostgres() {
		if err := f.db.Exec("ANALYZE").Error; err != nil {
			t.Fatal(err)
		}
	}
	var counts struct{ events, sends int64 }
	f.db.Model(&database.CampaignEvent{}).Count(&counts.events)
	f.db.Model(&database.CampaignRecipient{}).Count(&counts.sends)
	t.Logf("seeded in %s: %d sends, %d events", time.Since(seedStart).Round(time.Second), counts.sends, counts.events)

	var queries atomic.Int64
	count := func(*gorm.DB) { queries.Add(1) }
	cb := f.db.Callback()
	_ = cb.Query().After("gorm:query").Register("perf:count", count)
	_ = cb.Row().After("gorm:row").Register("perf:count", count)
	_ = cb.Raw().After("gorm:raw").Register("perf:count", count)

	v := ROUTE_PORTAL_V1
	big, active := d.campaigns["big"].String(), d.campaigns["active"].String()
	anon, training := d.campaigns["anonymous"].String(), d.campaigns["training"].String()
	program, busy, group := d.programs[0].String(), d.recipients[0].String(), d.groups[0].String()
	paths := []string{
		v + "/dashboard",
		v + "/campaigns?state=completed",
		v + "/campaigns?state=completed&offset=100&limit=25",
		v + "/campaigns?state=active&sortBy=name&sortOrder=desc",
		v + "/campaigns?state=upcoming",
		v + "/campaigns?state=completed&search=perf-campaign-1",
		v + "/campaigns/" + big,
		v + "/campaigns/" + active,
		v + "/campaigns/" + anon,
		v + "/campaigns/" + big + "/groups?by=department",
		v + "/campaigns/" + big + "/groups?by=position",
		v + "/campaigns/" + big + "/groups?by=language",
		v + "/campaigns/" + anon + "/groups?by=department",
		v + "/campaigns/" + big + "/recipients?limit=25",
		v + "/campaigns/" + big + "/recipients?limit=25&sortBy=name",
		v + "/campaigns/" + big + "/recipients?limit=25&sortBy=department&sortOrder=desc&offset=20000",
		v + "/campaigns/" + big + "/recipients?limit=25&search=First0123",
		v + "/campaigns/" + training + "/recipients?limit=25",
		v + "/campaigns/" + big + "/timeline?limit=25",
		v + "/campaigns/" + big + "/timeline?limit=25&offset=50000",
		v + "/campaigns/" + active + "/timeline?limit=25",
		v + "/programs?state=active",
		v + "/programs/" + program,
		v + "/programs/" + program + "/timeline",
		v + "/programs/" + program + "/groups?by=department",
		v + "/programs/" + program + "/groups?by=language",
		v + "/programs/" + program + "/recipients?limit=25",
		v + "/programs/" + program + "/recipients?limit=25&sortBy=status&search=Last",
		v + "/programs/" + program + "/recipients/" + busy + "/schedule",
		v + "/recipients?limit=25",
		v + "/recipients?limit=25&sortBy=department",
		v + "/recipients?limit=25&sortBy=last_name&sortOrder=desc&offset=29000",
		v + "/recipients?limit=25&search=person2999",
		v + "/recipients/" + busy,
		v + "/recipients/" + busy + "/history?limit=25",
		v + "/recipients/" + busy + "/history?limit=25&offset=175",
		v + "/groups?limit=25",
		v + "/groups/" + group,
		v + "/groups/" + group + "/recipients?limit=25&sortBy=email&offset=15000",
	}
	runs := []*portalPerfRun{}
	for _, p := range paths {
		p := p
		runs = append(runs, &portalPerfRun{name: "portal", path: p, portal: true, call: func() error {
			rec := f.call(http.MethodGet, p)
			if rec.Code != http.StatusOK {
				return fmt.Errorf("status %d: %.200s", rec.Code, rec.Body.String())
			}
			return nil
		}})
	}

	log := zap.NewNop().Sugar()
	common := service.Common{Logger: log, AuditLogger: log}
	policies := &repository.CompanyPortalPolicy{DB: f.db}
	admin := &model.Session{IP: "198.51.100.1", User: &model.User{
		ID: nullable.NewNullableWithValue(uuid.New()), Role: &model.Role{Name: data.RoleSuperAdministrator}}}
	companies := &service.Company{Common: common, CompanyRepository: &repository.Company{DB: f.db}, PortalPolicyRepository: policies}
	domains := &service.Domain{Common: common, DomainRepository: &repository.Domain{DB: f.db}, PortalPolicyRepository: policies}
	resolver := &service.PortalPolicy{Common: common, PortalPolicyRepository: policies,
		CompanyRepository: &repository.Company{DB: f.db}, DomainRepository: &repository.Domain{DB: f.db}}
	page := &vo.QueryArgs{Limit: 50, OrderBy: "name"}
	runs = append(runs,
		&portalPerfRun{name: "admin", path: "company list (portalState), 50 of 302", call: func() error {
			_, err := companies.GetAll(f.ctx, admin, page)
			return err
		}},
		&portalPerfRun{name: "admin", path: "domain overview (portal company), 50", call: func() error {
			_, err := domains.GetAllOverview(nil, f.ctx, admin, page)
			return err
		}},
		&portalPerfRun{name: "admin", path: "login host companies, 300 domains", call: func() error {
			_, err := policies.GetLoginHostCompanies(f.ctx, d.domains)
			return err
		}},
		&portalPerfRun{name: "admin", path: "policy resolve", call: func() error {
			_, err := resolver.Resolve(f.ctx, d.companies[7])
			return err
		}},
	)

	const rounds = 5
	for _, r := range runs {
		times := make([]time.Duration, 0, rounds)
		for i := 0; i < rounds; i++ {
			// the call that moves the session to a new address is not timed
			if r.portal && f.calls%50 == 0 {
				f.get(v + ROUTE_PORTAL_SESSION)
			}
			before := queries.Load()
			start := time.Now()
			if err := r.call(); err != nil {
				t.Errorf("%s: %v", r.path, err)
				break
			}
			times = append(times, time.Since(start))
			r.queries = queries.Load() - before
		}
		if len(times) == 0 {
			continue
		}
		sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
		r.median, r.slowest = times[len(times)/2], times[len(times)-1]
	}
	engine := "sqlite"
	if testdb.IsPostgres() {
		engine = "postgres"
	}
	for _, r := range runs {
		mark := ""
		if r.median > 300*time.Millisecond {
			mark = " SLOW"
		}
		t.Logf("%s %-6s median %8s max %8s queries %3d  %s%s", engine, r.name,
			r.median.Round(100*time.Microsecond), r.slowest.Round(100*time.Microsecond), r.queries,
			strings.TrimPrefix(r.path, v), mark)
	}
}

// sharedHost makes clients.test the shared login host, puts the companies
// on it and reloads the dispatch
func (f *portalAppFixture) sharedHost(companies ...uuid.UUID) {
	f.t.Helper()
	domainID := uuid.New()
	f.create(&database.Domain{ID: domainID, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "clients.test", Type: "portal"})
	id := uuid.New()
	f.create(&database.CompanyPortalPolicy{ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now, SharedDomainID: &domainID})
	for _, c := range companies {
		f.useSharedHost(c)
	}
	if err := f.dispatch.Reload(f.ctx); err != nil {
		f.t.Fatal(err)
	}
}

// useSharedHost moves a company with a policy row to the shared host, or
// gives a new company an enabled row on it
func (f *portalAppFixture) useSharedHost(companyID uuid.UUID) {
	f.t.Helper()
	res := f.db.Model(&database.CompanyPortalPolicy{}).Where("company_id = ?", companyID.String()).
		Updates(map[string]any{"domain_id": nil, "use_shared_host": true})
	if res.Error != nil {
		f.t.Fatal(res.Error)
	}
	if res.RowsAffected == 0 {
		id := uuid.New()
		on := true
		f.create(&database.CompanyPortalPolicy{ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now, CompanyID: &companyID, Enabled: &on, UseSharedHost: &on})
	}
}

// TestPortalSharedHostRoutes checks the shared login host over HTTP: it
// takes only admins of companies on it, an own host never takes them, the
// session answers for the user's company, branding is global before sign
// in and the company's after, and a company that leaves loses access
func TestPortalSharedHostRoutes(t *testing.T) {
	f := newPortalAppFixture(t)
	c3 := uuid.New()
	f.create(&database.Company{ID: c3, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "c3", AssetsKey: "k3"})
	f.sharedHost(c3)
	f.user("alice", data.RoleCompanyUser, &f.c1)
	f.user("sam", data.RoleCompanyUser, &c3)
	shared := "clients.test"
	if rec := f.do(portalRequest{host: shared, path: "/login/", plain: true}); rec.Code == http.StatusTeapot {
		t.Fatal("the shared host must reach the portal")
	}
	for _, tc := range []struct{ user, host string }{{"alice", shared}, {"sam", "portal.c1.test"}} {
		rec := f.do(portalRequest{method: http.MethodPost, host: tc.host, path: "/api/portal/v1/login",
			body: map[string]string{"username": tc.user, "password": portalTestPassword}})
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Invalid credentials") {
			t.Errorf("%s on %s: %d %s", tc.user, tc.host, rec.Code, rec.Body.String())
		}
	}

	admin := &model.Session{IP: "127.0.0.1", User: &model.User{
		ID:   nullable.NewNullableWithValue(uuid.New()),
		Role: &model.Role{ID: uuid.New(), Name: data.RoleSuperAdministrator},
	}}
	slot := data.BrandingSlotLoginLogo
	imagePath := "/api/portal/v1/branding/image/" + slot
	ownImage, globalImage := portalTestPNG(t, 13), portalTestPNG(t, 14)
	if err := f.branding.SetPortalImage(f.ctx, admin, &c3, slot, ownImage); err != nil {
		t.Fatal(err)
	}
	if err := f.branding.SetPortalImage(f.ctx, admin, nil, slot, globalImage); err != nil {
		t.Fatal(err)
	}
	if _, err := f.branding.SetPortalText(f.ctx, admin, nil, strPtr("All clients"), nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.branding.SetPortalText(f.ctx, admin, &c3, strPtr("C3 portal"), nil, nil); err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Data map[string]any `json:"data"`
	}
	brandingTitle := func(cookie *http.Cookie, header map[string]string) string {
		t.Helper()
		rec := f.do(portalRequest{host: shared, path: "/api/portal/v1/branding?companyID=" + c3.String(), cookie: cookie, header: header})
		portalJSONOf(t, rec, &answer)
		if answer.Data["sharedHost"] != true {
			t.Fatalf("the shared host must say so: %s", rec.Body.String())
		}
		title, _ := answer.Data["title"].(string)
		return title
	}
	image := func(cookie *http.Cookie) []byte {
		t.Helper()
		rec := f.do(portalRequest{host: shared, path: imagePath, plain: true, cookie: cookie})
		if rec.Code != http.StatusOK {
			t.Fatalf("image: %d", rec.Code)
		}
		return rec.Body.Bytes()
	}
	// anonymous, whatever the request names, is global
	if got := brandingTitle(nil, map[string]string{"X-Company-ID": c3.String()}); got != "All clients" {
		t.Fatalf("anonymous shared branding: %q", got)
	}
	if sso, _ := answer.Data["sso"].(map[string]any); sso["discover"] != true {
		t.Fatalf("anonymous shared branding must ask for the email first: %v", answer.Data["sso"])
	}
	if !bytes.Equal(image(nil), globalImage) {
		t.Fatal("anonymous shared image must be global")
	}
	garbage := &http.Cookie{Name: service.PortalCookieName, Value: "garbage"}
	if got := brandingTitle(garbage, nil); got != "All clients" || !bytes.Equal(image(garbage), globalImage) {
		t.Fatalf("an unknown cookie must get the global branding: %q", got)
	}
	// after the password the login step names the company, so the renew and
	// authenticator steps show its branding
	rec := f.do(portalRequest{method: http.MethodPost, host: shared, path: "/api/portal/v1/login",
		body: map[string]string{"username": "sam", "password": portalTestPassword}})
	pending := portalCookieOf(t, rec)
	if got := brandingTitle(pending, nil); got != "C3 portal" || !bytes.Equal(image(pending), ownImage) {
		t.Fatalf("login step branding: %q", got)
	}
	// a wrong password gives no step and the global branding
	rec = f.do(portalRequest{method: http.MethodPost, host: shared, path: "/api/portal/v1/login",
		body: map[string]string{"username": "sam", "password": "wrong-password-12345"}})
	if rec.Code != http.StatusBadRequest || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("wrong password: %d %v", rec.Code, rec.Result().Cookies())
	}

	full := f.signIn("sam", shared, 0)
	rec = f.do(portalRequest{host: shared, path: "/api/portal/v1/session", cookie: full})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"company":{"name":"c3"}`) {
		t.Fatalf("shared session: %d %s", rec.Code, rec.Body.String())
	}
	if got := brandingTitle(full, nil); got != "C3 portal" {
		t.Fatalf("signed in shared branding: %q", got)
	}
	if sso, _ := answer.Data["sso"].(map[string]any); sso["discover"] != false {
		t.Fatalf("signed in shared branding has no discover: %v", answer.Data["sso"])
	}
	if !bytes.Equal(image(full), ownImage) {
		t.Fatal("signed in shared image must be the company image")
	}
	// the company leaves the shared host: no session, global branding
	own := uuid.New()
	f.create(&database.Domain{ID: own, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "portal.c3.test", Type: "portal"})
	if err := f.db.Model(&database.CompanyPortalPolicy{}).Where("company_id = ?", c3.String()).
		Updates(map[string]any{"domain_id": own.String(), "use_shared_host": false}).Error; err != nil {
		t.Fatal(err)
	}
	if rec := f.do(portalRequest{host: shared, path: "/api/portal/v1/session", cookie: full}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("session of a company that left: %d", rec.Code)
	}
	if got := brandingTitle(full, nil); got != "All clients" {
		t.Fatalf("branding of a company that left: %q", got)
	}
	// without a shared host the name is no portal host
	if err := f.db.Model(&database.CompanyPortalPolicy{}).Where("company_id IS NULL").Update("shared_domain_id", nil).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.dispatch.Reload(f.ctx); err != nil {
		t.Fatal(err)
	}
	if rec := f.do(portalRequest{host: shared, path: "/login/", plain: true}); rec.Code != http.StatusTeapot {
		t.Fatalf("a removed shared host must not reach the portal: %d", rec.Code)
	}
}

// TestPortalSharedHostDispatchConflict checks a name that is both the
// shared host and an own host serves neither
func TestPortalSharedHostDispatchConflict(t *testing.T) {
	f := newPortalAppFixture(t)
	var row database.Domain
	if err := f.db.Where("name = ?", "portal.c1.test").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	f.create(&database.CompanyPortalPolicy{ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now, SharedDomainID: &row.ID})
	if err := f.dispatch.Reload(f.ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.dispatch.lookup("portal.c1.test"); ok {
		t.Fatal("a host that is both must not be served")
	}
	if h, ok := f.dispatch.lookup("portal.c2.test"); !ok || h.CompanyID != f.c2 {
		t.Fatal("other hosts stay")
	}
}

// TestPortalSharedHostSSORoutes checks discover and the SSO start over
// HTTP on the shared host: discover needs the portal header and the shared
// host, a known domain starts at the provider with the shared host as
// redirect, and a changed cookie is refused
func TestPortalSharedHostSSORoutes(t *testing.T) {
	f := newPortalAppFixture(t)
	var issuer string
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 issuer,
			"authorization_endpoint": issuer + "/authorize",
			"token_endpoint":         issuer + "/token",
			"jwks_uri":               issuer + "/jwks",
		})
	}))
	defer provider.Close()
	issuer = provider.URL
	c3 := uuid.New()
	f.create(&database.Company{ID: c3, CreatedAt: &f.now, UpdatedAt: &f.now, Name: "c3", AssetsKey: "k3"})
	f.sharedHost(c3)
	id := uuid.New()
	f.create(&database.CompanyPortalSSO{
		ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now, CompanyID: &c3, Enabled: true, Preset: "oidc",
		IssuerURL: issuer, ClientID: "portal-client", ButtonLabel: "C3 login",
	})
	domainRow := uuid.New()
	f.create(&database.CompanyPortalSSODomain{ID: &domainRow, CreatedAt: &f.now, CompanyID: &c3, Domain: "three.example"})
	shared := "clients.test"
	discover := func(host, email string, plain bool) *httptest.ResponseRecorder {
		return f.do(portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/sso/discover",
			body: map[string]string{"email": email}, plain: plain})
	}
	if rec := discover("portal.c1.test", "sam@three.example", false); rec.Code != http.StatusNotFound {
		t.Fatalf("discover on an own host: %d", rec.Code)
	}
	if rec := discover(shared, "sam@three.example", true); rec.Code != http.StatusForbidden {
		t.Fatalf("discover without the portal header: %d", rec.Code)
	}
	var answer struct {
		Data model.PortalSSODiscovery `json:"data"`
	}
	portalJSONOf(t, discover(shared, "nobody@else.example", false), &answer)
	if answer.Data.Available || answer.Data.LoginURL != "" {
		t.Fatalf("unknown domain: %+v", answer.Data)
	}
	portalJSONOf(t, discover(shared, "sam@three.example", false), &answer)
	if !answer.Data.Available || answer.Data.Label != "C3 login" || answer.Data.LoginURL != "/api/portal/v1/sso/login?domain=three.example" {
		t.Fatalf("known domain: %+v", answer.Data)
	}
	rec := f.do(portalRequest{host: shared, path: answer.Data.LoginURL, plain: true})
	loc, err := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusSeeOther || err != nil || !strings.HasPrefix(loc.String(), issuer+"/authorize?") {
		t.Fatalf("shared SSO start: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if got := loc.Query().Get("redirect_uri"); got != "https://clients.test/api/portal/v1/sso/callback/"+c3.String() {
		t.Fatalf("redirect uri %q", got)
	}
	c := ssoCookieOf(rec)
	if c == nil || c.Value == "" {
		t.Fatal("no SSO cookie")
	}
	// a start without a known domain goes back to the login page
	rec = f.do(portalRequest{host: shared, path: "/api/portal/v1/sso/login?domain=else.example", plain: true})
	if rec.Header().Get("Location") != "/login/?ssoError=sso_disabled" {
		t.Fatalf("unknown domain start: %q", rec.Header().Get("Location"))
	}
	// a cookie with one changed byte fails its signature
	forged := *c
	forged.Value = "e" + c.Value[1:]
	if forged.Value == c.Value {
		forged.Value = "f" + c.Value[1:]
	}
	rec = f.do(portalRequest{host: shared, path: "/api/portal/v1/sso/callback/" + c3.String() + "?state=" +
		url.QueryEscape(loc.Query().Get("state")) + "&code=x", plain: true, cookie: &forged})
	if rec.Header().Get("Location") != "/login/?ssoError=expired" {
		t.Fatalf("changed cookie: %q", rec.Header().Get("Location"))
	}
}

// TestPortalReadScopeSharedHost runs the scope walk with c1 and c2 both on
// the shared host: a company admin there reads only its own company
func TestPortalReadScopeSharedHost(t *testing.T) {
	f := newPortalReadFixture(t)
	f.sharedHost(f.c1, f.c2)
	f.host = "clients.test"
	f.cookie = f.signIn("alice", f.host, 1)
	f.signIn("bob", f.host, 0)
	var other database.PortalSession
	if err := f.db.Where("company_id = ? AND stage = ?", f.c2.String(), "full").First(&other).Error; err != nil {
		t.Fatal(err)
	}
	rec := f.get(ROUTE_PORTAL_V1 + ROUTE_PORTAL_SESSION)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"company":{"name":"c1"}`) {
		t.Fatalf("alice on the shared host: %d %s", rec.Code, rec.Body.String())
	}
	f.scopeWalk(t, *other.ID)
}

// networkFilter gives the company one allow list with the IP range and
// turns on the network check of the dispatch, by the connection address
func (f *portalAppFixture) networkFilter(companyID uuid.UUID, cidr string) uuid.UUID {
	f.t.Helper()
	f.auth.PolicyService.AllowDenyRepository = &repository.AllowDeny{DB: f.db}
	f.dispatch.SetNetworkCheck(func(r *http.Request) model.FilterVisitor {
		return model.FilterVisitor{IP: utils.StrictClientIP(r, utils.IPTrust{})}
	}, f.auth)
	listID := uuid.New()
	f.create(&database.AllowDeny{ID: &listID, CreatedAt: &f.now, UpdatedAt: &f.now, CompanyID: &companyID, Name: "office", Cidrs: cidr, Allowed: true})
	var row database.CompanyPortalPolicy
	if err := f.db.Where("company_id = ?", companyID.String()).First(&row).Error; err != nil {
		f.t.Fatal(err)
	}
	if err := f.db.Model(&database.CompanyPortalPolicy{}).Where("id = ?", row.ID.String()).Update("allow_deny_set", true).Error; err != nil {
		f.t.Fatal(err)
	}
	f.create(&database.CompanyPortalPolicyAllowDeny{PortalPolicyID: row.ID, AllowDenyID: &listID})
	return listID
}

// TestPortalNetworkRoutes checks the network filters over HTTP: on an own
// host a refused visitor reaches the phishing engine on every path, as on
// a host that is no portal, and its session ends; a session ends when the
// filter stops letting it in; on the shared host a refused visitor gets the
// wrong password answer and its account is not counted
func TestPortalNetworkRoutes(t *testing.T) {
	f := newPortalAppFixture(t)
	aliceID := f.user("alice", data.RoleCompanyUser, &f.c1)
	inside, outside := "198.51.100.7:4000", "203.0.113.9:4000"
	host := "portal.c1.test"
	list := f.networkFilter(f.c1, "198.51.100.0/24")

	// an allowed visitor signs in and uses the portal
	signIn := func(step int) *http.Cookie {
		rec := f.do(portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/login", remote: inside,
			body: map[string]string{"username": "alice", "password": portalTestPassword}})
		pending := portalCookieOf(t, rec)
		code, _ := totp.GenerateCode(portalTestSecret, time.Now().Add(time.Duration(step)*30*time.Second))
		rec = f.do(portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/login/totp", remote: inside,
			body: map[string]string{"code": code}, cookie: pending})
		if rec.Code != http.StatusOK {
			t.Fatalf("totp: %d %s", rec.Code, rec.Body.String())
		}
		return portalCookieOf(t, rec)
	}
	cookie := signIn(0)
	if rec := f.do(portalRequest{host: host, path: "/api/portal/v1/session", remote: inside, cookie: cookie}); rec.Code != http.StatusOK {
		t.Fatalf("allowed session: %d %s", rec.Code, rec.Body.String())
	}
	sessions := func() int64 {
		var n int64
		f.db.Model(&database.PortalSession{}).Where("user_id = ?", aliceID.String()).Count(&n)
		return n
	}
	// a refused visitor gets the phishing engine on every portal path, the
	// stolen cookie it sent ends the session
	f.phished = nil
	for _, p := range []string{"/", "/login/", "/_app/x.js", "/api/portal/v1/session", "/api/portal/v1/session/state",
		"/api/portal/v1/branding", "/api/portal/v1/sso/login", "/api/portal/v1/sso/callback/" + uuid.NewString(), "/api/portal/v1/login"} {
		rec := f.do(portalRequest{host: host, path: p, remote: outside, cookie: cookie})
		if rec.Code != http.StatusTeapot {
			t.Errorf("%s from a refused network: %d", p, rec.Code)
		}
	}
	if len(f.phished) != 9 {
		t.Fatalf("every refused request must reach the phishing engine: %v", f.phished)
	}
	if n := sessions(); n != 0 {
		t.Fatalf("the session of a refused request must end, %d left", n)
	}
	// a filter change ends a session at its next request
	cookie = signIn(1)
	if err := f.db.Model(&database.AllowDeny{}).Where("id = ?", list.String()).Update("cidrs", "192.0.2.0/24").Error; err != nil {
		t.Fatal(err)
	}
	if rec := f.do(portalRequest{host: host, path: "/api/portal/v1/session", cookie: cookie, remote: inside}); rec.Code != http.StatusTeapot {
		t.Fatalf("session after the filter change: %d", rec.Code)
	}
	if n := sessions(); n != 0 {
		t.Fatalf("a session the filters refuse must end, %d left", n)
	}
	// c2 has no filter and is not touched
	f.user("bob", data.RoleCompanyUser, &f.c2)
	if rec := f.do(portalRequest{host: "portal.c2.test", path: "/login/", remote: outside, plain: true}); rec.Code == http.StatusTeapot {
		t.Fatal("a portal without filters must serve every network")
	}

	// the shared host: a refused visitor gets the wrong password answer
	// and the attempt is not counted
	f.sharedHost(f.c2)
	f.networkFilter(f.c2, "198.51.100.0/24")
	login := func(remote, passwd string) *httptest.ResponseRecorder {
		return f.do(portalRequest{method: http.MethodPost, host: "clients.test", path: "/api/portal/v1/login", remote: remote,
			body: map[string]string{"username": "bob", "password": passwd}})
	}
	wrong := login(inside, "wrong-password-123456")
	refused := login(outside, portalTestPassword)
	if refused.Code != wrong.Code || refused.Body.String() != wrong.Body.String() {
		t.Fatalf("refused %d %s, wrong password %d %s", refused.Code, refused.Body.String(), wrong.Code, wrong.Body.String())
	}
	var bob database.User
	f.db.Where("username = ?", "bob").First(&bob)
	if bob.FailedLogins != 1 {
		t.Fatalf("only the wrong password counts: %d", bob.FailedLogins)
	}
	if rec := login(inside, portalTestPassword); rec.Code != http.StatusOK {
		t.Fatalf("allowed shared host login: %d %s", rec.Code, rec.Body.String())
	}
}

// TestPortalNetworkProxyHeaders checks, behind a trusted proxy with no
// trusted header, that the network filters and the session binding read
// the same client IP: the right of X-Forwarded-For past the trusted hops.
// A client can not pass an allow list with CF-Connecting-IP,
// True-Client-IP or the left of X-Forwarded-For.
func TestPortalNetworkProxyHeaders(t *testing.T) {
	f := newPortalAppFixture(t)
	f.user("alice", data.RoleCompanyUser, &f.c1)
	host := "portal.c1.test"
	f.networkFilter(f.c1, "198.51.100.0/24")
	conf := &config.Config{}
	conf.IPSecurity.TrustedProxies = []string{"10.0.0.0/8"}
	f.serve(conf)
	server := &Server{ipTrust: conf.IPSecurity.ClientIPTrust()}
	f.dispatch.SetNetworkCheck(server.portalFilterVisitor, f.auth)
	proxy := "10.0.0.2:4000"

	f.phished = nil
	for name, header := range map[string]map[string]string{
		"CF-Connecting-IP":                 {"CF-Connecting-IP": "198.51.100.7", "X-Forwarded-For": "203.0.113.9"},
		"True-Client-IP":                   {"True-Client-IP": "198.51.100.7", "X-Forwarded-For": "203.0.113.9"},
		"left of X-Forwarded-For":          {"X-Forwarded-For": "198.51.100.7, 203.0.113.9"},
		"X-Real-IP behind X-Forwarded-For": {"X-Forwarded-For": "203.0.113.9", "X-Real-IP": "198.51.100.7"},
	} {
		for _, p := range []string{"/login/", "/api/portal/v1/session"} {
			rec := f.do(portalRequest{host: host, path: p, remote: proxy, header: header})
			if rec.Code != http.StatusTeapot {
				t.Errorf("%s %s: a forged client IP must be refused, got %d", name, p, rec.Code)
			}
		}
		rec := f.do(portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/login", remote: proxy, header: header,
			body: map[string]string{"username": "alice", "password": portalTestPassword}})
		if rec.Code != http.StatusTeapot {
			t.Errorf("%s login: a forged client IP must be refused, got %d", name, rec.Code)
		}
	}
	if len(f.phished) != 12 {
		t.Fatalf("every forged request must reach the phishing engine: %v", f.phished)
	}

	// the address the proxy added signs in, through a trusted hop, and the
	// session is bound to it
	header := map[string]string{"X-Forwarded-For": "203.0.113.9, 198.51.100.7, 10.0.0.3"}
	rec := f.do(portalRequest{method: http.MethodPost, host: host, path: "/api/portal/v1/login", remote: proxy, header: header,
		body: map[string]string{"username": "alice", "password": portalTestPassword}})
	if rec.Code != http.StatusOK {
		t.Fatalf("allowed login: %d %s", rec.Code, rec.Body.String())
	}
	var row database.PortalSession
	if err := f.db.Order("created_at desc").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.IPAddress != "198.51.100.7" {
		t.Fatalf("the session must be bound to the IP the filters matched, got %q", row.IPAddress)
	}
	// a direct connection is not a proxy, its headers are not read
	rec = f.do(portalRequest{host: host, path: "/login/", remote: "203.0.113.9:4000",
		header: map[string]string{"X-Forwarded-For": "198.51.100.7"}})
	if rec.Code != http.StatusTeapot {
		t.Fatalf("headers of a direct connection must not be read: %d", rec.Code)
	}
}
