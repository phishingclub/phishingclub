package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/vo"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"gorm.io/gorm"
)

func TestOAuthExchangeAudit(t *testing.T) {
	f := newDomainFixture(t)
	logger, buf := bufferLogger(zapcore.InfoLevel)
	f.oauth.AuditLogger = logger
	if err := f.db.AutoMigrate(&database.OAuthProvider{}); err != nil {
		t.Fatal(err)
	}
	f.oauth.OAuthProviderRepository = &repository.OAuthProvider{DB: f.db}
	repo := f.oauth.OAuthStateRepository
	providerID := uuid.New()
	insert := func(token string, expires time.Time) uuid.UUID {
		id, err := repo.Insert(f.ctx, &model.OAuthState{
			StateToken:      nullable.NewNullableWithValue(*vo.NewString255Must(token)),
			OAuthProviderID: nullable.NewNullableWithValue(providerID),
			ExpiresAt:       &expires,
		})
		if err != nil {
			t.Fatalf("insert: %v", err)
		}
		return *id
	}
	ip := "203.0.113.31"

	// unknown state, no event
	if _, err := f.oauth.ExchangeCodeForTokens(f.ctx, nil, "no-such-state", "secret-code-1", "https://cb", ip); err == nil {
		t.Fatal("expected unknown state to fail")
	}
	// used state
	used := insert("used-state", time.Now().Add(time.Minute))
	if err := repo.MarkAsUsed(f.ctx, used); err != nil {
		t.Fatal(err)
	}
	_, _ = f.oauth.ExchangeCodeForTokens(f.ctx, nil, "used-state", "secret-code-2", "https://cb", ip)
	// expired state
	insert("expired-state", time.Now().Add(-time.Minute))
	_, _ = f.oauth.ExchangeCodeForTokens(f.ctx, nil, "expired-state", "secret-code-3", "https://cb", ip)
	// valid state, the provider is not stored so the exchange fails
	insert("good-state", time.Now().Add(time.Minute))
	if _, err := f.oauth.ExchangeCodeForTokens(f.ctx, nil, "good-state", "secret-code-4", "https://cb", ip); err == nil {
		t.Fatal("expected the exchange to fail without a provider")
	}

	ev := auditEventsNamed(t, buf.String(), "OAuthProvider.ExchangeCodeForTokens")
	if len(ev) != 3 {
		t.Fatalf("expected 3 events (unknown state writes none), got %d: %v", len(ev), ev)
	}
	want := []struct{ result, reason string }{
		{"denied", "stateUsed"},
		{"denied", "stateExpired"},
		{"failed", ""},
	}
	for i, w := range want {
		d, _ := ev[i]["details"].(map[string]any)
		if ev[i]["result"] != w.result || ev[i]["ip"] != ip || d["id"] != providerID.String() ||
			(w.reason != "" && d["reason"] != w.reason) {
			t.Errorf("event %d: %v", i, ev[i])
		}
	}
	if strings.Contains(buf.String(), "secret-code") || strings.Contains(buf.String(), "good-state") {
		t.Fatal("an authorization code or state token reached the audit log")
	}
}

// TestOAuthExchangeRefusesReplay checks a used or expired state never reaches
// the token exchange, and that the status the admin page polls reflects it (13)
func TestOAuthExchangeRefusesReplay(t *testing.T) {
	f := newDomainFixture(t)
	repo := f.oauth.OAuthStateRepository
	providerID := uuid.New()

	insert := func(token string, expires time.Time) uuid.UUID {
		id, err := repo.Insert(f.ctx, &model.OAuthState{
			StateToken:      nullable.NewNullableWithValue(*vo.NewString255Must(token)),
			OAuthProviderID: nullable.NewNullableWithValue(providerID),
			ExpiresAt:       &expires,
		})
		if err != nil {
			t.Fatalf("insert: %v", err)
		}
		return *id
	}

	// already claimed by another callback
	usedID := insert("used-state", time.Now().Add(time.Minute))
	if err := repo.MarkAsUsed(f.ctx, usedID); err != nil {
		t.Fatalf("claim: %v", err)
	}
	gotID, err := f.oauth.ExchangeCodeForTokens(f.ctx, nil, "used-state", "code", "https://cb", "203.0.113.30")
	if err == nil {
		t.Fatal("expected replayed state to be refused")
	}
	if gotID != uuid.Nil {
		t.Fatalf("replay returned provider id %v, want nil", gotID)
	}

	// expired: refused and recorded as failed
	insert("expired-state", time.Now().Add(-time.Minute))
	gotID, err = f.oauth.ExchangeCodeForTokens(f.ctx, nil, "expired-state", "code", "https://cb", "203.0.113.30")
	if err == nil {
		t.Fatal("expected expired state to be refused")
	}
	if gotID != providerID {
		t.Fatalf("expired returned provider id %v, want %v", gotID, providerID)
	}
	status, err := f.oauth.GetAuthorizationStatus(f.ctx, f.session, &providerID, "expired-state")
	if err != nil || status != "failed" {
		t.Fatalf("expired status = %q, %v, want failed", status, err)
	}

	// provider error
	insert("error-state", time.Now().Add(time.Minute))
	status, _ = f.oauth.GetAuthorizationStatus(f.ctx, f.session, &providerID, "error-state")
	if status != "pending" {
		t.Fatalf("status before callback = %q, want pending", status)
	}
	if got := f.oauth.FailAuthorization(f.ctx, "error-state", "providerError", "203.0.113.32"); got != providerID {
		t.Fatalf("fail returned %v, want %v", got, providerID)
	}
	if got := f.oauth.FailAuthorization(f.ctx, "error-state", "providerError", "203.0.113.32"); got != uuid.Nil {
		t.Fatalf("second fail returned %v, want nil", got)
	}
	status, _ = f.oauth.GetAuthorizationStatus(f.ctx, f.session, &providerID, "error-state")
	if status != "failed" {
		t.Fatalf("status after provider error = %q, want failed", status)
	}

	// the state of one provider is not readable through another
	other := uuid.New()
	if _, err := f.oauth.GetAuthorizationStatus(f.ctx, f.session, &other, "error-state"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("other provider err = %v, want not found", err)
	}
	if status, _ := f.oauth.GetAuthorizationStatus(f.ctx, f.session, &providerID, "unknown"); status != "expired" {
		t.Fatalf("unknown state status = %q, want expired", status)
	}
}

func TestOAuthProviderDelete_RefusedWhileAReportingInboxUsesIt(t *testing.T) {
	f := newReportInboxFixture(t)
	provider := uuid.New()
	f.create(&database.OAuthProvider{}, map[string]any{
		"id": provider, "name": "p", "auth_url": "https://a", "token_url": "https://t",
		"scopes": "s", "client_id": "c", "client_secret": "s",
	})
	id := f.inbox(nil, "reports@global.example")
	if err := f.db.Model(&database.ReportInbox{}).Where("id = ?", id).Updates(map[string]any{
		"auth_mode": "delegated", "o_auth_provider_id": provider,
	}).Error; err != nil {
		t.Fatalf("update: %v", err)
	}
	svc := &OAuthProvider{
		Common:                  Common{Logger: zap.NewNop().Sugar()},
		OAuthProviderRepository: &repository.OAuthProvider{DB: f.db},
		ReportInboxRepository:   &repository.ReportInbox{DB: f.db},
	}
	if err := svc.DeleteByID(f.ctx, authorizedSession(t), &provider); !isValidationError(err) {
		t.Fatalf("expected a validation error, got %v", err)
	}
	var n int64
	f.db.Model(&database.OAuthProvider{}).Where("id = ?", provider).Count(&n)
	if n != 1 {
		t.Fatalf("the provider must not be deleted")
	}
}
