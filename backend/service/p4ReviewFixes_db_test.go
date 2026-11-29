package service

import (
	"errors"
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
	"github.com/phishingclub/phishingclub/utils"
	"github.com/phishingclub/phishingclub/vo"
	"github.com/pquerna/otp/totp"
	"go.uber.org/zap"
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

// TestExpireAllAndStillValid ends every session of a user in one statement
// and checks a stream session sees it, and that an API key session holds
// only while the key does
func TestExpireAllAndStillValid(t *testing.T) {
	f := newLoginAuditFixture(t)
	f.sessions.UserRepository = f.users.UserRepository
	a := f.insertSession(f.adminID, "198.51.100.1")
	b := f.insertSession(f.adminID, "198.51.100.2")
	stream := &model.Session{ID: a}
	if ok, err := f.sessions.StillValid(f.ctx, stream, ""); err != nil || !ok {
		t.Fatalf("live session: %v %v", ok, err)
	}
	if err := f.sessions.ExpireAllByUserID(f.ctx, f.fixtureUserSession(), &f.adminID); err != nil {
		t.Fatalf("expire all: %v", err)
	}
	if ok, _ := f.sessions.StillValid(f.ctx, stream, ""); ok {
		t.Fatal("a stream kept an expired session")
	}
	if ok, _ := f.sessions.SessionRepository.IsLiveByID(f.ctx, b); ok {
		t.Fatal("expire all left a session")
	}
	ev := f.events("Session.ExpireAllByUserID")
	if len(ev) != 1 || details(ev[0])["expiredSessions"] != float64(2) {
		t.Fatalf("expire all event: %v", ev)
	}
	// a session of a deleted user does not hold
	c := f.insertSession(f.adminID, "198.51.100.4")
	if ok, _ := f.sessions.StillValid(f.ctx, &model.Session{ID: c}, ""); !ok {
		t.Fatal("a new session is not live")
	}
	if err := f.db.Where("id = ?", f.adminID.String()).Delete(&database.User{}).Error; err != nil {
		t.Fatalf("delete user: %v", err)
	}
	if ok, _ := f.sessions.StillValid(f.ctx, &model.Session{ID: c}, ""); ok {
		t.Fatal("a session of a deleted user kept a stream")
	}
	if err := f.db.Unscoped().Model(&database.User{}).Where("id = ?", f.adminID.String()).
		Update("deleted_at", nil).Error; err != nil {
		t.Fatalf("restore user: %v", err)
	}
	// an API key session
	if err := f.users.UserRepository.UpsertAPIKey(f.ctx, &f.adminID, "the-api-key"); err != nil {
		t.Fatalf("api key: %v", err)
	}
	api := &model.Session{IsAPITokenRequest: true, User: &model.User{ID: nullable.NewNullableWithValue(f.adminID)}}
	if ok, err := f.sessions.StillValid(f.ctx, api, "the-api-key"); err != nil || !ok {
		t.Fatalf("api key session: %v %v", ok, err)
	}
	if ok, _ := f.sessions.StillValid(f.ctx, api, "another-key"); ok {
		t.Fatal("a wrong key kept the stream")
	}
	if err := f.users.UserRepository.RemoveAPIKey(f.ctx, &f.adminID); err != nil {
		t.Fatalf("remove api key: %v", err)
	}
	if ok, _ := f.sessions.StillValid(f.ctx, api, "the-api-key"); ok {
		t.Fatal("a removed key kept the stream")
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

// TestHandleLateEvents runs the late event sweep over an anonymized campaign
// with an event that still names a person: the event is moved off the person,
// the proxy sessions of the campaign end, one audit event is written, and a
// run within lateEventsEvery does nothing
func TestHandleLateEvents(t *testing.T) {
	f := newCloseReportSkipFixture(t)
	if err := f.db.AutoMigrate(&database.CampaignRecipient{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sessions := NewProxySessionManager(f.svc.Common)
	f.svc.ProxySessionManager = sessions
	campaignID := f.campaign(false)
	if err := f.svc.CampaignRepository.AddAnonymizedAt(f.ctx, &campaignID); err != nil {
		t.Fatalf("anonymize: %v", err)
	}
	recipientID, eventID := uuid.New(), uuid.New()
	now := utils.NowRFC3339UTC()
	if err := f.db.Model(&database.CampaignEvent{}).Create(map[string]any{
		"id": uuid.New().String(), "created_at": now, "updated_at": now,
		"campaign_id": campaignID.String(), "event_id": eventID.String(),
		"recipient_id": recipientID.String(), "ip_address": "198.51.100.9", "data": "secret", "metadata": "",
	}).Error; err != nil {
		t.Fatalf("event: %v", err)
	}
	sessions.StoreSession("s1", &ProxySession{ID: "s1", CampaignID: &campaignID, RecipientID: &recipientID})
	system, err := model.NewSystemSession()
	if err != nil {
		t.Fatalf("system session: %v", err)
	}
	if err := f.svc.HandleLateEvents(f.ctx, system); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	var left int64
	if err := f.db.Model(&database.CampaignEvent{}).
		Where("campaign_id = ? AND (recipient_id IS NOT NULL OR ip_address IS NOT NULL)", campaignID).
		Count(&left).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if left != 0 {
		t.Fatalf("%d events still identify the person", left)
	}
	if _, ok := sessions.GetSession("s1"); ok {
		t.Fatal("the proxy session of the anonymized campaign stayed")
	}
	if n := strings.Count(f.audit.String(), "Campaign.HandleLateEvents"); n != 1 {
		t.Fatalf("sweep audit events %d, want 1", n)
	}
	// a second run right after is skipped
	if err := f.db.Model(&database.CampaignEvent{}).Where("campaign_id = ?", campaignID).
		Update("recipient_id", recipientID.String()).Error; err != nil {
		t.Fatalf("relink: %v", err)
	}
	if err := f.svc.HandleLateEvents(f.ctx, system); err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if err := f.db.Model(&database.CampaignEvent{}).
		Where("campaign_id = ? AND recipient_id IS NOT NULL", campaignID).Count(&left).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if left != 1 {
		t.Fatal("a sweep ran again within its interval")
	}
}

// TestProxySessionClears ends the sessions of one campaign and of one person
// and keeps the others
func TestProxySessionClears(t *testing.T) {
	m := NewProxySessionManager(Common{Logger: zap.NewNop().Sugar()})
	c1, c2, r1, r2 := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	m.StoreSession("a", &ProxySession{ID: "a", CampaignID: &c1, RecipientID: &r1})
	m.StoreSession("b", &ProxySession{ID: "b", CampaignID: &c2, RecipientID: &r1})
	m.StoreSession("c", &ProxySession{ID: "c", CampaignID: &c2, RecipientID: &r2})
	if n := m.ClearSessionsForCampaign(c1); n != 1 {
		t.Fatalf("campaign clear %d, want 1", n)
	}
	if n := m.ClearSessionsForRecipient(r1); n != 1 {
		t.Fatalf("recipient clear %d, want 1", n)
	}
	if _, ok := m.GetSession("c"); !ok {
		t.Fatal("an unrelated session ended")
	}
	ids := m.SessionCampaignIDs()
	if _, ok := ids[c2]; !ok || len(ids) != 1 {
		t.Fatalf("session campaigns %v", ids)
	}
	if n := m.ClearSessionsForCampaigns(ids); n != 1 {
		t.Fatalf("campaigns clear %d, want 1", n)
	}
}
