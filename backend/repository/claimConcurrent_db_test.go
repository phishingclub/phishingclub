package repository

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/utils"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// newClaimTestDB is a program test db with companies, for the delete mark
// guard of the claim
func newClaimTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := newProgramTestDB(t)
	if err := db.AutoMigrate(&database.Company{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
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

// TestCancelSendsWaitsForClaim checks a program cancel that waits for rows
// the sender is claiming leaves those rows to the sender and cancels the rest
func TestCancelSendsWaitsForClaim(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newClaimTestDB(t)
	ctx := context.Background()
	camp, ids := addDueSends(t, db, nil, 40)
	taken := ids[:20]
	cancelled := 0
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		for _, id := range taken {
			ok, err := (&CampaignRecipient{DB: tx}).ClaimForSending(ctx, id, time.Now())
			if err != nil {
				return err
			}
			if !ok {
				t.Error("a due row was not claimed")
			}
		}
		return nil
	}, func() error {
		var err error
		cancelled, err = (&Program{DB: db}).CancelSends(ctx, ids)
		return err
	})
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	var both int64
	db.Model(&database.CampaignRecipient{}).
		Where("campaign_id = ? AND last_attempt_at IS NOT NULL AND cancelled_at IS NOT NULL", camp).Count(&both)
	if cancelled != len(ids)-len(taken) || both != 0 || claimedCount(t, db, camp) != int64(len(taken)) {
		t.Fatalf("%d cancelled, %d claimed rows cancelled", cancelled, both)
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
