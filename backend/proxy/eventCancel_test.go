package proxy

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/cache"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/service"
	"go.uber.org/zap"
)

// TestVisitEventsSavedWhenRequestCancelled checks the page, deny and
// evasion visit events are saved when the browser has cancelled the request
func TestVisitEventsSavedWhenRequestCancelled(t *testing.T) {
	for _, name := range []string{
		data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ,
		data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED,
		data.EVENT_CAMPAIGN_RECIPIENT_BEFORE_PAGE_VISITED,
		data.EVENT_CAMPAIGN_RECIPIENT_AFTER_PAGE_VISITED,
		data.EVENT_CAMPAIGN_RECIPIENT_DENY_PAGE_VISITED,
		data.EVENT_CAMPAIGN_RECIPIENT_EVASION_PAGE_VISITED,
	} {
		if cache.EventIDByName[name] == nil {
			id := uuid.New()
			cache.EventIDByName[name] = &id
		}
		cache.EventNameByID[cache.EventIDByName[name].String()] = name
	}
	f := newUnlinkedProxyFixture(t)
	log := zap.NewNop().Sugar()
	f.handler.SessionManager = service.NewProxySessionManager(service.Common{Logger: log})
	f.handler.CampaignService.CampaignRepository = &repository.Campaign{DB: f.db}
	campaignID := f.campaign(nil, false)
	sendID := f.send(campaignID, true)

	req := f.request(sendID)
	reqCtx, err := f.handler.initializeRequestContext(context.Background(), req, f.domain)
	if err != nil || reqCtx == nil {
		t.Fatalf("initialize: %+v %v", reqCtx, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelled := req.WithContext(ctx)

	count := func(name string) int64 {
		t.Helper()
		var n int64
		if err := f.db.Model(&database.CampaignEvent{}).
			Where("campaign_id = ? AND event_id = ?", campaignID, cache.EventIDByName[name]).
			Count(&n).Error; err != nil {
			t.Fatalf("count %s: %v", name, err)
		}
		return n
	}

	f.handler.registerDenyPageVisitEventDirect(cancelled, reqCtx)
	if n := count(data.EVENT_CAMPAIGN_RECIPIENT_DENY_PAGE_VISITED); n != 1 {
		t.Fatalf("deny visit events %d, want 1", n)
	}
	f.handler.registerEvasionPageVisitEventDirect(cancelled, reqCtx)
	if n := count(data.EVENT_CAMPAIGN_RECIPIENT_EVASION_PAGE_VISITED); n != 1 {
		t.Fatalf("evasion visit events %d, want 1", n)
	}

	session := &service.ProxySession{
		ID: "s1", CampaignRecipientID: &sendID, CampaignID: &campaignID,
		RecipientID: reqCtx.RecipientID, Campaign: reqCtx.Campaign,
		CampaignTemplateID: &f.templateID,
	}
	f.handler.registerPageVisitEvent(cancelled, session)
	if n := count(data.EVENT_CAMPAIGN_RECIPIENT_MESSAGE_READ); n != 1 {
		t.Fatalf("synthetic read events %d, want 1", n)
	}
	if n := count(data.EVENT_CAMPAIGN_RECIPIENT_PAGE_VISITED) + count(data.EVENT_CAMPAIGN_RECIPIENT_BEFORE_PAGE_VISITED); n != 1 {
		t.Fatalf("page visit events %d, want 1", n)
	}
}
