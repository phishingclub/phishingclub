package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/utils"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
)

// addEventFor stores a committed event of a person in a campaign with an IP
// address and data, the values an anonymize removes
func addEventFor(t *testing.T, db *gorm.DB, campaignID, recipientID, eventID *uuid.UUID) *uuid.UUID {
	t.Helper()
	id := ptrUUID()
	row := map[string]any{
		"id": id.String(), "created_at": utils.NowRFC3339UTC(), "updated_at": utils.NowRFC3339UTC(),
		"campaign_id": campaignID.String(), "event_id": eventID.String(),
		"recipient_id": recipientID.String(), "ip_address": "198.51.100.9",
		"user_agent": "agent", "data": "secret", "metadata": "{}",
	}
	if err := db.Model(&database.CampaignEvent{}).Create(row).Error; err != nil {
		t.Fatalf("event: %v", err)
	}
	return id
}

// eventsLeftWith counts the events of a campaign that still hold a person or
// an IP address
func eventsLeftWith(t *testing.T, db *gorm.DB, campaignID *uuid.UUID, column string) int64 {
	t.Helper()
	var n int64
	if err := db.Model(&database.CampaignEvent{}).
		Where("campaign_id = ? AND "+column+" IS NOT NULL", campaignID).
		Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

// lateEventWalk is the interleaving of the anonymize walk with a late commit:
// an event insert takes a seq and stays open, a second event with a higher
// seq commits, and the walk runs while the first is still open. The walk
// passes the open seq, so only the wait for the inserts in flight and the
// pass after it reach the event.
func lateEventWalk(t *testing.T, walk func(r *Program, campaignID *uuid.UUID) error) (*gorm.DB, *uuid.UUID) {
	t.Helper()
	db := newProgramTestDB(t)
	camp, eventID := ptrUUID(), ptrUUID()
	createHiddenCampaign(t, db, camp, nil)
	for i := 0; i < 3; i++ {
		addEventFor(t, db, camp, ptrUUID(), eventID)
	}
	late := ptrUUID()
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		// takes the lower seq and holds the event insert lock shared
		addEventFor(t, tx, camp, late, eventID)
		// a higher seq that commits first
		addEventFor(t, db, camp, ptrUUID(), eventID)
		return nil
	}, func() error {
		return walk(&Program{DB: db}, camp)
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	return db, camp
}

// TestMoveEventsToPseudonymsLateCommit checks Anonymize All of a program
// campaign reaches an event that commits after the walk passed its seq
func TestMoveEventsToPseudonymsLateCommit(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db, camp := lateEventWalk(t, func(r *Program, campaignID *uuid.UUID) error {
		return r.MoveEventsToPseudonyms(context.Background(), campaignID)
	})
	if n := eventsLeftWith(t, db, camp, "recipient_id"); n != 0 {
		t.Fatalf("%d events still name a person", n)
	}
	if n := eventsLeftWith(t, db, camp, "ip_address"); n != 0 {
		t.Fatalf("%d events still hold an IP address", n)
	}
}

// TestScrubCampaignEventDataLateCommit is the same for Anonymize Data
func TestScrubCampaignEventDataLateCommit(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db, camp := lateEventWalk(t, func(r *Program, campaignID *uuid.UUID) error {
		return r.ScrubCampaignEventData(context.Background(), campaignID)
	})
	if n := eventsLeftWith(t, db, camp, "ip_address"); n != 0 {
		t.Fatalf("%d events still hold an IP address", n)
	}
	var kept int64
	if err := db.Model(&database.CampaignEvent{}).
		Where("campaign_id = ? AND data <> ?", camp, "anonymized").Count(&kept).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if kept != 0 {
		t.Fatalf("%d events kept their data", kept)
	}
	// the person stays, only the data goes
	if n := eventsLeftWith(t, db, camp, "recipient_id"); n != 5 {
		t.Fatalf("events with a person %d, want 5", n)
	}
}

// TestAnonymizeRowsWaitsForOpenEventInsert closes a campaign and anonymizes
// it while a tracking event that checked the campaign before the close is
// still open: the anonymize waits for it and moves it off the person
func TestAnonymizeRowsWaitsForOpenEventInsert(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newProgramTestDB(t)
	ctx := context.Background()
	camp, recipient, eventID := ptrUUID(), ptrUUID(), ptrUUID()
	createHiddenCampaign(t, db, camp, nil)
	addCampaignRecipient(t, db, camp, recipient, nil, true)
	event := func(tx *gorm.DB) error {
		id := uuid.New()
		return (&Campaign{DB: tx}).SaveEventIfOpen(ctx, &model.CampaignEvent{
			ID: &id, CampaignID: camp, RecipientID: recipient, EventID: eventID,
			IP: vo.NewOptionalString64Must("198.51.100.9"), UserAgent: vo.NewOptionalString255Must("agent"),
			Data: vo.NewOptionalString1MBMust("secret"), Metadata: vo.NewEmptyOptionalString1MB(),
		})
	}
	err := whileHeld(t, db, event, func() error {
		if err := (&Campaign{DB: db}).SetClosedAtByID(ctx, camp, time.Now()); err != nil {
			return err
		}
		return (&CampaignRecipient{DB: db}).AnonymizeRowsOfCampaign(ctx, camp)
	})
	if err != nil {
		t.Fatalf("close and anonymize: %v", err)
	}
	if n := eventsLeftWith(t, db, camp, "recipient_id"); n != 0 {
		t.Fatalf("%d events still name a person", n)
	}
}

// TestSaveEventIfOpen saves a tracking event of an open campaign and refuses
// one of a closed or anonymized campaign, which then has no event
func TestSaveEventIfOpen(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	repo := &Campaign{DB: db}
	save := func(camp *uuid.UUID) error {
		id := uuid.New()
		return repo.SaveEventIfOpen(ctx, &model.CampaignEvent{
			ID: &id, CampaignID: camp, RecipientID: ptrUUID(), EventID: ptrUUID(),
			IP: vo.NewOptionalString64Must(""), UserAgent: vo.NewOptionalString255Must(""),
			Data: vo.NewEmptyOptionalString1MB(),
		})
	}
	open, closed, anonymized := ptrUUID(), ptrUUID(), ptrUUID()
	for _, id := range []*uuid.UUID{open, closed, anonymized} {
		createHiddenCampaign(t, db, id, nil)
	}
	if err := repo.SetClosedAtByID(ctx, closed, time.Now()); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := repo.AddAnonymizedAt(ctx, anonymized); err != nil {
		t.Fatalf("anonymize: %v", err)
	}
	if err := save(open); err != nil {
		t.Fatalf("open campaign: %v", err)
	}
	for _, id := range []*uuid.UUID{closed, anonymized} {
		if err := save(id); !errors.Is(err, ErrEventCampaignClosed) {
			t.Fatalf("closed campaign: %v", err)
		}
		if n := countWhere(t, db, &database.CampaignEvent{}, "campaign_id", id); n != 0 {
			t.Fatalf("a refused event was kept: %d", n)
		}
	}
	if n := countWhere(t, db, &database.CampaignEvent{}, "campaign_id", open); n != 1 {
		t.Fatalf("open campaign events %d, want 1", n)
	}
}

// TestSetClosedAtByIDOnce closes a campaign twice: the second close writes
// nothing and says the campaign is closed, also when it waited for the first
func TestSetClosedAtByIDOnce(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	repo := &Campaign{DB: db}
	camp := ptrUUID()
	createHiddenCampaign(t, db, camp, nil)
	if err := repo.SetClosedAtByID(ctx, camp, time.Now()); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := repo.SetClosedAtByID(ctx, camp, time.Now()); !errors.Is(err, errs.ErrCampaignAlreadyClosed) {
		t.Fatalf("second close: %v", err)
	}
	if testdb.IsPostgres() {
		other := ptrUUID()
		createHiddenCampaign(t, db, other, nil)
		err := whileHeld(t, db, func(tx *gorm.DB) error {
			return (&Campaign{DB: tx}).SetClosedAtByID(ctx, other, time.Now())
		}, func() error {
			return repo.SetClosedAtByID(ctx, other, time.Now())
		})
		if !errors.Is(err, errs.ErrCampaignAlreadyClosed) {
			t.Fatalf("close that waited: %v", err)
		}
	}
}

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

// TestRecipientEventsWaitForOpenEventInsert anonymizes the events of a person
// while an event insert of that person is open: the anonymize waits for it
// on postgres and the event no longer names the person
func TestRecipientEventsWaitForOpenEventInsert(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newProgramTestDB(t)
	ctx := context.Background()
	camp, recipient, eventID := ptrUUID(), ptrUUID(), ptrUUID()
	createHiddenCampaign(t, db, camp, nil)
	addCampaignRecipient(t, db, camp, recipient, nil, true)
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		addEventFor(t, tx, camp, recipient, eventID)
		return nil
	}, func() error {
		return (&Campaign{DB: db}).AnonymizeCampaignEventsByRecipientID(ctx, recipient, ptrUUID())
	})
	if err != nil {
		t.Fatalf("anonymize: %v", err)
	}
	if n := eventsLeftWith(t, db, camp, "recipient_id"); n != 0 {
		t.Fatalf("%d events still name the person", n)
	}
}

// TestAnonymizeLateEventsOfRecipient adds an event of a person after the
// event anonymize of a recipient delete: the late pass moves it off the
// person on postgres and sends no statement on sqlite
func TestAnonymizeLateEventsOfRecipient(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	camp, recipient, eventID := ptrUUID(), ptrUUID(), ptrUUID()
	createHiddenCampaign(t, db, camp, nil)
	addCampaignRecipient(t, db, camp, recipient, nil, true)
	repo := &Campaign{DB: db}
	if err := repo.AnonymizeCampaignEventsByRecipientID(ctx, recipient, ptrUUID()); err != nil {
		t.Fatalf("anonymize: %v", err)
	}
	addEventFor(t, db, camp, recipient, eventID)
	if err := repo.AnonymizeLateEventsOfRecipient(ctx, recipient, ptrUUID()); err != nil {
		t.Fatalf("late pass: %v", err)
	}
	want := int64(1)
	if testdb.IsPostgres() {
		want = 0
	}
	if n := eventsLeftWith(t, db, camp, "recipient_id"); n != want {
		t.Fatalf("%d events name the person, want %d", n, want)
	}
}
