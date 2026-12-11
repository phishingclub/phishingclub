package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/password"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/utils"
	"github.com/phishingclub/phishingclub/vo"
	"github.com/pquerna/otp/totp"
	"gorm.io/gorm"
)

const (
	testPortalPassword = "portal-test-password-1"
	testPortalSecret   = "JBSWY3DPEHPK3PXP"
	testPortalIP       = "203.0.113.7"
)

// portalAuthFixture is the portal fixture with the real session store and
// the portal of c1 on portal.c1.test and of c2 on portal.c2.test
type portalAuthFixture struct {
	*portalFixture
	auth     *PortalAuth
	sessions *repository.PortalSession
	host1    PortalHost
	host2    PortalHost
	domain1  uuid.UUID
}

func newPortalAuthFixture(t *testing.T) *portalAuthFixture {
	t.Helper()
	base := newPortalFixture(t)
	if err := base.db.AutoMigrate(&database.PortalSession{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sessions := &repository.PortalSession{DB: base.db}
	common := base.policy.Common
	auth := &PortalAuth{
		Common:                 common,
		SessionRepository:      sessions,
		UserRepository:         base.users,
		CompanyRepository:      &repository.Company{DB: base.db},
		DomainRepository:       &repository.Domain{DB: base.db},
		PortalPolicyRepository: &repository.CompanyPortalPolicy{DB: base.db},
		PolicyService:          base.policy,
		UserService: &User{
			Common:          common,
			UserRepository:  base.users,
			TOTPReplayCache: NewTOTPReplayCache(),
		},
		PasswordVerifier: password.NewArgon2Verifier(),
		PasswordHasher:   password.NewHasherWithDefaultValues(),
		PasskeyService:   &Passkey{Common: common, Repository: &repository.Passkey{DB: base.db}},
	}
	base.hooks.SetSessionStore(auth)
	f := &portalAuthFixture{portalFixture: base, auth: auth, sessions: sessions}
	f.domain1 = f.domainOfType("portal.c1.test", model.DomainTypePortal, nil)
	d2 := f.domainOfType("portal.c2.test", model.DomainTypePortal, &f.c2)
	f.enable(f.c1, f.domain1)
	f.enable(f.c2, d2)
	f.host1 = PortalHost{Host: "portal.c1.test", CompanyID: f.c1}
	f.host2 = PortalHost{Host: "portal.c2.test", CompanyID: f.c2}
	return f
}

func (f *portalAuthFixture) enable(companyID uuid.UUID, domainID uuid.UUID) {
	f.t.Helper()
	if _, err := f.policy.Upsert(f.ctx, f.session, &companyID, &model.CompanyPortalPolicy{
		Enabled:  boolp(true),
		DomainID: &domainID,
	}); err != nil {
		f.t.Fatalf("enable portal: %v", err)
	}
}

func (f *portalAuthFixture) roleID(name string) *uuid.UUID {
	f.t.Helper()
	var role database.Role
	if err := f.db.Where("name = ?", name).First(&role).Error; err != nil {
		f.t.Fatal(err)
	}
	return role.ID
}

// user stores a user with the test password and, when totpOn, the test
// TOTP secret
func (f *portalAuthFixture) user(username string, role string, companyID *uuid.UUID, totpOn bool) uuid.UUID {
	f.t.Helper()
	hash, err := password.NewHasherWithDefaultValues().Hash(testPortalPassword)
	if err != nil {
		f.t.Fatal(err)
	}
	id := uuid.New()
	row := &database.User{
		ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now,
		Name: "User " + username, Username: username, Email: username + "@example.test",
		PasswordHash: hash, RoleID: f.roleID(role), CompanyID: companyID,
	}
	if totpOn {
		row.TOTPEnabled = true
		row.TOTPSecret = testPortalSecret
		// a stored recovery code, which the portal never accepts
		row.TOTPRecoveryCode = "recovery-" + username
	}
	f.create(row)
	return id
}

func client(host PortalHost) PortalClient {
	return PortalClient{IP: testPortalIP, UserAgent: "test", Host: host}
}

// codeAt is a valid TOTP code of the test secret, step steps of 30 seconds
// away from now. A code is used up once accepted, so each login takes its
// own step.
func codeAt(t *testing.T, secret string, step int) string {
	t.Helper()
	code, err := totp.GenerateCode(secret, time.Now().Add(time.Duration(step)*30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	return code
}

// signIn runs the password and TOTP steps and returns the full token
func (f *portalAuthFixture) signIn(username string, host PortalHost, step int) string {
	f.t.Helper()
	token, next, err := f.auth.Login(f.ctx, client(host), username, testPortalPassword, "")
	if err != nil || next != model.PortalStageTOTP {
		f.t.Fatalf("login %s: next %q err %v", username, next, err)
	}
	full, next, err := f.auth.LoginTOTP(f.ctx, client(host), token, codeAt(f.t, testPortalSecret, step))
	if err != nil || next != model.PortalLoginDone {
		f.t.Fatalf("totp %s: next %q err %v", username, next, err)
	}
	return full
}

func (f *portalAuthFixture) sessionCount(userID uuid.UUID) int64 {
	f.t.Helper()
	var n int64
	if err := f.db.Model(&database.PortalSession{}).Where("user_id = ?", userID.String()).Count(&n).Error; err != nil {
		f.t.Fatal(err)
	}
	return n
}

// TestPortalLoginSteps walks a first login: password renew, TOTP setup and
// the full session, and checks a login step token is only accepted by its
// own endpoint
func TestPortalLoginSteps(t *testing.T) {
	f := newPortalAuthFixture(t)
	id, temp := f.createAdmin(f.c1, "alice", false)
	cl := client(f.host1)

	token, next, err := f.auth.Login(f.ctx, cl, "alice", temp, "")
	if err != nil || next != model.PortalStagePasswordRenew {
		t.Fatalf("login: next %q err %v", next, err)
	}
	// a renew step token is no session and opens no other step
	if _, err := f.auth.Authenticate(f.ctx, token, cl); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatalf("renew token as session: %v", err)
	}
	if _, _, err := f.auth.LoginTOTP(f.ctx, cl, token, "123456"); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatalf("renew token on totp: %v", err)
	}
	if _, err := f.auth.GetTOTPSetup(f.ctx, cl, token); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatalf("renew token on totp setup: %v", err)
	}
	if _, _, err := f.auth.RenewPassword(f.ctx, cl, token, "short"); !errors.Is(err, ErrPortalPasswordRule) {
		t.Fatalf("short password: %v", err)
	}
	same, next, err := f.auth.RenewPassword(f.ctx, cl, token, testPortalPassword)
	if err != nil || next != model.PortalStageTOTPSetup || same != token {
		t.Fatalf("renew: next %q err %v", next, err)
	}
	if row := f.storedUser(id); row.RequirePasswordRenew {
		t.Fatal("renew must clear the renew flag")
	}
	if _, _, err := f.auth.RenewPassword(f.ctx, cl, token, testPortalPassword); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatalf("setup token on renew: %v", err)
	}
	setup, err := f.auth.GetTOTPSetup(f.ctx, cl, token)
	if err != nil || setup.Secret == "" || !strings.HasPrefix(setup.QR, "data:image/png;base64,") {
		t.Fatalf("setup: %+v %v", setup, err)
	}
	again, err := f.auth.GetTOTPSetup(f.ctx, cl, token)
	if err != nil || again.Secret != setup.Secret {
		t.Fatal("the same secret must be shown for the whole step")
	}
	if _, _, err := f.auth.VerifyTOTPSetup(f.ctx, cl, token, "000000"); !errors.Is(err, ErrPortalWrongCode) {
		t.Fatalf("wrong setup code: %v", err)
	}
	full, next, err := f.auth.VerifyTOTPSetup(f.ctx, cl, token, codeAt(t, setup.Secret, 0))
	if err != nil || next != model.PortalLoginDone {
		t.Fatalf("verify setup: %v", err)
	}
	if full == token {
		t.Fatal("the full session must get a new token")
	}
	if _, err := f.auth.Authenticate(f.ctx, token, cl); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatal("the step token must be gone")
	}
	ps, err := f.auth.Authenticate(f.ctx, full, cl)
	if err != nil || ps.CompanyID != f.c1 || ps.User.ID.MustGet() != id || ps.Policy == nil || !ps.Policy.Enabled {
		t.Fatalf("authenticate: %+v %v", ps, err)
	}
	// a full token opens no login step
	if _, err := f.auth.GetTOTPSetup(f.ctx, cl, full); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatalf("full token on totp setup: %v", err)
	}
	if row := f.storedUser(id); !row.TOTPEnabled || row.LastLoginAt == nil {
		t.Fatalf("totp must be on and the last login set: %+v", row)
	}
	if !strings.Contains(f.audit.String(), `"PortalAuth.Login"`) || !strings.Contains(f.audit.String(), `"actor":"portal"`) {
		t.Fatal("the login must be audited as a portal action")
	}
}

// TestPortalTOTPStepNoRecoveryCode checks the TOTP step takes only a TOTP
// code: a stored recovery code, sent as the code or left out, is a wrong
// code that uses up an attempt, and TOTP stays on
func TestPortalTOTPStepNoRecoveryCode(t *testing.T) {
	f := newPortalAuthFixture(t)
	id := f.user("rob", data.RoleCompanyUser, &f.c1, true)
	cl := client(f.host1)
	token, _, err := f.auth.Login(f.ctx, cl, "rob", testPortalPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	for i, code := range []string{"recovery-rob", "", "recovery-rob", "", "recovery-rob"} {
		if _, _, err := f.auth.LoginTOTP(f.ctx, cl, token, code); !errors.Is(err, ErrPortalWrongCode) {
			t.Fatalf("attempt %d %q: %v", i, code, err)
		}
	}
	if _, _, err := f.auth.LoginTOTP(f.ctx, cl, token, codeAt(t, testPortalSecret, 0)); !errors.Is(err, errs.ErrUserMFATooManyAttempts) {
		t.Fatalf("the refused codes must count as wrong codes: %v", err)
	}
	if row := f.storedUser(id); !row.TOTPEnabled || row.TOTPSecret != testPortalSecret {
		t.Fatal("TOTP must stay on")
	}
	if _, err := f.auth.GetTOTPSetup(f.ctx, cl, token); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatalf("the TOTP step must not move to a setup: %v", err)
	}
}

// TestPortalLoginUniformErrors checks every refused login gives the same
// error: unknown user, wrong password, administrator, company admin of
// another company, SSO only and locked
func TestPortalLoginUniformErrors(t *testing.T) {
	f := newPortalAuthFixture(t)
	f.user("alice", data.RoleCompanyUser, &f.c1, true)
	f.user("carol", data.RoleCompanyUser, &f.c2, true)
	f.user("root", data.RoleSuperAdministrator, nil, true)
	f.createAdmin(f.c1, "ssoonly", true)
	locked := f.user("locked", data.RoleCompanyUser, &f.c1, true)
	until := time.Now().Add(time.Hour)
	if err := f.db.Model(&database.User{}).Where("id = ?", locked.String()).Update("locked_until", utils.RFC3339UTC(until)).Error; err != nil {
		t.Fatal(err)
	}
	cl := client(f.host1)
	for name, tc := range map[string]struct{ user, pw string }{
		"unknown user":      {"nobody", testPortalPassword},
		"wrong password":    {"alice", "wrong-password-12345"},
		"administrator":     {"root", testPortalPassword},
		"other company":     {"carol", testPortalPassword},
		"sso only":          {"ssoonly", ""},
		"locked":            {"locked", testPortalPassword},
		"invalid username":  {"no such user!", testPortalPassword},
		"very long attempt": {"alice", strings.Repeat("x", 5000)},
	} {
		token, _, err := f.auth.Login(f.ctx, cl, tc.user, tc.pw, "")
		if !errors.Is(err, ErrPortalInvalidCredentials) || token != "" {
			t.Errorf("%s: want invalid credentials, got %v", name, err)
		}
	}
	var n int64
	f.db.Model(&database.PortalSession{}).Count(&n)
	if n != 0 {
		t.Fatal("a refused login must store no session")
	}
	for _, reason := range []string{"unknownUser", "wrongPassword", "notCompanyAdmin", "wrongCompany", "noPassword", "locked"} {
		if !strings.Contains(f.audit.String(), `"reason":"`+reason+`"`) {
			t.Errorf("reason %s is not audited", reason)
		}
	}
	// the same user logs in on its own company host
	if _, _, err := f.auth.Login(f.ctx, client(f.host2), "carol", testPortalPassword, ""); err != nil {
		t.Fatalf("own host: %v", err)
	}
	// no host, no login
	if _, _, err := f.auth.Login(f.ctx, PortalClient{IP: testPortalIP}, "alice", testPortalPassword, ""); err == nil {
		t.Fatal("a login without a portal host must be refused")
	}
}

// TestPortalLoginAuditClient checks the sign in events hold the login host
// and the browser, cut to 255 bytes, on a refused and a good login, and
// never the password or the token
func TestPortalLoginAuditClient(t *testing.T) {
	f := newPortalAuthFixture(t)
	f.user("alice", data.RoleCompanyUser, &f.c1, true)
	cl := client(f.host1)
	cl.UserAgent = "Browser/" + strings.Repeat("x", 400)
	if _, _, err := f.auth.Login(f.ctx, cl, "alice", "wrong-password-12345", ""); !errors.Is(err, ErrPortalInvalidCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	token, _, err := f.auth.Login(f.ctx, cl, "alice", testPortalPassword, "")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	code := codeAt(t, testPortalSecret, 0)
	if _, next, err := f.auth.LoginTOTP(f.ctx, cl, token, code); err != nil || next != model.PortalLoginDone {
		t.Fatalf("totp: next %q err %v", next, err)
	}
	want := truncate(cl.UserAgent, 255)
	check := func(name string, result string) {
		t.Helper()
		var found bool
		for _, ev := range auditEventsNamed(t, f.audit.String(), name) {
			if ev["result"] != result {
				continue
			}
			found = true
			d, _ := ev["details"].(map[string]any)
			if d["host"] != "portal.c1.test" || d["sharedHost"] != false || d["userAgent"] != want {
				t.Errorf("%s %s: host or browser missing: %v", name, result, d)
			}
		}
		if !found {
			t.Errorf("no %s %s event", name, result)
		}
	}
	check("PortalAuth.LoginPassword", AuditResultDenied)
	check("PortalAuth.LoginPassword", AuditResultSuccess)
	check("PortalAuth.LoginMFA", AuditResultSuccess)
	check("PortalAuth.Login", AuditResultSuccess)
	for _, secret := range []string{testPortalPassword, "wrong-password-12345", token} {
		if strings.Contains(f.audit.String(), secret) {
			t.Fatalf("the audit log holds %q", secret)
		}
	}
}

// TestPortalLockout checks 10 failures lock the user, a right password is
// then refused, unlock lets it in and an old failure no longer counts
func TestPortalLockout(t *testing.T) {
	f := newPortalAuthFixture(t)
	id := f.user("alice", data.RoleCompanyUser, &f.c1, true)
	cl := client(f.host1)
	for i := 0; i < portalLockoutLimit; i++ {
		if _, _, err := f.auth.Login(f.ctx, cl, "alice", "wrong-password-12345", ""); !errors.Is(err, ErrPortalInvalidCredentials) {
			t.Fatal(err)
		}
	}
	row := f.storedUser(id)
	if row.LockedUntil == nil || !row.LockedUntil.After(time.Now()) {
		t.Fatalf("10 failures must lock the user: %+v", row.LockedUntil)
	}
	if !strings.Contains(f.audit.String(), "PortalAuth.Lockout") {
		t.Fatal("the lockout must be audited")
	}
	if _, _, err := f.auth.Login(f.ctx, cl, "alice", testPortalPassword, ""); !errors.Is(err, ErrPortalInvalidCredentials) {
		t.Fatalf("locked user with the right password: %v", err)
	}
	if err := f.admins.Unlock(f.ctx, f.session, &f.c1, &id); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.auth.Login(f.ctx, cl, "alice", testPortalPassword, ""); err != nil {
		t.Fatalf("unlocked: %v", err)
	}

	// failures older than the window start a new count
	for i := 0; i < portalLockoutLimit-1; i++ {
		f.auth.Login(f.ctx, cl, "alice", "wrong-password-12345", "")
	}
	old := time.Now().Add(-portalLockoutWindow - time.Minute)
	if err := f.db.Model(&database.User{}).Where("id = ?", id.String()).Update("failed_logins_since", utils.RFC3339UTC(old)).Error; err != nil {
		t.Fatal(err)
	}
	f.auth.Login(f.ctx, cl, "alice", "wrong-password-12345", "")
	if row := f.storedUser(id); row.LockedUntil != nil || row.FailedLogins != 1 {
		t.Fatalf("an old count must start over: failed %d locked %v", row.FailedLogins, row.LockedUntil)
	}
}

// fakeVerifier answers like the password check without its cost and
// counts the compares against a stored hash. before runs inside each such
// compare.
type fakeVerifier struct {
	compares atomic.Int32
	before   func(password string)
	err      error
}

func (v *fakeVerifier) VerifyContext(ctx context.Context, pw string, hash string) (bool, error) {
	if v.err != nil {
		return false, v.err
	}
	if hash == password.DummyHash {
		return false, nil
	}
	v.compares.Add(1)
	if v.before != nil {
		v.before(pw)
	}
	time.Sleep(20 * time.Millisecond)
	return pw == testPortalPassword, nil
}

// TestPortalLockoutConcurrent checks wrong passwords sent at the same time
// are compared at most limit times, the rest are refused without a compare,
// and the user ends locked
func TestPortalLockoutConcurrent(t *testing.T) {
	f := newPortalAuthFixture(t)
	id := f.user("alice", data.RoleCompanyUser, &f.c1, true)
	v := &fakeVerifier{}
	f.auth.PasswordVerifier = v
	cl := client(f.host1)
	var wg sync.WaitGroup
	var unexpected atomic.Int32
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := f.auth.Login(f.ctx, cl, "alice", "wrong-password-12345", ""); !errors.Is(err, ErrPortalInvalidCredentials) {
				t.Log(err)
				unexpected.Add(1)
			}
		}()
	}
	wg.Wait()
	if unexpected.Load() != 0 {
		t.Fatalf("%d logins did not give invalid credentials", unexpected.Load())
	}
	if n := v.compares.Load(); n > portalLockoutLimit {
		t.Fatalf("%d compares, the limit is %d", n, portalLockoutLimit)
	}
	if row := f.storedUser(id); row.LockedUntil == nil || !row.LockedUntil.After(time.Now()) {
		t.Fatalf("the user must be locked: %+v", row.LockedUntil)
	}
	before := v.compares.Load()
	if _, _, err := f.auth.Login(f.ctx, cl, "alice", testPortalPassword, ""); !errors.Is(err, ErrPortalInvalidCredentials) {
		t.Fatalf("locked user with the right password: %v", err)
	}
	if v.compares.Load() != before {
		t.Fatal("a locked user must not be compared")
	}
}

// TestPortalLoginLockedDuringCompare checks a right password is refused
// when the user is locked while it is compared, and a right password
// gives its counted attempt back
func TestPortalLoginLockedDuringCompare(t *testing.T) {
	f := newPortalAuthFixture(t)
	id := f.user("alice", data.RoleCompanyUser, &f.c1, true)
	v := &fakeVerifier{}
	f.auth.PasswordVerifier = v
	cl := client(f.host1)
	f.auth.Login(f.ctx, cl, "alice", "wrong-password-12345", "")
	if _, _, err := f.auth.Login(f.ctx, cl, "alice", testPortalPassword, ""); err != nil {
		t.Fatalf("right password: %v", err)
	}
	if row := f.storedUser(id); row.FailedLogins != 1 {
		t.Fatalf("a right password must give its attempt back: failed %d", row.FailedLogins)
	}
	v.before = func(string) {
		until := time.Now().Add(time.Hour)
		if err := f.db.Model(&database.User{}).Where("id = ?", id.String()).Update("locked_until", utils.RFC3339UTC(until)).Error; err != nil {
			t.Error(err)
		}
	}
	if _, _, err := f.auth.Login(f.ctx, cl, "alice", testPortalPassword, ""); !errors.Is(err, ErrPortalInvalidCredentials) {
		t.Fatalf("locked during the compare: %v", err)
	}
	if !strings.Contains(f.audit.String(), `"reason":"locked"`) {
		t.Fatal("the refusal must be audited as locked")
	}
}

// TestPortalLoginBusy checks a busy password check gives the busy error
// and counts no attempt
func TestPortalLoginBusy(t *testing.T) {
	f := newPortalAuthFixture(t)
	id := f.user("alice", data.RoleCompanyUser, &f.c1, true)
	f.auth.PasswordVerifier = &fakeVerifier{err: password.ErrBusy}
	for _, name := range []string{"alice", "nobody"} {
		if _, _, err := f.auth.Login(f.ctx, client(f.host1), name, "wrong-password-12345", ""); !errors.Is(err, password.ErrBusy) {
			t.Fatalf("%s: want busy, got %v", name, err)
		}
	}
	if row := f.storedUser(id); row.FailedLogins != 0 {
		t.Fatalf("a busy login must count no attempt: failed %d", row.FailedLogins)
	}
}

// TestPortalAuthenticateChecks checks every step of the session check
// refuses
func TestPortalAuthenticateChecks(t *testing.T) {
	f := newPortalAuthFixture(t)
	cl := client(f.host1)
	set := func(userID uuid.UUID, column string, value any) {
		t.Helper()
		if err := f.db.Model(&database.PortalSession{}).Where("user_id = ?", userID.String()).Update(column, value).Error; err != nil {
			t.Fatal(err)
		}
	}
	fresh := func(name string) (uuid.UUID, string) {
		id := f.user(name, data.RoleCompanyUser, &f.c1, true)
		return id, f.signIn(name, f.host1, 0)
	}
	refused := func(name string, token string, c PortalClient) {
		t.Helper()
		if _, err := f.auth.Authenticate(f.ctx, token, c); !errors.Is(err, ErrPortalSessionRefused) {
			t.Errorf("%s: want refused, got %v", name, err)
		}
	}

	refused("empty token", "", cl)
	refused("unknown token", "nope", cl)

	id, token := fresh("idle")
	set(id, "expires_at", utils.RFC3339UTC(time.Now().Add(-time.Second)))
	refused("idle", token, cl)

	id, token = fresh("maxage")
	set(id, "max_age_at", utils.RFC3339UTC(time.Now().Add(-time.Second)))
	refused("max age", token, cl)

	id, token = fresh("ipchange")
	other := cl
	other.IP = "198.51.100.1"
	refused("ip changed", token, other)
	refused("ip changed, session removed", token, cl)

	_, token = fresh("hostchange")
	otherHost := cl
	otherHost.Host = PortalHost{Host: "other.test", CompanyID: f.c1}
	refused("host changed", token, otherHost)

	_, token = fresh("companychange")
	refused("company of another host", token, client(PortalHost{Host: f.host1.Host, CompanyID: f.c2}))

	id, token = fresh("deleted")
	f.db.Where("id = ?", id.String()).Delete(&database.User{})
	refused("user deleted", token, cl)

	id, token = fresh("rolechange")
	f.db.Model(&database.User{}).Where("id = ?", id.String()).Update("role_id", f.roleID(data.RoleSuperAdministrator))
	refused("role changed", token, cl)

	id, token = fresh("movedcompany")
	f.db.Model(&database.User{}).Where("id = ?", id.String()).Update("company_id", f.c2.String())
	refused("user moved to another company", token, cl)

	_, token = fresh("portaloff")
	if _, err := f.auth.Authenticate(f.ctx, token, cl); err != nil {
		t.Fatalf("live session: %v", err)
	}
	// the policy row is changed under the services, so no expiry hook runs
	f.db.Model(&database.CompanyPortalPolicy{}).Where("company_id = ?", f.c1.String()).Update("enabled", false)
	refused("portal disabled", token, cl)
	f.db.Model(&database.CompanyPortalPolicy{}).Where("company_id = ?", f.c1.String()).Update("enabled", true)
	if _, err := f.auth.Authenticate(f.ctx, token, cl); err != nil {
		t.Fatalf("portal on again: %v", err)
	}
	f.db.Model(&database.Company{}).Where("id = ?", f.c1.String()).Update("deleting_at", utils.RFC3339UTC(time.Now()))
	refused("company being deleted", token, cl)
}

// TestPortalSessionIdleExtend checks use moves the idle end at most once a
// minute and never past the max age
func TestPortalSessionIdleExtend(t *testing.T) {
	f := newPortalAuthFixture(t)
	id := f.user("alice", data.RoleCompanyUser, &f.c1, true)
	token := f.signIn("alice", f.host1, 0)
	read := func() database.PortalSession {
		var row database.PortalSession
		if err := f.db.Where("user_id = ?", id.String()).First(&row).Error; err != nil {
			t.Fatal(err)
		}
		return row
	}
	before := read()
	if _, err := f.auth.Authenticate(f.ctx, token, client(f.host1)); err != nil {
		t.Fatal(err)
	}
	if !read().LastSeenAt.Equal(*before.LastSeenAt) {
		t.Fatal("use within a minute must not be written")
	}
	past := time.Now().Add(-2 * time.Minute)
	maxAge := time.Now().Add(10 * time.Minute)
	f.db.Model(&database.PortalSession{}).Where("user_id = ?", id.String()).Updates(map[string]any{
		"last_seen_at": utils.RFC3339UTC(past),
		"max_age_at":   utils.RFC3339UTC(maxAge),
	})
	if _, err := f.auth.Authenticate(f.ctx, token, client(f.host1)); err != nil {
		t.Fatal(err)
	}
	after := read()
	if !after.LastSeenAt.After(past) || after.ExpiresAt.After(maxAge.Add(time.Second)) {
		t.Fatalf("extend: last seen %v expires %v max %v", after.LastSeenAt, after.ExpiresAt, maxAge)
	}
}

// TestPortalPasswordChange checks a password change needs the current
// password and ends every other session of the user
func TestPortalPasswordChange(t *testing.T) {
	f := newPortalAuthFixture(t)
	id := f.user("alice", data.RoleCompanyUser, &f.c1, true)
	first := f.signIn("alice", f.host1, 0)
	second := f.signIn("alice", f.host1, 1)
	ps, err := f.auth.Authenticate(f.ctx, second, client(f.host1))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.auth.ChangePassword(f.ctx, ps, "wrong-password-12345", "another-password-123"); !errors.Is(err, ErrPortalWrongPassword) {
		t.Fatalf("wrong current: %v", err)
	}
	if err := f.auth.ChangePassword(f.ctx, ps, testPortalPassword, "short"); !errors.Is(err, ErrPortalPasswordRule) {
		t.Fatalf("short new: %v", err)
	}
	if err := f.auth.ChangePassword(f.ctx, ps, testPortalPassword, "another-password-123"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.auth.Authenticate(f.ctx, first, client(f.host1)); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatal("the other session must end")
	}
	if _, err := f.auth.Authenticate(f.ctx, second, client(f.host1)); err != nil {
		t.Fatalf("the current session must stay: %v", err)
	}
	if f.sessionCount(id) != 1 {
		t.Fatal("only the current session must be left")
	}
}

// TestPortalSessionListAndRevoke checks the list holds only the user's own
// full sessions and revoke works only on those
func TestPortalSessionListAndRevoke(t *testing.T) {
	f := newPortalAuthFixture(t)
	f.user("alice", data.RoleCompanyUser, &f.c1, true)
	f.user("bob", data.RoleCompanyUser, &f.c1, true)
	aliceOld := f.signIn("alice", f.host1, 0)
	alice := f.signIn("alice", f.host1, 1)
	bob := f.signIn("bob", f.host1, 0)
	// a login step of alice is not listed
	if _, _, err := f.auth.Login(f.ctx, client(f.host1), "alice", testPortalPassword, ""); err != nil {
		t.Fatal(err)
	}
	ps, err := f.auth.Authenticate(f.ctx, alice, client(f.host1))
	if err != nil {
		t.Fatal(err)
	}
	bobSession, err := f.auth.Authenticate(f.ctx, bob, client(f.host1))
	if err != nil {
		t.Fatal(err)
	}
	list, err := f.auth.ListSessions(f.ctx, ps, &vo.QueryArgs{Limit: 10})
	if err != nil || len(list.Rows) != 2 {
		t.Fatalf("list: %v %v", list, err)
	}
	current := 0
	for _, r := range list.Rows {
		if r.ID == bobSession.ID {
			t.Fatal("another user's session must not be listed")
		}
		if r.Current {
			current++
			if r.ID != ps.ID {
				t.Fatal("wrong current session")
			}
		}
	}
	if current != 1 {
		t.Fatal("exactly one session is current")
	}
	if _, err := f.auth.ListSessions(f.ctx, ps, &vo.QueryArgs{Limit: 10, OrderBy: "token_hash"}); !isValidationError(err) {
		t.Fatalf("sort outside the allowlist: %v", err)
	}
	if _, err := f.auth.ListSessions(f.ctx, ps, &vo.QueryArgs{Limit: 10, OrderBy: "created_at", Desc: true}); err != nil {
		t.Fatalf("allowed sort: %v", err)
	}
	if err := f.auth.RevokeSession(f.ctx, ps, bobSession.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("revoke another user's session: %v", err)
	}
	if _, err := f.auth.Authenticate(f.ctx, bob, client(f.host1)); err != nil {
		t.Fatal("bob's session must stay")
	}
	var oldID uuid.UUID
	for _, r := range list.Rows {
		if r.ID != ps.ID {
			oldID = r.ID
		}
	}
	if err := f.auth.RevokeSession(f.ctx, ps, oldID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.auth.Authenticate(f.ctx, aliceOld, client(f.host1)); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatal("the revoked session must end")
	}
}

// TestPortalSessionExpiryHooks checks the operator actions end portal
// sessions through the real store
func TestPortalSessionExpiryHooks(t *testing.T) {
	f := newPortalAuthFixture(t)
	id := f.user("alice", data.RoleCompanyUser, &f.c1, true)
	f.signIn("alice", f.host1, 0)
	if _, err := f.admins.ResetPassword(f.ctx, f.session, &f.c1, &id, nil); err != nil {
		t.Fatal(err)
	}
	if f.sessionCount(id) != 0 {
		t.Fatal("a password reset must end the portal sessions")
	}
	f.user("bob", data.RoleCompanyUser, &f.c1, true)
	bob := f.signIn("bob", f.host1, 0)
	if _, err := f.policy.Upsert(f.ctx, f.session, &f.c1, &model.CompanyPortalPolicy{Enabled: boolp(false), DomainID: &f.domain1}); err != nil {
		t.Fatal(err)
	}
	var n int64
	f.db.Model(&database.PortalSession{}).Where("token_hash = ?", HashPortalToken(bob)).Count(&n)
	if n != 0 {
		t.Fatal("turning the portal off must end its sessions")
	}
}

// TestPortalLoadHosts checks the host set holds only portal domains of
// enabled companies that are not being deleted
func TestPortalLoadHosts(t *testing.T) {
	f := newPortalAuthFixture(t)
	hosts, err := f.auth.LoadHosts(f.ctx)
	if err != nil || hosts["portal.c1.test"].CompanyID != f.c1 || hosts["portal.c2.test"].CompanyID != f.c2 || len(hosts) != 2 {
		t.Fatalf("hosts: %v %v", hosts, err)
	}
	// a domain turned back to regular under the policy fails closed
	f.db.Model(&database.Domain{}).Where("id = ?", f.domain1.String()).Update("type", model.DomainTypeRegular)
	if hosts, _ = f.auth.LoadHosts(f.ctx); len(hosts) != 1 || hosts["portal.c2.test"].CompanyID != f.c2 {
		t.Fatalf("regular domain: %v", hosts)
	}
	f.db.Model(&database.Domain{}).Where("id = ?", f.domain1.String()).Update("type", model.DomainTypePortal)
	// a domain of another company
	f.db.Model(&database.Domain{}).Where("id = ?", f.domain1.String()).Update("company_id", f.c2.String())
	if hosts, _ = f.auth.LoadHosts(f.ctx); len(hosts) != 1 {
		t.Fatalf("domain of another company: %v", hosts)
	}
	f.db.Model(&database.Domain{}).Where("id = ?", f.domain1.String()).Update("company_id", nil)
	f.db.Model(&database.CompanyPortalPolicy{}).Where("company_id = ?", f.c2.String()).Update("enabled", false)
	if hosts, _ = f.auth.LoadHosts(f.ctx); len(hosts) != 1 || hosts["portal.c1.test"].CompanyID != f.c1 {
		t.Fatalf("disabled: %v", hosts)
	}
	f.db.Model(&database.Company{}).Where("id = ?", f.c1.String()).Update("deleting_at", utils.RFC3339UTC(time.Now()))
	if hosts, _ = f.auth.LoadHosts(f.ctx); len(hosts) != 0 {
		t.Fatalf("deleting company: %v", hosts)
	}
}

// TestPortalCleanupExpired checks only sessions that ran out are removed
func TestPortalCleanupExpired(t *testing.T) {
	f := newPortalAuthFixture(t)
	a := f.user("alice", data.RoleCompanyUser, &f.c1, true)
	b := f.user("bob", data.RoleCompanyUser, &f.c1, true)
	f.signIn("alice", f.host1, 0)
	f.signIn("bob", f.host1, 0)
	f.db.Model(&database.PortalSession{}).Where("user_id = ?", a.String()).Update("expires_at", utils.RFC3339UTC(time.Now().Add(-time.Minute)))
	if n, err := f.auth.CleanupExpired(f.ctx); err != nil || n != 1 {
		t.Fatalf("cleanup: %d %v", n, err)
	}
	if f.sessionCount(a) != 0 || f.sessionCount(b) != 1 {
		t.Fatal("only the expired session must go")
	}
}

// TestPortalRenewAfterTOTP checks a user with TOTP and a temporary password
// gives the TOTP code before the new password, and that of two logins with
// the temporary password only one renews
func TestPortalRenewAfterTOTP(t *testing.T) {
	f := newPortalAuthFixture(t)
	cl := client(f.host1)
	mustRenew := func(id uuid.UUID) {
		if err := f.db.Model(&database.User{}).Where("id = ?", id.String()).Update("require_password_renew", true).Error; err != nil {
			t.Fatal(err)
		}
	}
	ann := f.user("ann", data.RoleCompanyUser, &f.c1, true)
	mustRenew(ann)
	token, next, err := f.auth.Login(f.ctx, cl, "ann", testPortalPassword, "")
	if err != nil || next != model.PortalStageTOTP {
		t.Fatalf("login: next %q err %v", next, err)
	}
	if _, _, err := f.auth.RenewPassword(f.ctx, cl, token, "a new password 1234"); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatalf("renew before TOTP: %v", err)
	}
	same, next, err := f.auth.LoginTOTP(f.ctx, cl, token, codeAt(t, testPortalSecret, 0))
	if err != nil || next != model.PortalStagePasswordRenew || same != token {
		t.Fatalf("totp: next %q err %v", next, err)
	}
	if _, err := f.auth.Authenticate(f.ctx, token, cl); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatal("the renew step must not be a session")
	}
	full, next, err := f.auth.RenewPassword(f.ctx, cl, token, "a new password 1234")
	if err != nil || next != model.PortalLoginDone || full == token {
		t.Fatalf("renew: next %q err %v", next, err)
	}
	if _, err := f.auth.Authenticate(f.ctx, full, cl); err != nil {
		t.Fatalf("full session: %v", err)
	}
	if f.storedUser(ann).RequirePasswordRenew {
		t.Fatal("renew flag kept")
	}

	// two logins with the temporary password of a user without TOTP: the
	// second renew is refused, so it can not skip the TOTP the first one
	// sets up
	cy := f.user("cy", data.RoleCompanyUser, &f.c1, false)
	mustRenew(cy)
	first, next, err := f.auth.Login(f.ctx, cl, "cy", testPortalPassword, "")
	if err != nil || next != model.PortalStagePasswordRenew {
		t.Fatalf("login: next %q err %v", next, err)
	}
	second, _, err := f.auth.Login(f.ctx, cl, "cy", testPortalPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, next, err := f.auth.RenewPassword(f.ctx, cl, first, "a new password 1234"); err != nil || next != model.PortalStageTOTPSetup {
		t.Fatalf("first renew: next %q err %v", next, err)
	}
	// the renew ended the other login step
	if _, _, err := f.auth.RenewPassword(f.ctx, cl, second, "another password 1234"); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatalf("second renew: %v", err)
	}
}

// TestPortalPendingStep checks a step change gives the step a new life and
// an unconfirmed TOTP secret stays the same on the next login, but is
// replaced after a password renew
func TestPortalPendingStep(t *testing.T) {
	f := newPortalAuthFixture(t)
	cl := client(f.host1)
	id := f.user("dee", data.RoleCompanyUser, &f.c1, false)
	token, next, err := f.auth.Login(f.ctx, cl, "dee", testPortalPassword, "")
	if err != nil || next != model.PortalStageTOTPSetup {
		t.Fatalf("login: next %q err %v", next, err)
	}
	setup, err := f.auth.GetTOTPSetup(f.ctx, cl, token)
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := f.auth.Login(f.ctx, cl, "dee", testPortalPassword, token)
	if err != nil {
		t.Fatal(err)
	}
	if s2, err := f.auth.GetTOTPSetup(f.ctx, cl, again); err != nil || s2.Secret != setup.Secret {
		t.Fatal("a new login must keep the secret that is not confirmed yet")
	}

	// a renew replaces the pending secret and gives the next step a new life
	if err := f.db.Model(&database.User{}).Where("id = ?", id.String()).Update("require_password_renew", true).Error; err != nil {
		t.Fatal(err)
	}
	token, next, err = f.auth.Login(f.ctx, cl, "dee", testPortalPassword, again)
	if err != nil || next != model.PortalStagePasswordRenew {
		t.Fatalf("login: next %q err %v", next, err)
	}
	soon := time.Now().Add(time.Minute)
	f.db.Model(&database.PortalSession{}).Where("user_id = ?", id.String()).Updates(map[string]any{
		"expires_at": utils.RFC3339UTC(soon),
		"max_age_at": utils.RFC3339UTC(soon),
	})
	if _, next, err := f.auth.RenewPassword(f.ctx, cl, token, "a new password 1234"); err != nil || next != model.PortalStageTOTPSetup {
		t.Fatalf("renew: next %q err %v", next, err)
	}
	var row database.PortalSession
	if err := f.db.Where("user_id = ?", id.String()).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if !row.ExpiresAt.After(soon.Add(2*time.Minute)) || !row.MaxAgeAt.After(soon.Add(2*time.Minute)) {
		t.Fatalf("step life not renewed: %v %v", row.ExpiresAt, row.MaxAgeAt)
	}
	if s3, err := f.auth.GetTOTPSetup(f.ctx, cl, token); err != nil || s3.Secret == setup.Secret {
		t.Fatal("a renew must replace the pending secret")
	}
}

// sharedHost makes clients.test the shared login host and puts two new
// companies on it
func (f *portalAuthFixture) sharedHost() (PortalHost, uuid.UUID, uuid.UUID) {
	f.t.Helper()
	domain := f.domainOfType("clients.test", model.DomainTypePortal, nil)
	if _, err := f.policy.SetSharedHost(f.ctx, f.session, &domain); err != nil {
		f.t.Fatalf("shared host: %v", err)
	}
	c3, c4 := f.company("c3"), f.company("c4")
	for _, c := range []uuid.UUID{c3, c4} {
		id := c
		if _, err := f.policy.Upsert(f.ctx, f.session, &id, &model.CompanyPortalPolicy{
			Enabled: boolp(true), UseSharedHost: boolp(true),
		}); err != nil {
			f.t.Fatalf("company on the shared host: %v", err)
		}
	}
	return PortalHost{Host: "clients.test", Shared: true}, c3, c4
}

// TestPortalSharedHostLogin checks the shared login host takes only the
// company admins of companies that pick it, an own host never takes them,
// the session is bound to the host and the user's company, and a company
// that leaves the shared host loses its sessions there
func TestPortalSharedHostLogin(t *testing.T) {
	f := newPortalAuthFixture(t)
	shared, c3, c4 := f.sharedHost()
	hosts, err := f.auth.LoadHosts(f.ctx)
	if err != nil || len(hosts) != 3 || !hosts["clients.test"].Shared || hosts["clients.test"].CompanyID != uuid.Nil {
		t.Fatalf("hosts: %+v %v", hosts, err)
	}
	alice := f.user("alice", data.RoleCompanyUser, &f.c1, true)
	f.user("sam", data.RoleCompanyUser, &c3, true)
	tessID := f.user("tess", data.RoleCompanyUser, &c4, true)
	f.user("root", data.RoleSuperAdministrator, nil, true)

	for name, tc := range map[string]struct {
		user string
		host PortalHost
	}{
		"own host admin on the shared host":     {"alice", shared},
		"shared host admin on an own host":      {"sam", f.host1},
		"unknown user on the shared host":       {"nobody", shared},
		"administrator on the shared host":      {"root", shared},
		"shared host admin with a fake company": {"sam", PortalHost{Host: "clients.test", Shared: true, CompanyID: c3}},
	} {
		token, _, err := f.auth.Login(f.ctx, client(tc.host), tc.user, testPortalPassword, "")
		if err == nil || token != "" {
			t.Errorf("%s: want a refusal, got %v", name, err)
		} else if tc.host.valid() && !errors.Is(err, ErrPortalInvalidCredentials) {
			t.Errorf("%s: want invalid credentials, got %v", name, err)
		}
	}
	// wrong passwords on a host the user may not use do not count to its
	// lockout
	for i := 0; i < 3; i++ {
		if _, _, err := f.auth.Login(f.ctx, client(shared), "alice", "wrong-password-12345", ""); !errors.Is(err, ErrPortalInvalidCredentials) {
			t.Fatal(err)
		}
	}
	if row := f.storedUser(alice); row.FailedLogins != 0 {
		t.Fatalf("a refused host must not count: %d", row.FailedLogins)
	}

	sam := f.signIn("sam", shared, 0)
	tess := f.signIn("tess", shared, 0)
	ps, err := f.auth.Authenticate(f.ctx, sam, client(shared))
	if err != nil || ps.CompanyID != c3 || ps.Host != "clients.test" {
		t.Fatalf("sam on the shared host: %+v %v", ps, err)
	}
	if ps, err := f.auth.Authenticate(f.ctx, tess, client(shared)); err != nil || ps.CompanyID != c4 {
		t.Fatalf("tess on the shared host: %+v %v", ps, err)
	}
	if id, ok, err := f.auth.SessionCompany(f.ctx, sam, client(shared)); err != nil || !ok || id != c3 {
		t.Fatalf("session company: %v %v %v", id, ok, err)
	}
	if _, ok, err := f.auth.SessionCompany(f.ctx, "garbage", client(shared)); err != nil || ok {
		t.Fatalf("garbage token: %v %v", ok, err)
	}
	// a login step after the password names the company for the branding,
	// but is not signed in
	pending, next, err := f.auth.Login(f.ctx, client(shared), "tess", testPortalPassword, "")
	if err != nil || next != model.PortalStageTOTP {
		t.Fatalf("tess password step: %q %v", next, err)
	}
	if id, ok, err := f.auth.SessionCompany(f.ctx, pending, client(shared)); err != nil || !ok || id != c4 {
		t.Fatalf("pending session company: %v %v %v", id, ok, err)
	}
	if in, err := f.auth.SignedIn(f.ctx, pending, client(shared)); err != nil || in {
		t.Fatalf("a login step is not signed in: %v %v", in, err)
	}
	if in, err := f.auth.SignedIn(f.ctx, sam, client(shared)); err != nil || !in {
		t.Fatalf("full session signed in: %v %v", in, err)
	}
	// start over ends the login step, so the branding is global again; a
	// full session is not ended by it
	if err := f.auth.CancelLogin(f.ctx, pending, client(shared)); err != nil {
		t.Fatalf("cancel login: %v", err)
	}
	if _, ok, _ := f.auth.SessionCompany(f.ctx, pending, client(shared)); ok {
		t.Fatal("a cancelled login step must not name a company")
	}
	if err := f.auth.CancelLogin(f.ctx, sam, client(shared)); err != nil {
		t.Fatalf("cancel login on a full session: %v", err)
	}
	if in, err := f.auth.SignedIn(f.ctx, sam, client(shared)); err != nil || !in {
		t.Fatalf("cancel login must keep a full session: %v %v", in, err)
	}
	pending, next, err = f.auth.Login(f.ctx, client(shared), "tess", testPortalPassword, "")
	if err != nil || next != model.PortalStageTOTP {
		t.Fatalf("tess password step again: %q %v", next, err)
	}
	// a login step used on another host is refused and ended
	if _, ok, err := f.auth.SessionCompany(f.ctx, pending, client(f.host1)); err != nil || ok {
		t.Fatalf("pending session on another host: %v %v", ok, err)
	}
	if _, ok, _ := f.auth.SessionCompany(f.ctx, pending, client(shared)); ok {
		t.Fatal("a login step refused on another host must be ended")
	}
	// c3 moves to its own host: its shared host session is refused, also
	// when the row is still there
	own := f.domainOfType("portal.c3.test", model.DomainTypePortal, &c3)
	if err := f.db.Model(&database.CompanyPortalPolicy{}).Where("company_id = ?", c3.String()).
		Updates(map[string]any{"use_shared_host": false, "domain_id": own.String()}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := f.auth.Authenticate(f.ctx, sam, client(shared)); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatalf("a company that left the shared host: %v", err)
	}
	if _, _, err := f.auth.Login(f.ctx, client(shared), "sam", testPortalPassword, ""); !errors.Is(err, ErrPortalInvalidCredentials) {
		t.Fatalf("login of a company that left the shared host: %v", err)
	}
	// the session of c4 is untouched, and a shared session is never taken
	// on an own host
	if _, err := f.auth.Authenticate(f.ctx, tess, client(shared)); err != nil {
		t.Fatalf("tess after c3 moved: %v", err)
	}
	if _, err := f.auth.Authenticate(f.ctx, tess, client(PortalHost{Host: "clients.test", CompanyID: c4})); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatalf("shared session as an own host of the company: %v", err)
	}
	// the service path ends the sessions when the shared host moves
	tess = f.signIn("tess", shared, 1)
	other := f.domainOfType("clients2.test", model.DomainTypePortal, nil)
	if _, err := f.policy.SetSharedHost(f.ctx, f.session, &other); err != nil {
		t.Fatal(err)
	}
	if n := f.sessionCount(tessID); n != 0 {
		t.Fatalf("moving the shared host must end its sessions, %d left", n)
	}
}

// filter stores an allow or deny list of the company, global when nil,
// with the one IP range
func (f *portalAuthFixture) filter(name string, allowed bool, cidr string, companyID *uuid.UUID) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	f.create(&database.AllowDeny{
		ID: &id, CreatedAt: &f.now, UpdatedAt: &f.now, CompanyID: companyID,
		Name: name, Cidrs: cidr, Allowed: allowed,
	})
	return id
}

// visit is a context with the visitor the host dispatch puts in it
func (f *portalAuthFixture) visit(ip string) context.Context {
	return WithPortalVisitor(f.ctx, model.FilterVisitor{IP: ip})
}

// TestPortalNetworkFilters checks the portal network filters: a row only
// takes filters usable in its scope and of one type, the company inherits
// the global filters, the shared host login of a refused visitor answers
// as a wrong password without comparing or counting it, a session of every
// stage ends at once when the policy stops letting its visitor in, a
// request without a visitor is refused, and a deleted filter leaves the
// policies that used it
func TestPortalNetworkFilters(t *testing.T) {
	f := newPortalAuthFixture(t)
	shared, c3, _ := f.sharedHost()
	office := f.filter("office", true, "198.51.100.0/24", nil)
	vpn := f.filter("vpn", true, "192.0.2.0/24", nil)
	blocked := f.filter("blocked", false, "203.0.113.0/24", nil)
	c3Own := f.filter("c3 office", true, "203.0.113.0/24", &c3)
	c2Own := f.filter("c2 office", true, "203.0.113.0/24", &f.c2)
	ids := func(v ...uuid.UUID) *[]uuid.UUID { return &v }
	upsert := func(companyID *uuid.UUID, row *model.CompanyPortalPolicy) error {
		_, err := f.policy.Upsert(f.ctx, f.session, companyID, row)
		return err
	}
	c3Row := func(filters *[]uuid.UUID) *model.CompanyPortalPolicy {
		return &model.CompanyPortalPolicy{Enabled: boolp(true), UseSharedHost: boolp(true), AllowDenyIDs: filters}
	}

	// scope and type rules, a filter of another company is not found
	for name, tc := range map[string]struct {
		companyID *uuid.UUID
		row       *model.CompanyPortalPolicy
	}{
		"company filter on the global row": {nil, &model.CompanyPortalPolicy{AllowDenyIDs: ids(c3Own)}},
		"other company filter":             {&c3, c3Row(ids(c2Own))},
		"unknown filter":                   {&c3, c3Row(ids(uuid.New()))},
		"allow and deny mixed":             {&c3, c3Row(ids(office, blocked))},
		"nil id":                           {&c3, c3Row(ids(uuid.Nil))},
	} {
		if err := upsert(tc.companyID, tc.row); err == nil {
			t.Errorf("%s: want a refusal", name)
		}
	}
	if row, err := f.policy.PortalPolicyRepository.GetByCompanyID(f.ctx, &c3); err != nil || row.AllowDenyIDs != nil {
		t.Fatalf("a refused save must keep the row: %+v %v", row, err)
	}

	// c3 inherits the global filters, its own list overrides them
	if err := upsert(nil, &model.CompanyPortalPolicy{AllowDenyIDs: ids(office, office, vpn)}); err != nil {
		t.Fatal(err)
	}
	resolved, err := f.policy.Resolve(f.ctx, &c3)
	if err != nil || len(resolved.AllowDenyIDs) != 2 || resolved.Sources[model.PortalPolicyFieldAllowDenyIDs] != model.PortalPolicySourceGlobal {
		t.Fatalf("inherited filters: %+v %v", resolved, err)
	}

	sam := f.user("sam", data.RoleCompanyUser, &c3, true)
	// a refused visitor gets the wrong password answer with the right
	// password and it is not counted
	inside, outside := "198.51.100.9", testPortalIP
	cl := client(shared)
	cl.IP = outside
	for i := 0; i < 3; i++ {
		token, _, err := f.auth.Login(f.visit(outside), cl, "sam", testPortalPassword, "")
		if !errors.Is(err, ErrPortalInvalidCredentials) || token != "" {
			t.Fatalf("refused network login: %v", err)
		}
	}
	if !strings.Contains(f.audit.String(), `"reason":"network"`) {
		t.Fatal("the refusal must be logged with the network reason")
	}
	if row := f.storedUser(sam); row.FailedLogins != 0 || row.LockedUntil != nil {
		t.Fatalf("a refused network must not count: %d", row.FailedLogins)
	}
	// without a visitor the filters refuse
	if _, _, err := f.auth.Login(f.ctx, cl, "sam", testPortalPassword, ""); !errors.Is(err, ErrPortalInvalidCredentials) {
		t.Fatalf("login without a visitor: %v", err)
	}

	// a visitor the filters let in signs in; the full session and a login
	// step both end when the policy stops letting the visitor in
	in := client(shared)
	in.IP = inside
	ctxIn := f.visit(inside)
	pending, next, err := f.auth.Login(ctxIn, in, "sam", testPortalPassword, "")
	if err != nil || next != model.PortalStageTOTP {
		t.Fatalf("allowed login: %q %v", next, err)
	}
	full, next, err := f.auth.LoginTOTP(ctxIn, in, pending, codeAt(t, testPortalSecret, 0))
	if err != nil || next != model.PortalLoginDone {
		t.Fatalf("allowed totp: %q %v", next, err)
	}
	pending, _, err = f.auth.Login(ctxIn, in, "sam", testPortalPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.auth.Authenticate(ctxIn, full, in); err != nil {
		t.Fatalf("allowed session: %v", err)
	}
	if n := f.sessionCount(sam); n != 2 {
		t.Fatalf("want a full session and a login step, got %d", n)
	}
	if err := upsert(&c3, c3Row(ids(vpn))); err != nil {
		t.Fatal(err)
	}
	if _, err := f.auth.Authenticate(ctxIn, full, in); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatalf("session after the policy change: %v", err)
	}
	if _, ok, err := f.auth.SessionCompany(ctxIn, pending, in); err != nil || ok {
		t.Fatalf("login step after the policy change: %v %v", ok, err)
	}
	if n := f.sessionCount(sam); n != 0 {
		t.Fatalf("refused sessions must end, %d left", n)
	}

	// an own host company: its own filters refuse other networks
	if err := upsert(&f.c1, &model.CompanyPortalPolicy{Enabled: boolp(true), DomainID: &f.domain1, AllowDenyIDs: ids(blocked)}); err != nil {
		t.Fatal(err)
	}
	if f.auth.HostNetworkAllows(f.visit(outside), f.c1) || f.auth.HostNetworkAllows(f.ctx, f.c1) {
		t.Fatal("a denied network and a request without a visitor must be refused")
	}
	if !f.auth.HostNetworkAllows(f.visit(inside), f.c1) {
		t.Fatal("a network outside the deny list must be let in")
	}
	// an empty list sets no filter over the global one
	if err := upsert(&f.c1, &model.CompanyPortalPolicy{Enabled: boolp(true), DomainID: &f.domain1, AllowDenyIDs: ids()}); err != nil {
		t.Fatal(err)
	}
	if !f.auth.HostNetworkAllows(f.visit(outside), f.c1) {
		t.Fatal("an empty list must let every network in")
	}

	// a filter a policy uses is not deleted, the refusal names the
	// policies and nothing is changed
	if err := f.db.AutoMigrate(&database.Asset{}, &database.AssetAllowDeny{}); err != nil {
		t.Fatal(err)
	}
	allowDeny := &AllowDeny{
		Common:              f.policy.Common,
		AllowDenyRepository: &repository.AllowDeny{DB: f.db},
		CampaignRepository:  &repository.Campaign{DB: f.db},
		AssetRepository:     &repository.Asset{DB: f.db},
		PortalPolicyService: f.policy,
	}
	err = allowDeny.DeleteByID(f.ctx, f.session, &vpn)
	var validationErr errs.ValidationError
	if err == nil || !errors.As(err, &validationErr) ||
		!strings.Contains(err.Error(), "global, company c3") {
		t.Fatalf("deleting a filter in use: %v", err)
	}
	if ev := auditEventsNamed(t, f.audit.String(), "AllowDeny.DeleteByID"); len(ev) != 1 ||
		!strings.Contains(fmt.Sprint(ev[0]), "used by portal policies") {
		t.Fatalf("the refused delete must be logged: %v", ev)
	}
	var links int64
	f.db.Model(&database.CompanyPortalPolicyAllowDeny{}).Where("allow_deny_id = ?", vpn.String()).Count(&links)
	if links != 2 {
		t.Fatalf("a refused delete must keep the links, got %d", links)
	}
	if _, err := allowDeny.AllowDenyRepository.GetByID(f.ctx, &vpn, &repository.AllowDenyOption{}); err != nil {
		t.Fatalf("a refused delete must keep the filter: %v", err)
	}
	// taken out of the policies it is deleted
	if err := upsert(nil, &model.CompanyPortalPolicy{AllowDenyIDs: ids(office)}); err != nil {
		t.Fatal(err)
	}
	if err := upsert(&c3, c3Row(nil)); err != nil {
		t.Fatal(err)
	}
	if err := allowDeny.DeleteByID(f.ctx, f.session, &vpn); err != nil {
		t.Fatal(err)
	}
	// deleting the policy of a company removes its filter links
	if err := upsert(&c3, c3Row(ids(c3Own))); err != nil {
		t.Fatal(err)
	}
	if err := f.policy.PortalPolicyRepository.DeleteByCompanyID(f.ctx, &c3); err != nil {
		t.Fatal(err)
	}
	f.db.Model(&database.CompanyPortalPolicyAllowDeny{}).Where("allow_deny_id = ?", c3Own.String()).Count(&links)
	if links != 0 {
		t.Fatal("a deleted policy must leave no filter links")
	}
	// the list of a deleted company policy can be deleted, as a company
	// delete does after the policy
	if err := allowDeny.DeleteByID(f.ctx, f.session, &c3Own); err != nil {
		t.Fatalf("the list of a deleted policy: %v", err)
	}
}

// TestPortalPasskeyOnlyUser checks a user with a passkey and no TOTP gets the
// second factor step, never a setup that the password alone could finish,
// signs in with the passkey on its host only, and can not remove the last
// second factor
func TestPortalPasskeyOnlyUser(t *testing.T) {
	f := newPortalAuthFixture(t)
	id := f.user("pat", data.RoleCompanyUser, &f.c1, false)
	rp := mustRP(t, "portal.c1.test")
	k := registerSoftKey(t, f.auth.PasskeyService, id, rp, "")
	cl := client(f.host1)
	cl.RequestHost = "portal.c1.test"

	token, next, err := f.auth.Login(f.ctx, cl, "pat", testPortalPassword, "")
	if err != nil || next != model.PortalStageTOTP {
		t.Fatalf("login: next %q err %v", next, err)
	}
	if _, err := f.auth.GetTOTPSetup(f.ctx, cl, token); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatalf("totp setup: %v", err)
	}
	if _, err := f.auth.BeginSetupPasskey(f.ctx, cl, token); !errors.Is(err, ErrPortalSessionRefused) {
		t.Fatalf("passkey setup: %v", err)
	}
	methods, err := f.auth.LoginMFAMethods(f.ctx, cl, token)
	if err != nil || methods.TOTP || !methods.Passkey {
		t.Fatalf("methods: %+v %v", methods, err)
	}
	// a TOTP code is refused, from an empty secret or from a setup secret
	// that was shown but never confirmed
	if _, _, err := f.auth.LoginTOTP(f.ctx, cl, token, codeAt(t, "", 0)); !errors.Is(err, ErrPortalWrongCode) {
		t.Fatalf("empty secret code: %v", err)
	}
	if err := f.users.SetupTOTP(f.ctx, &id, testPortalSecret, "", "", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.auth.LoginTOTP(f.ctx, cl, token, codeAt(t, testPortalSecret, 1)); !errors.Is(err, ErrPortalWrongCode) {
		t.Fatalf("pending secret code: %v", err)
	}
	// a request host other than the portal host gets no ceremony
	other := cl
	other.RequestHost = "portal.c2.test"
	if _, err := f.auth.BeginLoginPasskey(f.ctx, other, token); !errors.Is(err, ErrPortalBadRequest) {
		t.Fatalf("other request host: %v", err)
	}
	c, err := f.auth.BeginLoginPasskey(f.ctx, cl, token)
	if err != nil {
		t.Fatal(err)
	}
	full, next, err := f.auth.LoginPasskey(f.ctx, cl, token, c.Ceremony, k.get(c, rp.ID, rp.Origin))
	if err != nil || next != model.PortalLoginDone {
		t.Fatalf("passkey login: next %q err %v", next, err)
	}
	ps, err := f.auth.Authenticate(f.ctx, full, cl)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := f.auth.PasskeyService.List(f.ctx, id)
	if err != nil || len(rows) != 1 {
		t.Fatalf("list: %d %v", len(rows), err)
	}
	if err := f.auth.RemovePasskey(f.ctx, ps, testPortalPassword, rows[0].ID); !errors.Is(err, ErrPortalLastFactor) {
		t.Fatalf("remove last: %v", err)
	}
	if err := f.auth.RemovePasskey(f.ctx, ps, testPortalPassword, uuid.New()); !errors.Is(err, ErrPasskeyNotFound) {
		t.Fatalf("remove unknown: %v", err)
	}
	// a passkey of another host can not sign in here, so the one of this
	// host still can not be removed, and the other one can
	registerSoftKey(t, f.auth.PasskeyService, id, mustRP(t, "portal.old.test"), "")
	rows, err = f.auth.PasskeyService.List(f.ctx, id)
	if err != nil || len(rows) != 2 {
		t.Fatalf("list: %d %v", len(rows), err)
	}
	var here, old uuid.UUID
	for _, row := range rows {
		if row.RPID == "portal.c1.test" {
			here = row.ID
		} else {
			old = row.ID
		}
	}
	if err := f.auth.RemovePasskey(f.ctx, ps, testPortalPassword, here); !errors.Is(err, ErrPortalLastFactor) {
		t.Fatalf("remove the only passkey of this host: %v", err)
	}
	if err := f.auth.RemovePasskey(f.ctx, ps, testPortalPassword, old); err != nil {
		t.Fatalf("remove the passkey of another host: %v", err)
	}
}

// TestPortalPasskeySetupClearsTOTPSecret checks the TOTP secret the setup
// step showed is removed when the user sets up a passkey instead
func TestPortalPasskeySetupClearsTOTPSecret(t *testing.T) {
	f := newPortalAuthFixture(t)
	id := f.user("sam", data.RoleCompanyUser, &f.c1, false)
	rp := mustRP(t, "portal.c1.test")
	cl := client(f.host1)
	cl.RequestHost = "portal.c1.test"

	token, next, err := f.auth.Login(f.ctx, cl, "sam", testPortalPassword, "")
	if err != nil || next != model.PortalStageTOTPSetup {
		t.Fatalf("login: next %q err %v", next, err)
	}
	setup, err := f.auth.GetTOTPSetup(f.ctx, cl, token)
	if err != nil || setup.Secret == "" {
		t.Fatalf("totp setup: %v", err)
	}
	c, err := f.auth.BeginSetupPasskey(f.ctx, cl, token)
	if err != nil {
		t.Fatal(err)
	}
	k := newSoftKey(t)
	if _, _, err := f.auth.FinishSetupPasskey(f.ctx, cl, token, c.Ceremony, "", k.create(c, rp.ID, rp.Origin)); err != nil {
		t.Fatal(err)
	}
	if row := f.storedUser(id); row.TOTPEnabled || row.TOTPSecret != "" || row.TOTPAuthURL != "" {
		t.Fatalf("totp left after passkey setup: enabled %v secret %q", row.TOTPEnabled, row.TOTPSecret)
	}
}
