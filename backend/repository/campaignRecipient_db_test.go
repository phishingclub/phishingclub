package repository

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/cache"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/utils"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// TestCancelOverBindLimit checks Cancel takes more ids than sqlite binds in
// one statement and cancels every row, setting the cancelled notable event
// on the rows not sent
func TestCancelOverBindLimit(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	cancelledID, scheduledID := ptrUUID(), ptrUUID()
	prevCancelled := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_CANCELLED]
	prevScheduled := cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_SCHEDULED]
	cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_CANCELLED] = cancelledID
	cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_SCHEDULED] = scheduledID
	t.Cleanup(func() {
		cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_CANCELLED] = prevCancelled
		cache.EventIDByName[data.EVENT_CAMPAIGN_RECIPIENT_SCHEDULED] = prevScheduled
	})
	camp := ptrUUID()
	ids := addSends(t, db, camp, 32766+50)
	// one row sent, one with a notable event that is kept
	sent, clicked := ids[0], ids[1]
	clickID := ptrUUID()
	db.Model(&database.CampaignRecipient{}).Where("id = ?", sent).Update("sent_at", utils.NowRFC3339UTC())
	db.Model(&database.CampaignRecipient{}).Where("id = ?", clicked).Update("notable_event_id", clickID)
	db.Model(&database.CampaignRecipient{}).Where("id = ?", ids[2]).Update("notable_event_id", scheduledID)

	if err := (&CampaignRecipient{DB: db}).Cancel(ctx, ids); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	var notCancelled, notable int64
	db.Model(&database.CampaignRecipient{}).Where("campaign_id = ? AND cancelled_at IS NULL", camp).Count(&notCancelled)
	db.Model(&database.CampaignRecipient{}).Where("campaign_id = ? AND notable_event_id = ?", camp, cancelledID).Count(&notable)
	if notCancelled != 0 {
		t.Fatalf("%d rows not cancelled", notCancelled)
	}
	if notable != int64(len(ids)-2) {
		t.Fatalf("cancelled notable event on %d rows, want %d", notable, len(ids)-2)
	}
	var kept database.CampaignRecipient
	db.Where("id = ?", clicked).First(&kept)
	if kept.NotableEventID == nil || *kept.NotableEventID != *clickID {
		t.Fatal("a notable event other than scheduled must be kept")
	}
}

// TestPacedUpdateReadsThenWrites checks a paced update reads the rowids of a
// chunk before it writes them, leaves a row another writer changed between
// the read and the write, and walks the unlinked rows of an anonymized
// campaign by rowid over more than one chunk
func TestPacedUpdateReadsThenWrites(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	repo := &CampaignRecipient{DB: db}
	// the rows are read and written by rowid, by id on postgres
	keyWhere := "rowid = ?"
	if testdb.IsPostgres() {
		keyWhere = "id = ?"
	}
	firstKey := func(dest any) (any, bool) {
		switch keys := dest.(type) {
		case *[]int64:
			if len(*keys) > 0 {
				return (*keys)[0], true
			}
		case *[]uuid.UUID:
			if len(*keys) > 0 {
				return (*keys)[0], true
			}
		}
		return nil, false
	}

	// a row sent between the read and the write is not cancelled
	camp := ptrUUID()
	addSends(t, db, camp, ProgramWriteChunk+5)
	var sentMeanwhile any
	once := false
	if err := db.Callback().Query().After("gorm:query").Register("zz_send_meanwhile", func(tx *gorm.DB) {
		key, ok := firstKey(tx.Statement.Dest)
		if once || !ok {
			return
		}
		once = true
		sentMeanwhile = key
		res := db.Session(&gorm.Session{NewDB: true}).Model(&database.CampaignRecipient{}).
			Where(keyWhere, sentMeanwhile).Update("sent_at", utils.NowRFC3339UTC())
		if res.Error != nil || res.RowsAffected != 1 {
			t.Errorf("send meanwhile: %v %d", res.Error, res.RowsAffected)
		}
	}); err != nil {
		t.Fatalf("callback: %v", err)
	}
	members := db.Session(&gorm.Session{NewDB: true}).Model(&database.CampaignRecipient{}).
		Select("recipient_id").Where("campaign_id = ?", camp)
	if err := repo.CancelUnsentOfMembersInCampaign(ctx, camp, members, nil); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if err := db.Callback().Query().Remove("zz_send_meanwhile"); err != nil {
		t.Fatalf("remove callback: %v", err)
	}
	if !once {
		t.Fatal("the rows must be read before the write")
	}
	var sent database.CampaignRecipient
	db.Where(keyWhere, sentMeanwhile).First(&sent)
	if sent.CancelledAt != nil {
		t.Fatalf("a row sent between the read and the write must not be cancelled: sent %v cancelled %v", sent.SentAt, sent.CancelledAt)
	}
	var open int64
	db.Model(&database.CampaignRecipient{}).Where("campaign_id = ? AND sent_at IS NULL AND cancelled_at IS NULL", camp).Count(&open)
	if open != 0 {
		t.Fatalf("%d rows left uncancelled", open)
	}

	// the unlinked rows of an anonymous campaign keep their place in the
	// campaign and recipient index after the write, every one is released
	anon := ptrUUID()
	unlinked := addSends(t, db, anon, 2*ProgramWriteChunk+3)
	if err := db.Model(&database.CampaignRecipient{}).Where("campaign_id = ?", anon).
		Updates(map[string]any{"recipient_id": nil, "anonymized_id": gorm.Expr("id"), "message_id": gorm.Expr("CAST(id AS TEXT)")}).Error; err != nil {
		t.Fatalf("unlink: %v", err)
	}
	if err := repo.AnonymizeRowsOfCampaign(ctx, anon); err != nil {
		t.Fatalf("anonymize: %v", err)
	}
	var kept int64
	db.Model(&database.CampaignRecipient{}).Where("campaign_id = ? AND message_id IS NOT NULL", anon).Count(&kept)
	if kept != 0 || len(unlinked) == 0 {
		t.Fatalf("%d unlinked rows kept their message id", kept)
	}
}

// newPauseTestDB opens a sqlite database with the tables the send batch query
// touches: campaigns, campaign_recipients and recipients (the scim guard
// subquery reads the recipients table).
func newPauseTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "pause.db")
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&database.Campaign{}, &database.CampaignRecipient{}, &database.Recipient{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

// seedSendableRecipient writes a campaign and one recipient row that the send
// batch query should pick up: due in the past, not sent, not cancelled, not
// attempted, not self managed. Times are stored as RFC3339 strings the same way
// production writes them, so the send_at comparison matches.
func seedSendableRecipient(t *testing.T, db *gorm.DB) (campaignID, crID uuid.UUID) {
	t.Helper()
	campaignID = uuid.New()
	crID = uuid.New()
	now := utils.NowRFC3339UTC()
	past := utils.RFC3339UTC(time.Now().Add(-time.Hour))
	if err := db.Model(&database.Campaign{}).Create(map[string]any{
		"id":         campaignID,
		"created_at": now,
		"updated_at": now,
		"name":       "pause test",
	}).Error; err != nil {
		t.Fatalf("seed campaign: %v", err)
	}
	if err := db.Model(&database.CampaignRecipient{}).Create(map[string]any{
		"id":           crID,
		"created_at":   now,
		"updated_at":   now,
		"campaign_id":  campaignID,
		"send_at":      past,
		"self_managed": false,
	}).Error; err != nil {
		t.Fatalf("seed campaign recipient: %v", err)
	}
	return campaignID, crID
}

// A paused campaign must deliver to none of its recipients while a recipient of
// a campaign that is not paused is still delivered. This is the core guarantee
// of pausing: sending stops with no change to the recipient rows.
func TestGetUnsendRecipientsForSending_SkipsPausedCampaign(t *testing.T) {
	db := newPauseTestDB(t)
	campaignID, _ := seedSendableRecipient(t, db)
	cr := &CampaignRecipient{DB: db}
	camp := &Campaign{DB: db}
	ctx := context.Background()

	got, err := cr.GetUnsendRecipientsForSending(ctx, 0, &CampaignRecipientOption{})
	if err != nil {
		t.Fatalf("get unsent (active): %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("active campaign: want 1 sendable recipient, got %d", len(got))
	}

	if err := camp.SetPausedByID(ctx, &campaignID); err != nil {
		t.Fatalf("pause: %v", err)
	}
	got, err = cr.GetUnsendRecipientsForSending(ctx, 0, &CampaignRecipientOption{})
	if err != nil {
		t.Fatalf("get unsent (paused): %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("paused campaign: want 0 sendable recipients, got %d", len(got))
	}

	if err := camp.ClearPausedByID(ctx, &campaignID); err != nil {
		t.Fatalf("resume: %v", err)
	}
	got, err = cr.GetUnsendRecipientsForSending(ctx, 0, &CampaignRecipientOption{})
	if err != nil {
		t.Fatalf("get unsent (resumed): %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("resumed campaign: want 1 sendable recipient, got %d", len(got))
	}
}

// SetSendAtBatch moves recipients' scheduled send times and leaves everything
// else untouched, which is what resume relies on when it re-spreads recipients.
func TestSetSendAtBatch(t *testing.T) {
	db := newPauseTestDB(t)
	_, crID := seedSendableRecipient(t, db)
	cr := &CampaignRecipient{DB: db}
	ctx := context.Background()

	want := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	if err := cr.SetSendAtBatch(ctx, []RecipientSendAt{{ID: &crID, SendAt: want}}); err != nil {
		t.Fatalf("set send at: %v", err)
	}
	var row database.CampaignRecipient
	if err := db.Where("id = ?", crID).First(&row).Error; err != nil {
		t.Fatalf("read back: %v", err)
	}
	if row.SendAt == nil {
		t.Fatalf("send at was not set")
	}
	if !row.SendAt.UTC().Truncate(time.Second).Equal(want) {
		t.Fatalf("send at: want %s, got %s", want, row.SendAt.UTC())
	}
	if row.SentAt != nil {
		t.Fatalf("sent at must stay null")
	}
}

// Resuming an anonymous campaign re-spreads send_at the same way, so the
// reschedule must leave the pseudonym (anonymized_id) and the recipient link
// untouched. If it reassigned the pseudonym the recipient's existing events
// would be orphaned.
func TestSetSendAtBatch_PreservesAnonymizedID(t *testing.T) {
	db := newPauseTestDB(t)
	campaignID := uuid.New()
	crID := uuid.New()
	recipientID := uuid.New()
	anonID := uuid.New()
	now := utils.NowRFC3339UTC()
	past := utils.RFC3339UTC(time.Now().Add(-time.Hour))
	if err := db.Model(&database.Campaign{}).Create(map[string]any{
		"id": campaignID, "created_at": now, "updated_at": now,
		"name": "anon pause test", "is_anonymous": true,
	}).Error; err != nil {
		t.Fatalf("seed campaign: %v", err)
	}
	// an anonymous campaign row holds both recipient_id and anonymized_id while live
	if err := db.Model(&database.CampaignRecipient{}).Create(map[string]any{
		"id": crID, "created_at": now, "updated_at": now,
		"campaign_id": campaignID, "recipient_id": recipientID, "anonymized_id": anonID,
		"send_at": past, "self_managed": false,
	}).Error; err != nil {
		t.Fatalf("seed campaign recipient: %v", err)
	}

	cr := &CampaignRecipient{DB: db}
	if err := cr.SetSendAtBatch(context.Background(), []RecipientSendAt{{ID: &crID, SendAt: time.Now().Add(24 * time.Hour)}}); err != nil {
		t.Fatalf("set send at: %v", err)
	}
	var row database.CampaignRecipient
	if err := db.Where("id = ?", crID).First(&row).Error; err != nil {
		t.Fatalf("read back: %v", err)
	}
	if row.AnonymizedID == nil || *row.AnonymizedID != anonID {
		t.Fatalf("anonymized id changed: want %s, got %v", anonID, row.AnonymizedID)
	}
	if row.RecipientID == nil || *row.RecipientID != recipientID {
		t.Fatalf("recipient id changed: want %s, got %v", recipientID, row.RecipientID)
	}
}

// newClaimTestDB is a program test db with companies, for the delete mark
// guard of the claim
func newClaimTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	return newProgramTestDB(t, testdb.AutoMigrate(&database.Company{}))
}

// addDueSends adds n sends of a new campaign of the company that are due
// now and returns the campaign and the sends
func addDueSends(t *testing.T, db *gorm.DB, companyID *uuid.UUID, n int) (*uuid.UUID, []*uuid.UUID) {
	t.Helper()
	camp := ptrUUID()
	if err := db.Create(&database.Campaign{ID: camp, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "c " + camp.String(), CompanyID: companyID}).Error; err != nil {
		t.Fatalf("campaign: %v", err)
	}
	ids := addSends(t, db, camp, n)
	due := utils.RFC3339UTC(time.Now().Add(-time.Minute))
	if err := db.Model(&database.CampaignRecipient{}).Where("campaign_id = ?", camp).Update("send_at", due).Error; err != nil {
		t.Fatalf("send at: %v", err)
	}
	return camp, ids
}

// addCompany adds a company and returns its id
func addCompany(t *testing.T, db *gorm.DB) *uuid.UUID {
	t.Helper()
	id := uuid.New()
	if err := db.Create(&database.Company{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "co " + id.String(), AssetsKey: id.String()}).Error; err != nil {
		t.Fatalf("company: %v", err)
	}
	return &id
}

// claimedCount counts the sends of a campaign that were claimed
func claimedCount(t *testing.T, db *gorm.DB, camp *uuid.UUID) int64 {
	t.Helper()
	var n int64
	if err := db.Model(&database.CampaignRecipient{}).
		Where("campaign_id = ? AND last_attempt_at IS NOT NULL", camp).Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

// TestClaimForSendingGuards checks what the sender may claim on each engine:
// a due row once, never a cancelled, sent, later, paused, disabled or
// deleting company row
func TestClaimForSendingGuards(t *testing.T) {
	db := newClaimTestDB(t)
	ctx := context.Background()
	r := &CampaignRecipient{DB: db}
	now := time.Now()
	claim := func(id *uuid.UUID) bool {
		t.Helper()
		ok, err := r.ClaimForSending(ctx, id, now)
		if err != nil {
			t.Fatalf("claim: %v", err)
		}
		return ok
	}
	company := addCompany(t, db)
	_, plain := addDueSends(t, db, nil, 1)
	_, ofCompany := addDueSends(t, db, company, 1)
	if !claim(plain[0]) || !claim(ofCompany[0]) {
		t.Fatal("a due row must be claimed")
	}
	if claim(plain[0]) {
		t.Fatal("a row must be claimed once")
	}
	_, rows := addDueSends(t, db, nil, 4)
	stamp := utils.RFC3339UTC(now.Add(-time.Second))
	db.Model(&database.CampaignRecipient{}).Where("id = ?", rows[0]).Update("cancelled_at", stamp)
	db.Model(&database.CampaignRecipient{}).Where("id = ?", rows[1]).Update("sent_at", stamp)
	db.Model(&database.CampaignRecipient{}).Where("id = ?", rows[2]).Update("send_at", utils.RFC3339UTC(now.Add(time.Hour)))
	recipientID := uuid.New()
	disabledEmail := "d@example.com"
	if err := db.Create(&database.Recipient{ID: &recipientID, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Email: &disabledEmail, ScimSoftDeletedAt: ptrNow()}).Error; err != nil {
		t.Fatalf("recipient: %v", err)
	}
	db.Model(&database.CampaignRecipient{}).Where("id = ?", rows[3]).Update("recipient_id", recipientID)
	for i, id := range rows {
		if claim(id) {
			t.Fatalf("row %d must not be claimed", i)
		}
	}
	paused, pausedRows := addDueSends(t, db, nil, 1)
	db.Model(&database.Campaign{}).Where("id = ?", paused).Update("paused_at", stamp)
	if claim(pausedRows[0]) {
		t.Fatal("a row of a paused campaign must not be claimed")
	}
	deleting := addCompany(t, db)
	_, deletingRows := addDueSends(t, db, deleting, 1)
	db.Model(&database.Company{}).Where("id = ?", deleting).Update("deleting_at", stamp)
	if claim(deletingRows[0]) {
		t.Fatal("a row of a company being deleted must not be claimed")
	}
}

// TestClaimConcurrentClaims checks two senders that claim the same rows at
// the same time claim each row once
func TestClaimConcurrentClaims(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newClaimTestDB(t)
	ctx := context.Background()
	r := &CampaignRecipient{DB: db}
	camp, ids := addDueSends(t, db, nil, 100)
	var won atomic.Int64
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		// every row locked, so each claim waits and they all run at once
		return tx.Model(&database.CampaignRecipient{}).Where("campaign_id = ?", camp).
			Update("updated_at", utils.NowRFC3339UTC()).Error
	}, func() error {
		var wg sync.WaitGroup
		errs := make(chan error, 4)
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for _, id := range ids {
					ok, err := r.ClaimForSending(ctx, id, time.Now())
					if err != nil {
						errs <- err
						return
					}
					if ok {
						won.Add(1)
					}
				}
			}()
		}
		wg.Wait()
		close(errs)
		return <-errs
	})
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if won.Load() != int64(len(ids)) || claimedCount(t, db, camp) != int64(len(ids)) {
		t.Fatalf("%d claims won for %d rows", won.Load(), len(ids))
	}
}

// TestClaimWaitsForCancel checks a claim that waits for a cancel of its row
// claims nothing once the cancel commits
func TestClaimWaitsForCancel(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newClaimTestDB(t)
	ctx := context.Background()
	r := &CampaignRecipient{DB: db}
	camp, ids := addDueSends(t, db, nil, 20)
	var won int
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		return (&CampaignRecipient{DB: tx}).Cancel(ctx, ids)
	}, func() error {
		for _, id := range ids {
			ok, err := r.ClaimForSending(ctx, id, time.Now())
			if err != nil {
				return err
			}
			if ok {
				won++
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if won != 0 || claimedCount(t, db, camp) != 0 {
		t.Fatalf("%d cancelled rows claimed", won)
	}
}

// TestCancelWaitsForClaim checks a campaign cancel by id that runs while
// the sender claims some of its rows waits for the claim and then cancels
// every row, the claimed ones too, as on sqlite: a cancel by id, such as a
// close, also stands for a row whose send then fails, see
// service.TestSaveSendingResultKeepsOtherWriters
func TestCancelWaitsForClaim(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newClaimTestDB(t)
	ctx := context.Background()
	camp, ids := addDueSends(t, db, nil, 40)
	taken := ids[:20]
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		for _, id := range taken {
			if _, err := (&CampaignRecipient{DB: tx}).ClaimForSending(ctx, id, time.Now()); err != nil {
				return err
			}
		}
		return nil
	}, func() error {
		return (&CampaignRecipient{DB: db}).Cancel(ctx, ids)
	})
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	var claimedAndCancelled, cancelled int64
	db.Model(&database.CampaignRecipient{}).
		Where("campaign_id = ? AND last_attempt_at IS NOT NULL AND cancelled_at IS NOT NULL", camp).Count(&claimedAndCancelled)
	db.Model(&database.CampaignRecipient{}).
		Where("campaign_id = ? AND cancelled_at IS NOT NULL", camp).Count(&cancelled)
	if claimedAndCancelled != int64(len(taken)) || cancelled != int64(len(ids)) {
		t.Fatalf("%d claimed rows cancelled, %d cancelled", claimedAndCancelled, cancelled)
	}
}

// TestClaimWaitsForPause checks a claim that runs while a pause of its
// campaign is not committed waits for the pause and then claims nothing,
// and a pause that comes while a claim is not committed waits for the claim
func TestClaimWaitsForPause(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newClaimTestDB(t)
	ctx := context.Background()
	r := &CampaignRecipient{DB: db}
	camp, ids := addDueSends(t, db, nil, 2)
	var claimed bool
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		return (&Campaign{DB: tx}).PauseOpenByID(ctx, camp)
	}, func() error {
		var err error
		claimed, err = r.ClaimForSending(ctx, ids[0], time.Now())
		return err
	})
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if claimed || claimedCount(t, db, camp) != 0 {
		t.Fatal("a row of a campaign paused while the claim ran was claimed")
	}
	// the other way: the claim holds the campaign, the pause waits for it
	if err := db.Model(&database.Campaign{}).Where("id = ?", camp).Update("paused_at", nil).Error; err != nil {
		t.Fatalf("resume: %v", err)
	}
	err = whileHeld(t, db, func(tx *gorm.DB) error {
		ok, err := (&CampaignRecipient{DB: tx}).ClaimForSending(ctx, ids[1], time.Now())
		if err == nil && !ok {
			t.Error("a due row was not claimed")
		}
		return err
	}, func() error {
		return (&Campaign{DB: db}).PauseOpenByID(ctx, camp)
	})
	if err != nil {
		t.Fatalf("pause: %v", err)
	}
	var row database.Campaign
	if err := db.Where("id = ?", camp).First(&row).Error; err != nil {
		t.Fatalf("read campaign: %v", err)
	}
	if row.PausedAt == nil || claimedCount(t, db, camp) != 1 {
		t.Fatal("the pause after the claim must apply and keep the claim")
	}
}

// TestClaimWaitsForCompanyDeleteMark checks a claim that runs while the
// delete mark of its company is not committed claims nothing
func TestClaimWaitsForCompanyDeleteMark(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newClaimTestDB(t)
	ctx := context.Background()
	company := addCompany(t, db)
	camp, ids := addDueSends(t, db, company, 1)
	var claimed bool
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		return tx.Model(&database.Company{}).Where("id = ?", company).Update("deleting_at", utils.NowRFC3339UTC()).Error
	}, func() error {
		var err error
		claimed, err = (&CampaignRecipient{DB: db}).ClaimForSending(ctx, ids[0], time.Now())
		return err
	})
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if claimed || claimedCount(t, db, camp) != 0 {
		t.Fatal("a row of a company marked as being deleted while the claim ran was claimed")
	}
}

// TestClaimRetriesDeadlock checks a claim that deadlocks with a transaction
// that locked its row first and then its campaign runs again and claims the
// row, and the transaction commits. That transaction breaks the lock order
// rule of claimGuardsPostgres on purpose. The cycle forms well within
// deadlock_timeout of the claim's wait, so the claim is the side postgres
// ends; a campaign write that came later would end the transaction instead.
func TestClaimRetriesDeadlock(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newClaimTestDB(t)
	ctx := context.Background()
	camp, ids := addDueSends(t, db, nil, 1)
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatalf("begin: %v", tx.Error)
	}
	defer tx.Rollback()
	if err := tx.Model(&database.CampaignRecipient{}).Where("id = ?", ids[0]).
		Update("updated_at", utils.NowRFC3339UTC()).Error; err != nil {
		t.Fatalf("lock row: %v", err)
	}
	type result struct {
		ok  bool
		err error
	}
	done := make(chan result, 1)
	go func() {
		ok, err := (&CampaignRecipient{DB: db}).ClaimForSending(ctx, ids[0], time.Now())
		done <- result{ok, err}
	}()
	// the claim holds the campaign FOR SHARE and waits for the row
	waitForLockWaiters(t, db, 1)
	// the campaign write waits for the claim. The claim waited first and its
	// deadlock_timeout runs out first, so it is the one postgres ends
	if err := tx.Model(&database.Campaign{}).Where("id = ?", camp).
		Update("updated_at", utils.NowRFC3339UTC()).Error; err != nil {
		t.Fatalf("campaign write: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit: %v", err)
	}
	select {
	case res := <-done:
		if res.err != nil || !res.ok {
			t.Fatalf("claim after the deadlock: %v %v", res.ok, res.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the claim did not end")
	}
}

// TestClaimSkipsLockedCampaign checks a transaction that holds a campaign
// row does not stop the sender: the claim of a row of that campaign gives up
// after the lock timeout with ErrClaimLocked and leaves the row due, and a
// row of another campaign is claimed at once
func TestClaimSkipsLockedCampaign(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newClaimTestDB(t)
	ctx := context.Background()
	r := &CampaignRecipient{DB: db}
	locked, lockedRows := addDueSends(t, db, nil, 1)
	other, otherRows := addDueSends(t, db, nil, 1)
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatalf("begin: %v", tx.Error)
	}
	defer tx.Rollback()
	var held []database.Campaign
	if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
		Where("id = ?", locked).Find(&held).Error; err != nil || len(held) != 1 {
		t.Fatalf("lock campaign: %v", err)
	}
	start := time.Now()
	ok, err := r.ClaimForSending(ctx, lockedRows[0], time.Now())
	if !errors.Is(err, ErrClaimLocked) || ok {
		t.Fatalf("claim of a locked campaign: %v %v, want ErrClaimLocked", ok, err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the claim waited %s", took)
	}
	if claimedCount(t, db, locked) != 0 {
		t.Fatal("the row of the locked campaign must stay due")
	}
	ok, err = r.ClaimForSending(ctx, otherRows[0], time.Now())
	if err != nil || !ok {
		t.Fatalf("claim of another campaign: %v %v", ok, err)
	}
	if claimedCount(t, db, other) != 1 {
		t.Fatal("the row of the other campaign must be claimed")
	}
	if err := tx.Rollback().Error; err != nil {
		t.Fatalf("rollback: %v", err)
	}
	// the next batch claims it
	if ok, err := r.ClaimForSending(ctx, lockedRows[0], time.Now()); err != nil || !ok {
		t.Fatalf("claim after the lock: %v %v", ok, err)
	}
}

// TestNilIDGuardsWriteNothing checks that a nil campaign id given to
// GetUnsendRecipients and a nil recipient id given to
// AnonymizeCampaignEventsByRecipientID are refused, so close never cancels
// the rows of other campaigns and a recipient delete never rewrites the events
// of other people
func TestNilIDGuardsWriteNothing(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := t.Context()
	eventType := ptrUUID()
	if err := db.Create(&database.Event{ID: eventType, CreatedAt: ptrNow(), Name: "campaign_recipient_page_visited"}).Error; err != nil {
		t.Fatalf("create event type: %v", err)
	}
	campaignID, recipientID, pseudonym := ptrUUID(), ptrUUID(), ptrUUID()
	if err := db.Model(&database.CampaignRecipient{}).Create(map[string]any{
		"id":           ptrUUID(),
		"created_at":   ptrNow(),
		"updated_at":   ptrNow(),
		"campaign_id":  campaignID,
		"recipient_id": recipientID,
	}).Error; err != nil {
		t.Fatalf("create campaign recipient: %v", err)
	}
	// a campaign level event and an anonymized event both have no recipient
	addEvent(t, db, campaignID, nil, nil, eventType)
	addEvent(t, db, campaignID, nil, pseudonym, eventType)

	rows, err := (&CampaignRecipient{DB: db}).GetUnsendRecipients(ctx, nil, NO_LIMIT, &CampaignRecipientOption{})
	if !errors.Is(err, errNilCampaignID) {
		t.Fatalf("nil campaign id: want errNilCampaignID, got %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("nil campaign id returned %d rows", len(rows))
	}
	// the row of the campaign is still found by its own id
	rows, err = (&CampaignRecipient{DB: db}).GetUnsendRecipients(ctx, campaignID, NO_LIMIT, &CampaignRecipientOption{})
	if err != nil || len(rows) != 1 {
		t.Fatalf("campaign id: want 1 row, got %d %v", len(rows), err)
	}

	err = (&Campaign{DB: db}).AnonymizeCampaignEventsByRecipientID(ctx, nil, ptrUUID())
	if !errors.Is(err, errNilRecipientID) {
		t.Fatalf("nil recipient id: want errNilRecipientID, got %v", err)
	}
	// the campaign level event keeps no pseudonym and the anonymized event
	// keeps its own
	var withoutPseudonym, withOwnPseudonym int64
	db.Model(&database.CampaignEvent{}).Where("anonymized_id IS NULL").Count(&withoutPseudonym)
	db.Model(&database.CampaignEvent{}).Where("anonymized_id = ?", pseudonym).Count(&withOwnPseudonym)
	if withoutPseudonym != 1 || withOwnPseudonym != 1 {
		t.Fatalf("a nil recipient id moved events: %d without, %d with own pseudonym", withoutPseudonym, withOwnPseudonym)
	}
	var scrubbed int64
	db.Model(&database.CampaignEvent{}).Where("data = ?", "anonymized").Count(&scrubbed)
	if scrubbed != 0 {
		t.Fatalf("a nil recipient id scrubbed %d events", scrubbed)
	}
}

// TestCancelInActiveCampaignsKeepsSentRows checks a disabled person loses only
// the sends not yet made in a plain campaign, and that the sent rows, a closed
// campaign and the hidden campaigns of a program are left as they are. The
// program cancels its own sends once the person is gone past the grace period
func TestCancelInActiveCampaignsKeepsSentRows(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	recipientID := ptrUUID()
	programID := createProgram(t, db, "program", nil)
	hidden := ptrUUID()
	createHiddenCampaign(t, db, hidden, programID)
	plain := ptrUUID()
	closed := ptrUUID()
	for _, id := range []*uuid.UUID{plain, closed} {
		row := &database.Campaign{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "campaign " + id.String()}
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("create campaign: %v", err)
		}
	}
	db.Model(&database.Campaign{}).Where("id = ?", closed).Update("closed_at", time.Now())

	hiddenSent := addCampaignRecipient(t, db, hidden, recipientID, ptrUUID(), true)
	plainSent := addCampaignRecipient(t, db, plain, recipientID, nil, true)
	// a later loop of the program and a second plain campaign hold the unsent rows
	hiddenLater := ptrUUID()
	createHiddenCampaign(t, db, hiddenLater, programID)
	hiddenUnsent := addCampaignRecipient(t, db, hiddenLater, recipientID, ptrUUID(), false)
	plainLater := ptrUUID()
	if err := db.Create(&database.Campaign{ID: plainLater, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "later"}).Error; err != nil {
		t.Fatalf("create campaign: %v", err)
	}
	plainUnsent := addCampaignRecipient(t, db, plainLater, recipientID, nil, false)
	closedUnsent := addCampaignRecipient(t, db, closed, recipientID, nil, false)
	other := addCampaignRecipient(t, db, plainLater, ptrUUID(), nil, false)

	cr := &CampaignRecipient{DB: db}
	if err := cr.CancelInActiveCampaigns(ctx, recipientID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	cancelled := func(id *uuid.UUID) bool {
		var row database.CampaignRecipient
		if err := db.Where("id = ?", id).First(&row).Error; err != nil {
			t.Fatalf("read row: %v", err)
		}
		return row.CancelledAt != nil
	}
	for name, id := range map[string]*uuid.UUID{"program sent": hiddenSent, "program unsent": hiddenUnsent, "plain sent": plainSent, "closed campaign": closedUnsent, "other person": other} {
		if cancelled(id) {
			t.Errorf("%s row was cancelled", name)
		}
	}
	for name, id := range map[string]*uuid.UUID{"plain unsent": plainUnsent} {
		if !cancelled(id) {
			t.Errorf("%s row was not cancelled", name)
		}
	}
}

// TestCancelNotStartedKeepsTakenRows checks the cancel of a campaign close
// leaves a row the sender took after close read it: that send goes out and the
// row must end sent, not cancelled. A row not taken is cancelled.
func TestCancelNotStartedKeepsTakenRows(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	campaignID := ptrUUID()
	if err := db.Create(&database.Campaign{ID: campaignID, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "closing"}).Error; err != nil {
		t.Fatalf("create campaign: %v", err)
	}
	waiting := addCampaignRecipient(t, db, campaignID, ptrUUID(), nil, false)
	taken := addCampaignRecipient(t, db, campaignID, ptrUUID(), nil, false)
	cr := &CampaignRecipient{DB: db}
	// close has read both ids, then the sender takes one of them
	if err := cr.SetLastAttemptAtByID(ctx, taken, time.Now()); err != nil {
		t.Fatalf("take row: %v", err)
	}
	if err := cr.CancelNotStarted(ctx, []*uuid.UUID{waiting, taken}); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	cancelled := func(id *uuid.UUID) bool {
		var row database.CampaignRecipient
		if err := db.Where("id = ?", id).First(&row).Error; err != nil {
			t.Fatalf("read row: %v", err)
		}
		return row.CancelledAt != nil
	}
	if !cancelled(waiting) {
		t.Error("a row the sender did not take must be cancelled")
	}
	if cancelled(taken) {
		t.Error("a row the sender took must not be cancelled")
	}
}
