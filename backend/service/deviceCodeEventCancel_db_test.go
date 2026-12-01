package service

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/cache"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"go.uber.org/zap"
)

// TestDeviceCodeEventSavedWhenRequestCancelled checks the device code event
// is saved when the page request that made the code was cancelled
func TestDeviceCodeEventSavedWhenRequestCancelled(t *testing.T) {
	campaignSvc, db := newPauseResumeService(t)
	if cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_INFO] == nil {
		id := uuid.New()
		cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_INFO] = &id
	}
	campaignID := seedCampaign(t, db, nil, nil, nil, nil)
	recipientID := uuid.New()
	svc := &MicrosoftDeviceCode{
		Common:                      Common{Logger: zap.NewNop().Sugar()},
		CampaignRepository:          campaignSvc.CampaignRepository,
		CampaignRecipientRepository: campaignSvc.CampaignRecipientRepository,
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	svc.saveDeviceCodeCreatedEvent(ctx, &campaignID, &recipientID, "ABCD", "https://example.com/device", "")
	var n int64
	if err := db.Model(&database.CampaignEvent{}).Where("campaign_id = ?", campaignID).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("device code events %d, want 1", n)
	}
}
