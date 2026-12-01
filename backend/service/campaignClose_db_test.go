package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/utils"
	"gorm.io/gorm"
)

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
	// a session without the permission is refused and audited as denied
	if err := f.svc.HandleLateEvents(f.ctx, unauthorizedSession(t)); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("unauthorized sweep: %v", err)
	}
	if n := strings.Count(f.audit.String(), `"result":"denied"`); n != 1 {
		t.Fatalf("denied audit events %d, want 1", n)
	}
}

// TestAnonymizeAfterOtherClose closes the campaign right after the anonymize
// read it as open, as a close task or a second click would: the anonymize
// takes the campaign as closed and goes on
func TestAnonymizeAfterOtherClose(t *testing.T) {
	p := newProgramServiceTest(t)
	session := authorizedSession(t)
	svc := p.svc.CampaignService
	open := anonCampaign(p, nil)
	fired := false
	const name = "test:close_after_read"
	err := p.db.Callback().Query().After("gorm:query").Register(name, func(tx *gorm.DB) {
		if fired || tx.Statement.Table != database.CAMPAIGN_TABLE {
			return
		}
		fired = true
		if err := p.db.Session(&gorm.Session{NewDB: true}).
			Model(&database.Campaign{}).
			Where("id = ?", open).
			Update("closed_at", ago(time.Second)).Error; err != nil {
			t.Errorf("close: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	t.Cleanup(func() { _ = p.db.Callback().Query().Remove(name) })
	if err := svc.AnonymizeByID(p.ctx, session, &open); err != nil {
		t.Fatalf("anonymize after another close: %v", err)
	}
	if !fired {
		t.Fatal("the campaign was not closed in between")
	}
	if row := storedCampaign(p, open); row.AnonymizedAt == nil {
		t.Fatal("the campaign was not anonymized")
	}
}

// TestAlreadyClosedIsDone checks a sender close that lost to another close
// reports nothing, while other errors stay
func TestAlreadyClosedIsDone(t *testing.T) {
	if err := alreadyClosedIsDone(errs.Wrap(errs.ErrCampaignAlreadyClosed)); err != nil {
		t.Fatalf("already closed: %v", err)
	}
	if err := alreadyClosedIsDone(nil); err != nil {
		t.Fatalf("nil: %v", err)
	}
	other := errors.New("other")
	if err := alreadyClosedIsDone(other); !errors.Is(err, other) {
		t.Fatalf("other error lost: %v", err)
	}
}
