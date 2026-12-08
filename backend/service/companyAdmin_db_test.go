package service

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/password"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
)

func (f *portalFixture) createAdmin(companyID uuid.UUID, username string, ssoOnly bool) (uuid.UUID, string) {
	f.t.Helper()
	id, shown, err := f.admins.Create(f.ctx, f.session, &companyID, &CompanyAdminCreateRequest{
		Name:     *vo.NewUserFullnameMust("Admin " + username),
		Username: *vo.NewUsernameMust(username),
		Email:    *vo.NewEmailMust(username + "@example.test"),
		SSOOnly:  ssoOnly,
	})
	if err != nil {
		f.t.Fatalf("create company admin %s: %v", username, err)
	}
	return *id, shown
}

func (f *portalFixture) storedUser(id uuid.UUID) *database.User {
	f.t.Helper()
	var row database.User
	if err := f.db.Unscoped().Where("id = ?", id.String()).First(&row).Error; err != nil {
		f.t.Fatalf("get user: %v", err)
	}
	return &row
}

// TestCompanyAdminCreate checks a made password is shown once, must be
// renewed and verifies, an SSO only admin has no password, and a taken name
// is refused without naming who holds it
func TestCompanyAdminCreate(t *testing.T) {
	f := newPortalFixture(t)
	id, shown := f.createAdmin(f.c1, "alice", false)
	if shown == "" {
		t.Fatal("a made password must be returned once")
	}
	row := f.storedUser(id)
	if row.CompanyID == nil || *row.CompanyID != f.c1 || !row.RequirePasswordRenew {
		t.Fatalf("unexpected stored admin %+v", row)
	}
	if ok, err := password.NewArgon2Verifier().Verify(shown, row.PasswordHash); err != nil || !ok {
		t.Fatalf("the shown password must verify: %v", err)
	}

	sso, shownSSO := f.createAdmin(f.c1, "bob", true)
	if shownSSO != "" || f.storedUser(sso).PasswordHash != "" {
		t.Fatal("an SSO only admin must have no password")
	}

	// the same username in another company is refused, the error names no company
	_, _, err := f.admins.Create(f.ctx, f.session, &f.c2, &CompanyAdminCreateRequest{
		Name:     *vo.NewUserFullnameMust("Other"),
		Username: *vo.NewUsernameMust("alice"),
		Email:    *vo.NewEmailMust("other@example.test"),
	})
	if !isValidationError(err) || strings.Contains(err.Error(), "c1") {
		t.Fatalf("taken username: want a plain validation error, got %v", err)
	}
	_, _, err = f.admins.Create(f.ctx, f.session, &f.c2, &CompanyAdminCreateRequest{
		Name:     *vo.NewUserFullnameMust("Other"),
		Username: *vo.NewUsernameMust("other"),
		Email:    *vo.NewEmailMust("alice@example.test"),
	})
	if !isValidationError(err) || strings.Contains(err.Error(), "c1") {
		t.Fatalf("taken email: want a plain validation error, got %v", err)
	}
	unknown := uuid.New()
	_, _, err = f.admins.Create(f.ctx, f.session, &unknown, &CompanyAdminCreateRequest{
		Name:     *vo.NewUserFullnameMust("Other"),
		Username: *vo.NewUsernameMust("other"),
		Email:    *vo.NewEmailMust("other@example.test"),
	})
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("unknown company: want not found, got %v", err)
	}
	if !strings.Contains(f.audit.String(), "CompanyAdmin.Create") {
		t.Fatal("create must be audited")
	}
}

// TestCompanyAdminScope checks every action refuses a company admin of
// another company and an administrator as not found, and a company admin
// session is refused
func TestCompanyAdminScope(t *testing.T) {
	f := newPortalFixture(t)
	alice, _ := f.createAdmin(f.c1, "alice", false)
	var superRole database.Role
	if err := f.db.Where("name = ?", data.RoleSuperAdministrator).First(&superRole).Error; err != nil {
		t.Fatal(err)
	}
	operator := uuid.New()
	f.create(&database.User{ID: &operator, Name: "Operator", Username: "operator", Email: "op@example.test", RoleID: superRole.ID})

	for name, tc := range map[string]struct {
		company uuid.UUID
		user    uuid.UUID
	}{
		"other company": {f.c2, alice},
		"administrator": {f.c1, operator},
		"unknown user":  {f.c1, uuid.New()},
	} {
		c, u := tc.company, tc.user
		actions := map[string]error{}
		_, actions["get"] = f.admins.Get(f.ctx, f.session, &c, &u)
		actions["update"] = f.admins.Update(f.ctx, f.session, &c, &u, &CompanyAdminUpdateRequest{Name: vo.NewUserFullnameMust("x")})
		_, actions["password"] = f.admins.ResetPassword(f.ctx, f.session, &c, &u, nil)
		actions["totp"] = f.admins.ResetTOTP(f.ctx, f.session, &c, &u)
		actions["unlock"] = f.admins.Unlock(f.ctx, f.session, &c, &u)
		actions["expire"] = f.admins.ExpireSessions(f.ctx, f.session, &c, &u)
		_, actions["sessions"] = f.admins.ListSessions(f.ctx, f.session, &c, &u, &vo.QueryArgs{})
		actions["sso"] = f.admins.UnlinkSSO(f.ctx, f.session, &c, &u)
		actions["delete"] = f.admins.Delete(f.ctx, f.session, &c, &u)
		for action, err := range actions {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Errorf("%s %s: want not found, got %v", name, action, err)
			}
		}
	}
	if row := f.storedUser(alice); row.DeletedAt.Valid || row.Name != "Admin alice" {
		t.Fatal("refused actions must leave the admin untouched")
	}
	if row := f.storedUser(operator); row.DeletedAt.Valid || row.Name != "Operator" {
		t.Fatal("refused actions must leave the administrator untouched")
	}
	if f.sessions.expiredUser(alice) || f.sessions.expiredUser(operator) {
		t.Fatal("refused actions must not end sessions")
	}

	// a company admin session is refused
	companyUser := sessionWithRole(data.RoleCompanyUser)
	if _, err := f.admins.List(f.ctx, companyUser, &f.c1, &vo.QueryArgs{}); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("company admin session: want refused, got %v", err)
	}
	// the list holds only the company admins of the company
	list, err := f.admins.List(f.ctx, f.session, &f.c1, &vo.QueryArgs{})
	if err != nil || len(list.Rows) != 1 || list.Rows[0].Username != "alice" {
		t.Fatalf("list: want only alice, got %+v %v", list, err)
	}
	other, err := f.admins.List(f.ctx, f.session, &f.c2, &vo.QueryArgs{})
	if err != nil || len(other.Rows) != 0 {
		t.Fatalf("list other company: want empty, got %+v %v", other, err)
	}
}

// TestCompanyAdminListSessions checks the operator sees the live sessions
// of a company admin with host and browser but no token, id or hash, only
// through the company of the user and only with a global session
func TestCompanyAdminListSessions(t *testing.T) {
	f := newPortalAuthFixture(t)
	alice := f.user("alice", data.RoleCompanyUser, &f.c1, true)
	token := f.signIn("alice", f.host1, 0)
	// a login step is not listed
	if _, _, err := f.auth.Login(f.ctx, client(f.host1), "alice", testPortalPassword, ""); err != nil {
		t.Fatal(err)
	}
	list, err := f.admins.ListSessions(f.ctx, f.session, &f.c1, &alice, &vo.QueryArgs{Limit: 10})
	if err != nil || len(list.Rows) != 1 {
		t.Fatalf("list: %+v %v", list, err)
	}
	row := list.Rows[0]
	if row.Host != "portal.c1.test" || row.IP != testPortalIP || row.UserAgent != "test" ||
		row.AuthMethod != model.PortalAuthPassword || len(row.IDPrefix) != 8 {
		t.Fatalf("row: %+v", row)
	}
	var stored database.PortalSession
	if err := f.db.Where("user_id = ?", alice.String()).Where("stage = ?", model.PortalStageFull).First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{token, HashPortalToken(token), stored.ID.String()} {
		if strings.Contains(string(out), secret) {
			t.Fatalf("the list holds %q: %s", secret, out)
		}
	}
	if ev := auditEventsNamed(t, f.audit.String(), "CompanyAdmin.ListSessions"); len(ev) != 1 || ev[0]["result"] != AuditResultSuccess {
		t.Fatalf("the list must be audited: %v", ev)
	}
	// the user through another company is not found
	if _, err := f.admins.ListSessions(f.ctx, f.session, &f.c2, &alice, &vo.QueryArgs{Limit: 10}); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("other company: want not found, got %v", err)
	}
	// a company admin session is refused
	if _, err := f.admins.ListSessions(f.ctx, sessionWithRole(data.RoleCompanyUser), &f.c1, &alice, &vo.QueryArgs{Limit: 10}); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("company admin session: want refused, got %v", err)
	}
}

// TestCompanyAdminActions checks the account actions change the stored user
// and end its portal sessions where they should
func TestCompanyAdminActions(t *testing.T) {
	f := newPortalFixture(t)
	alice, _ := f.createAdmin(f.c1, "alice", false)

	f.db.Model(&database.User{}).Where("id = ?", alice.String()).Updates(map[string]any{
		"failed_logins": 7, "require_password_renew": false, "totp_enabled": true, "totp_secret": "s", "sso_id": "ext",
	})
	given := mustPassword(t, "a given temporary password")
	shown, err := f.admins.ResetPassword(f.ctx, f.session, &f.c1, &alice, &CompanyAdminPasswordRequest{Password: given})
	if err != nil || shown != "" {
		t.Fatalf("reset with a given password: %q %v", shown, err)
	}
	row := f.storedUser(alice)
	if !row.RequirePasswordRenew || row.FailedLogins != 0 {
		t.Fatalf("reset must require renew and clear the lockout, got %+v", row)
	}
	if !f.sessions.expiredUser(alice) {
		t.Fatal("a password reset must end the portal sessions")
	}
	if shown, err := f.admins.ResetPassword(f.ctx, f.session, &f.c1, &alice, nil); err != nil || shown == "" {
		t.Fatalf("reset without a password must return a made one: %v", err)
	}

	if err := f.admins.ResetTOTP(f.ctx, f.session, &f.c1, &alice); err != nil {
		t.Fatalf("totp reset: %v", err)
	}
	if row := f.storedUser(alice); row.TOTPEnabled || row.TOTPSecret != "" {
		t.Fatalf("totp must be removed, got %+v", row)
	}
	if err := f.admins.UnlinkSSO(f.ctx, f.session, &f.c1, &alice); err != nil {
		t.Fatalf("sso unlink: %v", err)
	}
	if row := f.storedUser(alice); row.SSOID != "" {
		t.Fatalf("sso link must be cleared, got %q", row.SSOID)
	}
	f.db.Model(&database.User{}).Where("id = ?", alice.String()).Update("failed_logins", 9)
	if err := f.admins.Unlock(f.ctx, f.session, &f.c1, &alice); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	if row := f.storedUser(alice); row.FailedLogins != 0 || row.LockedUntil != nil {
		t.Fatalf("unlock must clear the lockout, got %+v", row)
	}
	if err := f.admins.Update(f.ctx, f.session, &f.c1, &alice, &CompanyAdminUpdateRequest{
		Name: vo.NewUserFullnameMust("Alice Two"),
	}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if row := f.storedUser(alice); row.Name != "Alice Two" {
		t.Fatalf("update: got %q", row.Name)
	}

	if err := f.admins.Delete(f.ctx, f.session, &f.c1, &alice); err != nil {
		t.Fatalf("delete: %v", err)
	}
	row = f.storedUser(alice)
	if !row.DeletedAt.Valid || row.CompanyID != nil || row.Username == "alice" {
		t.Fatalf("delete must remove, detach and free the name, got %+v", row)
	}
	// the name can be used again
	f.createAdmin(f.c2, "alice", false)
	for _, event := range []string{"ResetPassword", "ResetTOTP", "UnlinkSSO", "Unlock", "Update", "Delete"} {
		if !strings.Contains(f.audit.String(), "CompanyAdmin."+event) {
			t.Errorf("%s must be audited", event)
		}
	}
	if strings.Contains(f.audit.String(), "a given temporary password") {
		t.Fatal("the audit log must not hold passwords")
	}
}
