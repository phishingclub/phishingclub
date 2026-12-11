package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/password"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/vo"
	"github.com/pquerna/otp/totp"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

// loginTestSecret is the TOTP secret of the fixture user
const loginTestSecret = "JBSWY3DPEHPK3PXP"

// fixtureUserSession is a session of the fixture user with its full user, as
// the session middleware loads it
func (f *loginAuditFixture) fixtureUserSession() *model.Session {
	session := adminSession(f.adminID, data.RoleSuperAdministrator)
	session.User.Username = nullable.NewNullableWithValue(*vo.NewUsernameMust(loginTestUsername))
	session.User.Email = nullable.NewNullableWithValue(*vo.NewEmailMust("auditadmin@example.test"))
	return session
}

// TestTOTPCodeUsedOnce sends one valid code from many logins at once: exactly
// one passes
func TestTOTPCodeUsedOnce(t *testing.T) {
	f := newLoginAuditFixture(t)
	code, err := totp.GenerateCode(loginTestSecret, time.Now())
	if err != nil {
		t.Fatalf("code: %v", err)
	}
	token := vo.NewString64Must(code)
	var wg sync.WaitGroup
	var mu sync.Mutex
	passed := 0
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if f.users.CheckTOTP(f.ctx, &f.adminID, token) == nil {
				mu.Lock()
				passed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if passed != 1 {
		t.Fatalf("%d logins passed with one code, want 1", passed)
	}
	// a wrong code does not use up the right one of another user
	if !f.users.TOTPReplayCache.tryUse("other", code) {
		t.Fatal("the code was used up for another user")
	}
}

// TestTOTPNeedsEnabled checks a code passes as a second factor only for a
// user whose TOTP is enabled: not for an empty secret, whose codes anyone can
// work out, and not for the secret of a setup that was not finished
func TestTOTPNeedsEnabled(t *testing.T) {
	f := newLoginAuditFixture(t)
	if err := f.users.UserRepository.RemoveTOTP(f.ctx, &f.adminID); err != nil {
		t.Fatal(err)
	}
	empty, err := totp.GenerateCode("", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.users.CheckTOTP(f.ctx, &f.adminID, vo.NewString64Must(empty)); !errors.Is(err, errs.ErrUserWrongTOTP) {
		t.Fatalf("empty secret: %v", err)
	}
	if err := f.users.CheckPendingTOTP(f.ctx, &f.adminID, vo.NewString64Must(empty)); !errors.Is(err, errs.ErrUserWrongTOTP) {
		t.Fatalf("empty pending secret: %v", err)
	}
	if err := f.users.UserRepository.SetupTOTP(f.ctx, &f.adminID, loginTestSecret, "", "", false); err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCode(loginTestSecret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.users.CheckTOTP(f.ctx, &f.adminID, vo.NewString64Must(code)); !errors.Is(err, errs.ErrUserWrongTOTP) {
		t.Fatalf("pending secret as a second factor: %v", err)
	}
	if err := f.users.CheckPendingTOTP(f.ctx, &f.adminID, vo.NewString64Must(code)); err != nil {
		t.Fatalf("pending secret at setup: %v", err)
	}
}

// TestMFAWrongCodeLimit gives wrong codes at the same time, TOTP and recovery
// codes mixed: only the allowed number is checked, then even the right code
// is refused. Right codes do not use up attempts, and another account is not
// held back.
func TestMFAWrongCodeLimit(t *testing.T) {
	f := newLoginAuditFixture(t)
	ip := "203.0.113.9"
	// right codes leave the attempts as they are
	for i := 0; i < mfaWrongCodes+2; i++ {
		ok, err := f.users.CheckLoginMFARecoveryCode(f.ctx, &f.adminID, vo.NewString64Must(loginTestRecoveryCode), ip)
		if err != nil || !ok {
			t.Fatalf("right recovery code %d refused: %v", i, err)
		}
	}
	// a right code sent again is refused but is not a guess
	used, err := totp.GenerateCode(loginTestSecret, time.Now())
	if err != nil {
		t.Fatalf("code: %v", err)
	}
	for i := 0; i < mfaWrongCodes+2; i++ {
		err := f.users.CheckTOTP(f.ctx, &f.adminID, vo.NewString64Must(used))
		if (i == 0) != (err == nil) || (i > 0 && !errors.Is(err, errs.ErrUserWrongTOTP)) {
			t.Fatalf("right code sent again, try %d: %v", i, err)
		}
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	wrong, limited := 0, 0
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var err error
			if i%2 == 0 {
				err = f.users.CheckLoginTOTP(f.ctx, &f.adminID, vo.NewString64Must("abcdef"), ip)
			} else {
				_, err = f.users.CheckLoginMFARecoveryCode(f.ctx, &f.adminID, vo.NewString64Must("not-the-code"), ip)
			}
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.Is(err, errs.ErrUserMFATooManyAttempts):
				limited++
			case errors.Is(err, errs.ErrUserWrongTOTP), errors.Is(err, errs.ErrUserWrongRecoveryCode):
				wrong++
			default:
				t.Errorf("check: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if wrong != mfaWrongCodes || limited != 24-mfaWrongCodes {
		t.Fatalf("checked %d and refused %d wrong codes, want %d and %d", wrong, limited, mfaWrongCodes, 24-mfaWrongCodes)
	}
	// the right codes are refused too while the account is held back
	code, err := totp.GenerateCode(loginTestSecret, time.Now())
	if err != nil {
		t.Fatalf("code: %v", err)
	}
	if err := f.users.CheckLoginTOTP(f.ctx, &f.adminID, vo.NewString64Must(code), ip); !errors.Is(err, errs.ErrUserMFATooManyAttempts) {
		t.Fatalf("a TOTP passed the limit: %v", err)
	}
	if _, err := f.users.CheckLoginMFARecoveryCode(f.ctx, &f.adminID, vo.NewString64Must(loginTestRecoveryCode), ip); !errors.Is(err, errs.ErrUserMFATooManyAttempts) {
		t.Fatalf("a recovery code passed the limit: %v", err)
	}
	if err := f.users.CheckTOTPToDisable(f.ctx, f.fixtureUserSession(), &f.adminID, vo.NewString64Must(code)); !errors.Is(err, errs.ErrUserMFATooManyAttempts) {
		t.Fatalf("a code to turn MFA off passed the limit: %v", err)
	}
	reasons := 0
	for _, e := range f.events("User.LoginMFA") {
		if details(e)["reason"] == "tooManyAttempts" && e["authorized"] == false {
			reasons++
		}
	}
	if reasons != limited+2 {
		t.Fatalf("%d refused attempts audited, want %d", reasons, limited+2)
	}
	// another account has its own attempts
	if _, ok := takeMFAAttempt(uuid.NewString()); !ok {
		t.Fatal("another account was held back")
	}
}

// TestRecoveryCodeUsedOnce disables MFA with one recovery code from many
// logins at once: exactly one goes on
func TestRecoveryCodeUsedOnce(t *testing.T) {
	f := newLoginAuditFixture(t)
	code := vo.NewString64Must(loginTestRecoveryCode)
	var wg sync.WaitGroup
	var mu sync.Mutex
	passed, refused := 0, 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := f.users.DisableTOTPWithRecoveryCode(f.ctx, &f.adminID, code, "203.0.113.8")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				passed++
			case errors.Is(err, errs.ErrUserWrongRecoveryCode):
				refused++
			default:
				t.Errorf("disable: %v", err)
			}
		}()
	}
	wg.Wait()
	if passed != 1 || refused != 7 {
		t.Fatalf("passed %d refused %d, want 1 and 7", passed, refused)
	}
	enabled, err := f.users.UserRepository.IsTOTPEnabled(f.ctx, &f.adminID)
	if err != nil || enabled {
		t.Fatalf("MFA still enabled: %v %v", enabled, err)
	}
	if n := len(f.events("User.DisableTOTP")); n != 8 {
		t.Fatalf("disable events %d, want 8", n)
	}
}

// TestSetupTOTPNeedsCurrentCode checks a setup over an enabled MFA needs the
// current code, and without one leaves MFA as it is
func TestSetupTOTPNeedsCurrentCode(t *testing.T) {
	f := newLoginAuditFixture(t)
	session := f.fixtureUserSession()
	password := mustPassword(t, loginTestPassword)
	if _, err := f.users.SetupTOTP(f.ctx, session, password, nil); !errors.Is(err, errs.ErrMFAEnabled) {
		t.Fatalf("setup without a code: %v", err)
	}
	if _, err := f.users.SetupTOTP(f.ctx, session, password, vo.NewString64Must("abcdef")); !errors.Is(err, errs.ErrUserWrongTOTP) {
		t.Fatalf("setup with a wrong code: %v", err)
	}
	enabled, err := f.users.UserRepository.IsTOTPEnabled(f.ctx, &f.adminID)
	if err != nil || !enabled {
		t.Fatalf("a refused setup turned MFA off: %v %v", enabled, err)
	}
	code, err := totp.GenerateCode(loginTestSecret, time.Now())
	if err != nil {
		t.Fatalf("code: %v", err)
	}
	values, err := f.users.SetupTOTP(f.ctx, session, password, vo.NewString64Must(code))
	if err != nil || values == nil {
		t.Fatalf("setup with the current code: %v", err)
	}
	// a setup with MFA off needs no code
	if _, err := f.users.SetupTOTP(f.ctx, session, password, nil); err != nil {
		t.Fatalf("setup with MFA off: %v", err)
	}
	denied := 0
	for _, e := range f.events("User.SetupTOTP") {
		if e["authorized"] == false {
			denied++
		}
	}
	if denied != 2 {
		t.Fatalf("denied setup events %d, want 2", denied)
	}
}

// TestChangePasswordEndsOtherSessions changes the password of a user renamed
// meanwhile: the new hash lands on the user of the session, the other
// sessions end and the current one stays
func TestChangePasswordEndsOtherSessions(t *testing.T) {
	f := newLoginAuditFixture(t)
	f.users.SessionRepository = f.sessions.SessionRepository
	f.users.PasswordHasher = password.NewHasherWithDefaultValues()
	current := f.insertSession(f.adminID, "198.51.100.1")
	other1 := f.insertSession(f.adminID, "198.51.100.2")
	other2 := f.insertSession(f.adminID, "198.51.100.3")
	session := f.fixtureUserSession()
	session.ID = current
	// the session still holds the old username
	if err := f.db.Model(&database.User{}).Where("id = ?", f.adminID.String()).
		Update("username", "renamedadmin").Error; err != nil {
		t.Fatalf("rename: %v", err)
	}
	newPassword := "a new password that is long enough"
	err := f.users.ChangePassword(f.ctx, session,
		mustPassword(t, loginTestPassword),
		mustPassword(t, newPassword))
	if err != nil {
		t.Fatalf("change password: %v", err)
	}
	hash, err := f.users.UserRepository.GetPasswordHashByID(f.ctx, &f.adminID)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if ok, err := f.users.PasswordVerifier.Verify(newPassword, hash); err != nil || !ok {
		t.Fatalf("the new password does not verify: %v", err)
	}
	if live, _ := f.sessions.SessionRepository.IsLiveByID(f.ctx, other1); live {
		t.Fatal("another session stayed after the password change")
	}
	if live, _ := f.sessions.SessionRepository.IsLiveByID(f.ctx, other2); live {
		t.Fatal("another session stayed after the password change")
	}
	if live, _ := f.sessions.SessionRepository.IsLiveByID(f.ctx, current); !live {
		t.Fatal("the session that changed the password ended")
	}
	ev := f.events("User.ChangePassword")
	if len(ev) != 1 || ev[0]["authorized"] != true || details(ev[0])["expiredSessions"] != float64(2) {
		t.Fatalf("change password event: %v", ev)
	}
}

func mustPassword(t *testing.T, s string) *vo.ReasonableLengthPassword {
	t.Helper()
	p, err := vo.NewReasonableLengthPassword(s)
	if err != nil {
		t.Fatalf("password: %v", err)
	}
	return p
}

type loginAuditFixture struct {
	t        *testing.T
	ctx      context.Context
	db       *gorm.DB
	buf      *bytes.Buffer
	users    *User
	sessions *Session
	scim     *Scim
	adminID  uuid.UUID
	company  uuid.UUID
}

const (
	loginTestUsername     = "auditadmin"
	loginTestPassword     = "correct horse battery staple"
	loginTestRecoveryCode = "recovery-code-1234"
	loginTestScimToken    = "scim-token-abcdefghijklmnop"
)

func newLoginAuditFixture(t *testing.T) *loginAuditFixture {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "login.db") + "?_busy_timeout=5000"
	db, err := testdb.OpenMigrated(t, dsn, testdb.Migration{ForeignKeysOff: true, Steps: []testdb.Step{
		testdb.AutoMigrate(
			&database.Role{},
			&database.Company{},
			&database.User{},
			&database.Passkey{},
			&database.Session{},
			&database.CompanyScimConfig{},
		),
	}})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}

	roleID := uuid.New()
	if err := db.Create(&database.Role{ID: &roleID, Name: data.RoleSuperAdministrator}).Error; err != nil {
		t.Fatalf("role: %v", err)
	}
	hash, err := password.NewHasherWithDefaultValues().Hash(loginTestPassword)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	adminID := uuid.New()
	if err := db.Create(&database.User{
		ID:               &adminID,
		Name:             "Audit Admin",
		Username:         loginTestUsername,
		Email:            "auditadmin@example.test",
		PasswordHash:     hash,
		RoleID:           &roleID,
		TOTPEnabled:      true,
		TOTPSecret:       "JBSWY3DPEHPK3PXP",
		TOTPRecoveryCode: loginTestRecoveryCode,
	}).Error; err != nil {
		t.Fatalf("user: %v", err)
	}

	companyID := uuid.New()
	tokenHash, err := bcrypt.GenerateFromPassword([]byte(loginTestScimToken), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("bcrypt: %v", err)
	}
	scimID := uuid.New()
	if err := db.Create(&database.CompanyScimConfig{
		ID:          &scimID,
		CompanyID:   &companyID,
		TokenHash:   string(tokenHash),
		TokenPrefix: loginTestScimToken[:8],
		Enabled:     true,
	}).Error; err != nil {
		t.Fatalf("scim config: %v", err)
	}

	buf := &bytes.Buffer{}
	common := Common{
		Logger: zap.NewNop().Sugar(),
		AuditLogger: zap.New(zapcore.NewCore(
			zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()),
			// locked, tests write audit events from many goroutines at once
			zapcore.Lock(zapcore.AddSync(buf)),
			zapcore.InfoLevel,
		)).Sugar(),
	}
	scimConfigRepo := &repository.CompanyScimConfig{DB: db}
	return &loginAuditFixture{
		t:   t,
		ctx: context.Background(),
		db:  db,
		buf: buf,
		users: &User{
			Common:           common,
			UserRepository:   &repository.User{DB: db},
			PasswordVerifier: password.NewArgon2Verifier(),
			TOTPReplayCache:  NewTOTPReplayCache(),
			PasskeyService:   &Passkey{Common: common, Repository: &repository.Passkey{DB: db}},
		},
		sessions: &Session{Common: common, SessionRepository: &repository.Session{DB: db}},
		scim: &Scim{
			Common:                      common,
			CompanyScimConfigRepository: scimConfigRepo,
			CompanyScimConfigService: &CompanyScimConfig{
				Common:                      common,
				CompanyScimConfigRepository: scimConfigRepo,
			},
		},
		adminID: adminID,
		company: companyID,
	}
}

// events returns the decoded audit lines with the given event name
func (f *loginAuditFixture) events(name string) []map[string]any {
	f.t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(f.buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			f.t.Fatalf("audit line is not JSON: %q", line)
		}
		if m["name"] == name {
			out = append(out, m)
		}
	}
	return out
}

func details(e map[string]any) map[string]any {
	d, _ := e["details"].(map[string]any)
	return d
}

// insertSession stores an active session for the user and returns its id
func (f *loginAuditFixture) insertSession(userID uuid.UUID, ip string) *uuid.UUID {
	f.t.Helper()
	now := time.Now()
	expires := now.Add(time.Hour)
	id, err := f.sessions.SessionRepository.Insert(f.ctx, &model.Session{
		ExpiresAt: &expires,
		MaxAgeAt:  &expires,
		IP:        ip,
		User:      &model.User{ID: nullable.NewNullableWithValue(userID)},
	})
	if err != nil {
		f.t.Fatalf("insert session: %v", err)
	}
	return id
}

func adminSession(id uuid.UUID, roleName string) *model.Session {
	return &model.Session{
		IP: "198.51.100.1",
		User: &model.User{
			ID:   nullable.NewNullableWithValue(id),
			Role: &model.Role{Name: roleName},
		},
	}
}

func TestLoginPasswordAudit(t *testing.T) {
	f := newLoginAuditFixture(t)
	ip := "203.0.113.5"

	if _, err := f.users.AuthenticateUsernameWithPassword(f.ctx, "bad user!", "whatever whatever 1", ip); err == nil {
		t.Fatal("expected invalid username to fail")
	}
	if _, err := f.users.AuthenticateUsernameWithPassword(f.ctx, loginTestUsername, "short1", ip); err == nil {
		t.Fatal("expected short password to fail")
	}
	if _, err := f.users.AuthenticateUsernameWithPassword(f.ctx, "nosuchuser", "whatever whatever 1", ip); err == nil {
		t.Fatal("expected unknown user to fail")
	}
	if _, err := f.users.AuthenticateUsernameWithPassword(f.ctx, loginTestUsername, "wrong password 1", ip); err == nil {
		t.Fatal("expected wrong password to fail")
	}
	if _, err := f.users.AuthenticateUsernameWithPassword(f.ctx, loginTestUsername, loginTestPassword, ip); err != nil {
		t.Fatalf("expected login to pass: %v", err)
	}

	ev := f.events("User.LoginPassword")
	if len(ev) != 5 {
		t.Fatalf("expected 5 password events, got %d: %v", len(ev), ev)
	}
	want := []struct {
		authorized bool
		reason     string
		username   string
		userID     string
	}{
		{false, "invalidUsername", "", ""},
		{false, "invalidPassword", loginTestUsername, ""},
		{false, "unknownUser", "nosuchuser", ""},
		{false, "wrongPassword", loginTestUsername, ""},
		{true, "", loginTestUsername, f.adminID.String()},
	}
	for i, w := range want {
		e := ev[i]
		if e["authorized"] != w.authorized || e["ip"] != ip || e["userId"] != w.userID {
			t.Errorf("event %d: %v", i, e)
		}
		d := details(e)
		if got, _ := d["username"].(string); got != w.username {
			t.Errorf("event %d username: %v", i, d)
		}
		if w.reason != "" && d["reason"] != w.reason {
			t.Errorf("event %d reason: %v", i, d)
		}
		if _, hasPassword := d["password"]; hasPassword {
			t.Errorf("event %d must not hold a password", i)
		}
	}
	if strings.Contains(f.buf.String(), loginTestPassword) || strings.Contains(f.buf.String(), "wrong password 1") ||
		strings.Contains(f.buf.String(), "short1") || strings.Contains(f.buf.String(), "bad user!") {
		t.Fatal("a password reached the audit log")
	}
	if len(f.events("User.AuthenticateUsernameWithPassword")) != 0 {
		t.Fatal("old event name is still written")
	}
}

// TestLoginPasswordBusy checks an unknown and a known username give the same
// busy answer after the same wait when no hash slot is free, so a loaded
// server does not tell which usernames exist
func TestLoginPasswordBusy(t *testing.T) {
	f := newLoginAuditFixture(t)
	// a pool without slots is always full
	f.users.PasswordVerifier = password.NewArgon2VerifierWithPool(password.NewPool(0))
	for _, name := range []string{"nosuchuser", loginTestUsername} {
		start := time.Now()
		_, err := f.users.AuthenticateUsernameWithPassword(f.ctx, name, "wrong password 1", "203.0.113.7")
		if !errors.Is(err, password.ErrBusy) {
			t.Fatalf("%s: expected busy, got %v", name, err)
		}
		if waited := time.Since(start); waited < 2*time.Second {
			t.Fatalf("%s: answered after %s, before the hash wait", name, waited)
		}
	}
	ev := f.events("User.LoginPassword")
	if len(ev) != 2 {
		t.Fatalf("expected 2 password events, got %d: %v", len(ev), ev)
	}
	for i, e := range ev {
		if e["result"] != AuditResultFailed || details(e)["errorClass"] != "busy" {
			t.Errorf("event %d: %v", i, e)
		}
	}
}

func TestLoginMFAAudit(t *testing.T) {
	f := newLoginAuditFixture(t)
	ip := "203.0.113.6"

	// letters can never match a numeric TOTP
	if err := f.users.CheckLoginTOTP(f.ctx, &f.adminID, vo.NewString64Must("abcdef"), ip); err == nil {
		t.Fatal("expected wrong TOTP to fail")
	}
	if _, err := f.users.CheckLoginMFARecoveryCode(f.ctx, &f.adminID, vo.NewString64Must("not-the-code"), ip); err == nil {
		t.Fatal("expected wrong recovery code to fail")
	}
	ok, err := f.users.CheckLoginMFARecoveryCode(f.ctx, &f.adminID, vo.NewString64Must(loginTestRecoveryCode), ip)
	if err != nil || !ok {
		t.Fatalf("expected recovery code to pass: %v", err)
	}
	if err := f.users.DisableTOTP(f.ctx, nil, &f.adminID, "203.0.113.6"); err != nil {
		t.Fatal(err)
	}

	ev := f.events("User.LoginMFA")
	if len(ev) != 3 {
		t.Fatalf("expected 3 MFA events, got %d: %v", len(ev), ev)
	}
	want := []struct {
		authorized bool
		method     string
		reason     string
	}{
		{false, "totp", "wrongCode"},
		{false, "recoveryCode", "wrongCode"},
		{true, "recoveryCode", ""},
	}
	for i, w := range want {
		e := ev[i]
		d := details(e)
		if e["authorized"] != w.authorized || e["ip"] != ip || e["userId"] != f.adminID.String() ||
			d["method"] != w.method || (w.reason != "" && d["reason"] != w.reason) {
			t.Errorf("event %d: %v", i, e)
		}
	}
	if strings.Contains(f.buf.String(), loginTestRecoveryCode) || strings.Contains(f.buf.String(), "not-the-code") {
		t.Fatal("a recovery code reached the audit log")
	}

	disable := f.events("User.DisableTOTP")
	if len(disable) != 1 || disable[0]["userId"] != f.adminID.String() || disable[0]["ip"] != "203.0.113.6" ||
		details(disable[0])["reason"] != "recoveryCodeUsed" {
		t.Fatalf("disable event should name the user and the reason: %v", disable)
	}
}

func TestSSOUserLookupAudit(t *testing.T) {
	f := newLoginAuditFixture(t)
	ip := "203.0.113.7"

	if _, err := f.users.CreateFromSSO(f.ctx, "Nobody", "nobody@example.test", "sub-1", ip); err == nil {
		t.Fatal("expected an unprovisioned user to be refused")
	}
	id, err := f.users.CreateFromSSO(f.ctx, "Audit Admin", "auditadmin@example.test", "sub-2", ip)
	if err != nil || id == nil {
		t.Fatalf("expected the provisioned user to pass: %v", err)
	}

	ev := f.events("User.SSOLogin")
	if len(ev) != 2 {
		t.Fatalf("expected 2 SSO events, got %d: %v", len(ev), ev)
	}
	if ev[0]["authorized"] != false || ev[0]["ip"] != ip || details(ev[0])["reason"] != "notProvisioned" {
		t.Errorf("refused SSO event: %v", ev[0])
	}
	if ev[1]["authorized"] != true || ev[1]["ip"] != ip || ev[1]["userId"] != f.adminID.String() {
		t.Errorf("accepted SSO event: %v", ev[1])
	}
}

func TestLoginPasswordNoPasswordAudit(t *testing.T) {
	f := newLoginAuditFixture(t)
	if err := f.db.Model(&database.User{}).Where("id = ?", f.adminID.String()).
		Update("password_hash", "").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := f.users.AuthenticateUsernameWithPassword(f.ctx, loginTestUsername, loginTestPassword, "203.0.113.20"); err == nil {
		t.Fatal("expected a user without a password to be refused")
	}
	ev := f.events("User.LoginPassword")
	if len(ev) != 1 || ev[0]["authorized"] != false || details(ev[0])["reason"] != "noPassword" {
		t.Fatalf("no password event: %v", ev)
	}
}

func TestRejectLoginMFAAudit(t *testing.T) {
	f := newLoginAuditFixture(t)
	f.users.RejectLoginMFA(&f.adminID, "203.0.113.21", "bothCodes")
	ev := f.events("User.LoginMFA")
	if len(ev) != 1 || ev[0]["authorized"] != false || ev[0]["userId"] != f.adminID.String() ||
		ev[0]["ip"] != "203.0.113.21" || details(ev[0])["reason"] != "bothCodes" {
		t.Fatalf("rejected MFA event: %v", ev)
	}
}

func TestSSOSubjectBinding(t *testing.T) {
	f := newLoginAuditFixture(t)
	ip := "203.0.113.30"
	email := "auditadmin@example.test"
	stored := func() string {
		var row database.User
		if err := f.db.Where("id = ?", f.adminID.String()).First(&row).Error; err != nil {
			t.Fatal(err)
		}
		return row.SSOID
	}

	// a value from before scopes existed is linked again
	if err := f.users.UserRepository.SetSSOID(f.ctx, &f.adminID, "legacy-oid"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.users.CreateFromSSO(f.ctx, "A", email, "entra:t1|oid-1", ip); err != nil {
		t.Fatalf("first scoped login should link: %v", err)
	}
	if stored() != "entra:t1|oid-1" {
		t.Fatalf("unexpected link %q", stored())
	}
	// same scope, other subject, as when a mail is moved to another account
	if _, err := f.users.CreateFromSSO(f.ctx, "A", email, "entra:t1|oid-2", ip); !errors.Is(err, errs.ErrSSOUserNotProvisioned) {
		t.Fatalf("a different subject must be refused, got %v", err)
	}
	if stored() != "entra:t1|oid-1" {
		t.Fatalf("a refused login must not change the link, got %q", stored())
	}
	// no subject is never a match
	if _, err := f.users.CreateFromSSO(f.ctx, "A", email, "entra:t1|", ip); err == nil {
		t.Fatal("an empty subject must be refused")
	}
	// the same subject still logs in
	if _, err := f.users.CreateFromSSO(f.ctx, "A", email, "entra:t1|oid-1", ip); err != nil {
		t.Fatalf("the linked subject must pass: %v", err)
	}
	// another provider scope links again so a changed setup is not a lockout
	if _, err := f.users.CreateFromSSO(f.ctx, "A", email, "oidc:abc|sub|with|bars", ip); err != nil {
		t.Fatalf("a new scope should link: %v", err)
	}
	if stored() != "oidc:abc|sub|with|bars" {
		t.Fatalf("unexpected link %q", stored())
	}
	found := false
	for _, e := range f.events("User.SSOLogin") {
		if details(e)["reason"] == "subjectMismatch" {
			found = true
		}
	}
	if !found {
		t.Fatal("the mismatch must be audited")
	}
}

func TestSSOInvalidEmailAudit(t *testing.T) {
	f := newLoginAuditFixture(t)
	if _, err := f.users.CreateFromSSO(f.ctx, "X", "not an email", "sub-3", "203.0.113.22"); err == nil {
		t.Fatal("expected an invalid email to be refused")
	}
	ev := f.events("User.SSOLogin")
	if len(ev) != 1 || ev[0]["authorized"] != false || details(ev[0])["reason"] != "invalidEmail" {
		t.Fatalf("invalid email event: %v", ev)
	}
	if _, has := details(ev[0])["email"]; has {
		t.Fatal("an invalid email value must not be logged")
	}
}

func TestAPIKeyFailedThrottleAndActor(t *testing.T) {
	f := newLoginAuditFixture(t)
	apiKeyFailedThrottle.mu.Lock()
	delete(apiKeyFailedThrottle.byKey, "apiKey")
	apiKeyFailedThrottle.mu.Unlock()
	f.users.AuditAPIKeyFailed("203.0.113.50")
	f.users.AuditAPIKeyFailed("203.0.113.51")
	ev := f.events("User.APIKeyFailed")
	if len(ev) != 1 || ev[0]["result"] != "denied" || ev[0]["ip"] != "203.0.113.50" {
		t.Fatalf("expected one denied event: %v", ev)
	}
	sid := uuid.MustParse(data.APISessionID)
	api := adminSession(uuid.New(), data.RoleSuperAdministrator)
	api.ID = &sid
	if NewAuditEvent("X.Y", api).Details["actor"] != "api" {
		t.Fatal("an API key session should be marked as actor api")
	}
}

// TestCompanyUserRefusedOnAdminServer checks a company admin can not log in
// to the admin server by password or SSO, gets no admin session, and the
// operator user API neither lists nor changes it
func TestCompanyUserRefusedOnAdminServer(t *testing.T) {
	f := newLoginAuditFixture(t)
	roleID := uuid.New()
	if err := f.db.Create(&database.Role{ID: &roleID, Name: data.RoleCompanyUser}).Error; err != nil {
		t.Fatalf("role: %v", err)
	}
	hash, err := password.NewHasherWithDefaultValues().Hash(loginTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	cuID := uuid.New()
	if err := f.db.Create(&database.User{
		ID: &cuID, Name: "Company Admin", Username: "companyadmin", Email: "ca@example.test",
		PasswordHash: hash, RoleID: &roleID, CompanyID: &f.company, SSOID: "ext-1",
	}).Error; err != nil {
		t.Fatalf("user: %v", err)
	}

	_, err = f.users.AuthenticateUsernameWithPassword(f.ctx, "companyadmin", loginTestPassword, "203.0.113.9")
	if !errors.Is(err, errs.ErrUserWrongPasword) {
		t.Fatalf("company admin password login: want wrong password, got %v", err)
	}
	refused := false
	for _, e := range f.events("User.LoginPassword") {
		if details(e)["reason"] == "notAdminRole" {
			refused = true
		}
	}
	if !refused {
		t.Fatal("the refused login must be audited with its reason")
	}
	if _, err := f.users.CreateFromSSO(f.ctx, "Company Admin", "ca@example.test", "ext-1", "203.0.113.9"); !errors.Is(err, errs.ErrSSOUserNotProvisioned) {
		t.Fatalf("company admin SSO login: want not provisioned, got %v", err)
	}
	cu, err := f.users.UserRepository.GetByID(f.ctx, &cuID, &repository.UserOption{WithRole: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.sessions.Create(f.ctx, cu, "203.0.113.9"); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("admin session for a company admin: want refused, got %v", err)
	}

	op := f.fixtureUserSession()
	all, err := f.users.GetAll(f.ctx, op, &repository.UserOption{QueryArgs: &vo.QueryArgs{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range all.Rows {
		if id, _ := u.ID.Get(); id == cuID {
			t.Fatal("the operator user list must not hold company admins")
		}
	}
	if len(all.Rows) != 1 {
		t.Fatalf("want only the administrator listed, got %d", len(all.Rows))
	}
	if _, err := f.users.GetByID(f.ctx, op, &cuID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("get company admin: want not found, got %v", err)
	}
	if err := f.users.Delete(f.ctx, op, &cuID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("delete company admin: want not found, got %v", err)
	}
	if err := f.users.ChangeUsername(f.ctx, op, &cuID, vo.NewUsernameMust("taken")); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("rename company admin: want not found, got %v", err)
	}
	var stored database.User
	if err := f.db.Where("id = ?", cuID.String()).First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Username != "companyadmin" || stored.DeletedAt.Valid {
		t.Fatalf("company admin must be left untouched, got %+v", stored)
	}
}
