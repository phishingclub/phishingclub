package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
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

// TestReconcileWaitsForProgramPause runs the pause backstop while a pause of
// the program is open: the resume of a paused hidden campaign waits for the
// pause and then leaves the campaign paused
func TestReconcileWaitsForProgramPause(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newProgramTestDB(t)
	ctx := context.Background()
	program := createProgram(t, db, "p", nil)
	camp := ptrUUID()
	createHiddenCampaign(t, db, camp, program)
	if err := db.Model(&database.Campaign{}).Where("id = ?", camp).
		Update("paused_at", utils.NowRFC3339UTC()).Error; err != nil {
		t.Fatalf("pause campaign: %v", err)
	}
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		return (&Program{DB: tx}).SetFieldsAndCampaignPause(ctx, program, map[string]any{"paused_at": utils.NowRFC3339UTC()}, true)
	}, func() error {
		_, err := (&Program{DB: db}).ReconcileCampaignPause(ctx)
		return err
	})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	var row database.Campaign
	if err := db.Where("id = ?", camp).First(&row).Error; err != nil {
		t.Fatalf("read campaign: %v", err)
	}
	if row.PausedAt == nil {
		t.Fatal("the backstop resumed a campaign of a program paused at the same time")
	}
}

// TestCampaignDeleteLockWaitBounded deletes a campaign whose row another
// transaction holds and does not let go: the delete gives up with a lock
// timeout instead of waiting, and the campaign is kept
func TestCampaignDeleteLockWaitBounded(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newTxAuditDB(t)
	ctx := context.Background()
	camp := ptrUUID()
	if err := db.Create(&database.Campaign{ID: camp, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "c"}).Error; err != nil {
		t.Fatalf("campaign: %v", err)
	}
	tx := db.Begin()
	defer tx.Rollback()
	if _, err := lockRowForWrite(tx, &database.Campaign{}, camp); err != nil {
		t.Fatalf("hold: %v", err)
	}
	start := time.Now()
	err := (&Campaign{DB: db}).DeleteByID(ctx, camp)
	if !isLockNotAvailable(err) {
		t.Fatalf("delete: %v, want a lock timeout", err)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Fatalf("delete waited %s", took)
	}
	tx.Rollback()
	if n := countWhere(t, db, &database.Campaign{}, "id", camp); n != 1 {
		t.Fatalf("campaign rows %d, want 1", n)
	}
}

// campaignAllowDenyIDs returns the lists of a campaign, sorted
func campaignAllowDenyIDs(t *testing.T, db *gorm.DB, camp *uuid.UUID) []string {
	t.Helper()
	var ids []string
	if err := db.Model(&database.CampaignAllowDeny{}).Where("campaign_id = ?", camp).Pluck("allow_deny_id", &ids).Error; err != nil {
		t.Fatalf("lists: %v", err)
	}
	return sortedStrings(ids)
}

func sortedStrings(in []string) []string {
	out := append([]string{}, in...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// withAllowDeny is a campaign update that sets only the lists
func withAllowDeny(ids ...*uuid.UUID) *model.Campaign {
	return &model.Campaign{AllowDenyIDs: nullable.NewNullableWithValue(ids)}
}

// TestCampaignAllowDenyReplace checks a list write that fails keeps the old
// lists, and on postgres that two edits at once end with one of the two
// sets, never both
func TestCampaignAllowDenyReplace(t *testing.T) {
	db := newTxAuditDB(t)
	if err := db.AutoMigrate(&database.CampaignAllowDeny{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx := context.Background()
	repo := &Campaign{DB: db}
	camp := ptrUUID()
	if err := db.Create(&database.Campaign{ID: camp, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "c"}).Error; err != nil {
		t.Fatalf("campaign: %v", err)
	}
	old, a, b, c := addAllowDeny(t, db), addAllowDeny(t, db), addAllowDeny(t, db), addAllowDeny(t, db)
	if err := repo.UpdateByIDWith(ctx, camp, withAllowDeny(old), nil); err != nil {
		t.Fatalf("seed: %v", err)
	}
	// the same list twice fails on the unique index of the links
	if err := repo.UpdateByIDWith(ctx, camp, withAllowDeny(a, a), nil); err == nil {
		t.Fatal("a duplicate list was stored")
	}
	if got, want := campaignAllowDenyIDs(t, db, camp), sortedIDs(old); !equalStrings(got, want) {
		t.Fatalf("lists after a failed write %v, want %v", got, want)
	}
	if !testdb.IsPostgres() {
		return
	}
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		return (&Campaign{DB: tx}).UpdateByIDWith(ctx, camp, withAllowDeny(a, b), nil)
	}, func() error {
		return repo.UpdateByIDWith(ctx, camp, withAllowDeny(b, c), nil)
	})
	if err != nil {
		t.Fatalf("second edit: %v", err)
	}
	if got, want := campaignAllowDenyIDs(t, db, camp), sortedIDs(b, c); !equalStrings(got, want) {
		t.Fatalf("lists %v, want %v", got, want)
	}
}

// TestAssetDeleteWhileReplaceOpen deletes an asset while a replace of its
// lists is open: the delete waits and removes the asset with every link
func TestAssetDeleteWhileReplaceOpen(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newTxAuditDB(t)
	ctx := context.Background()
	assetID := ptrUUID()
	if err := db.Create(&database.Asset{ID: assetID, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "a", Path: "a.png"}).Error; err != nil {
		t.Fatalf("asset: %v", err)
	}
	list := addAllowDeny(t, db)
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		return (&Asset{DB: tx}).ReplaceAllowDeny(ctx, assetID, []*uuid.UUID{list})
	}, func() error {
		return (&Asset{DB: db}).DeleteByID(ctx, assetID)
	})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if n := countWhere(t, db, &database.Asset{}, "id", assetID); n != 0 {
		t.Fatalf("asset left: %d", n)
	}
	if n := countWhere(t, db, &database.AssetAllowDeny{}, "asset_id", assetID); n != 0 {
		t.Fatalf("links left: %d", n)
	}
}

// TestTemplateDeleteWhileSaveOpen deletes a template while a save that
// writes its language rows is open: no language row is left without its
// template
func TestTemplateDeleteWhileSaveOpen(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newProgramTestDB(t)
	ctx := context.Background()
	templateID := ptrUUID()
	if err := db.Create(&database.CampaignTemplate{ID: templateID, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "t", URLIdentifierID: ptrUUID()}).Error; err != nil {
		t.Fatalf("template: %v", err)
	}
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		// the save locks the template and then writes its language rows
		if _, err := lockRowForWrite(tx, &database.CampaignTemplate{}, templateID); err != nil {
			return err
		}
		return tx.Create(&database.CampaignTemplateLanguage{
			ID: ptrUUID(), CreatedAt: ptrNow(), UpdatedAt: ptrNow(),
			CampaignTemplateID: templateID, Language: "da",
		}).Error
	}, func() error {
		return (&CampaignTemplate{DB: db}).DeleteByID(ctx, templateID)
	})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if n := countWhere(t, db, &database.CampaignTemplateLanguage{}, "campaign_template_id", templateID); n != 0 {
		t.Fatalf("language rows left without their template: %d", n)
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

// TestRunInSerializableTxRefusedInTx checks a serializable transaction is
// refused inside another transaction, where it would run at the outer level
func TestRunInSerializableTxRefusedInTx(t *testing.T) {
	db, _ := newTxTestDB(t)
	ran := false
	err := db.Transaction(func(tx *gorm.DB) error {
		return RunInSerializableTx(context.Background(), tx, func(*gorm.DB) error {
			ran = true
			return nil
		})
	})
	if !errors.Is(err, ErrSerializableInTx) || ran {
		t.Fatalf("nested serializable: %v, ran %v", err, ran)
	}
}
