package repository

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/utils"
)

// TestLateEventSweep checks the backstop writes for an anonymized campaign
// and for a closed campaign whose data was anonymized after the close, and
// leaves an open campaign and older events alone
func TestLateEventSweep(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	repo := &Campaign{DB: db}
	eventID := ptrUUID()
	anon, data, open := ptrUUID(), ptrUUID(), ptrUUID()
	for _, id := range []*uuid.UUID{anon, data, open} {
		createHiddenCampaign(t, db, id, nil)
	}
	closedAt := time.Now().Add(-time.Hour).UTC()
	if err := db.Model(&database.Campaign{}).Where("id IN ?", []string{anon.String(), data.String()}).
		Update("closed_at", utils.RFC3339UTC(closedAt)).Error; err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := repo.AddAnonymizedAt(ctx, anon); err != nil {
		t.Fatalf("anonymize: %v", err)
	}
	if err := repo.AddDataAnonymizedAt(ctx, data); err != nil {
		t.Fatalf("data anonymize: %v", err)
	}
	// an event older than the window is not read
	old := addEventFor(t, db, anon, ptrUUID(), eventID)
	if err := db.Model(&database.CampaignEvent{}).Where("id = ?", old).
		Update("created_at", utils.RFC3339UTC(time.Now().Add(-2*time.Hour))).Error; err != nil {
		t.Fatalf("age event: %v", err)
	}
	for _, id := range []*uuid.UUID{anon, data, open} {
		addEventFor(t, db, id, ptrUUID(), eventID)
	}
	since := time.Now().Add(-15 * time.Minute)
	campaigns, err := repo.GetLateEventCampaigns(ctx, since)
	if err != nil {
		t.Fatalf("campaigns: %v", err)
	}
	found := map[uuid.UUID]LateEventCampaign{}
	for _, c := range campaigns {
		found[*c.ID] = c
	}
	if _, ok := found[*open]; ok || len(found) != 2 {
		t.Fatalf("campaigns %v, want the anonymized and the data anonymized", found)
	}
	if found[*anon].AnonymizedAt == nil || found[*data].DataAnonymizedAt == nil || found[*data].ClosedAt == nil {
		t.Fatalf("campaign state not read: %+v", found)
	}
	if n, err := repo.AnonymizeLateEvents(ctx, anon, since); err != nil || n != 1 {
		t.Fatalf("anonymize late events: %d %v", n, err)
	}
	if n, err := repo.ScrubLateEvents(ctx, data, since); err != nil || n != 1 {
		t.Fatalf("scrub late events: %d %v", n, err)
	}
	// a second run finds nothing left
	if n, _ := repo.AnonymizeLateEvents(ctx, anon, since); n != 0 {
		t.Fatalf("second run wrote %d", n)
	}
	if n, _ := repo.ScrubLateEvents(ctx, data, since); n != 0 {
		t.Fatalf("second scrub wrote %d", n)
	}
	if n := eventsLeftWith(t, db, anon, "recipient_id"); n != 1 {
		t.Fatalf("anonymized campaign events with a person %d, want only the old one", n)
	}
	if n := eventsLeftWith(t, db, data, "ip_address"); n != 0 {
		t.Fatalf("data anonymized campaign events with an IP %d", n)
	}
	if n := eventsLeftWith(t, db, data, "recipient_id"); n != 1 {
		t.Fatalf("the data scrub must keep the person")
	}
	if n := eventsLeftWith(t, db, open, "ip_address"); n != 1 {
		t.Fatalf("an open campaign was changed")
	}
	ended, err := repo.EndedCampaignIDs(ctx, []uuid.UUID{*anon, *data, *open, uuid.New()})
	if err != nil {
		t.Fatalf("ended: %v", err)
	}
	if _, ok := ended[*open]; ok || len(ended) != 3 {
		t.Fatalf("ended %v, want the closed, the anonymized and the missing", ended)
	}
}
