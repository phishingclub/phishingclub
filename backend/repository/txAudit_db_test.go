package repository

import (
	"context"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/utils"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
)

// The tests in this file hold one side of a read then write in an open
// transaction on a second connection and run the other side meanwhile, the
// way two writers interleave on postgres. Each one checks that the row lock
// or the conditional write it names makes the second writer wait for the
// first and then see its result.

// newTxAuditDB opens a test db with foreign keys on and the tables of these
// tests
func newTxAuditDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "txaudit.db") + "?_foreign_keys=ON&_busy_timeout=5000"
	db, err := testdb.OpenMigrated(t, dsn, testdb.Migration{Steps: []testdb.Step{
		testdb.AutoMigrate(
			&database.Company{},
			&database.Domain{},
			&database.AllowDeny{},
			&database.Asset{},
			&database.AssetAllowDeny{},
			&database.AssetHeader{},
			&database.Option{},
			&database.CampaignTemplate{},
			&database.Campaign{},
			&database.CampaignTemplatePool{},
			&database.CampaignLanguageRoute{},
			&database.Recipient{},
			&database.CampaignRecipient{},
			&database.Event{},
			&database.CampaignEvent{},
			&database.Program{},
			&database.CampaignStats{},
		),
	}})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := (database.CampaignRecipient{}).Migrate(db); err != nil {
		t.Fatalf("migrate campaign recipients: %v", err)
	}
	return db
}

func addAllowDeny(t *testing.T, db *gorm.DB) *uuid.UUID {
	t.Helper()
	id := ptrUUID()
	if err := db.Create(&database.AllowDeny{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "list " + id.String(), Allowed: true}).Error; err != nil {
		t.Fatalf("allow deny: %v", err)
	}
	return id
}

func assetLists(t *testing.T, db *gorm.DB, assetID *uuid.UUID) []string {
	t.Helper()
	var ids []string
	if err := db.Model(&database.AssetAllowDeny{}).Where("asset_id = ?", assetID).Pluck("allow_deny_id", &ids).Error; err != nil {
		t.Fatalf("lists: %v", err)
	}
	sort.Strings(ids)
	return ids
}

func sortedIDs(ids ...*uuid.UUID) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, id.String())
	}
	sort.Strings(out)
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestAssetReplaceAllowDenyConcurrent replaces the lists of an asset while
// another replace of the same asset is open: the later one wins as a whole,
// no union of both and no duplicate key
func TestAssetReplaceAllowDenyConcurrent(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newTxAuditDB(t)
	ctx := context.Background()
	repo := &Asset{DB: db}
	assetID := ptrUUID()
	if err := db.Create(&database.Asset{ID: assetID, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "a", Path: "a.png"}).Error; err != nil {
		t.Fatalf("asset: %v", err)
	}
	old, first, shared, second := addAllowDeny(t, db), addAllowDeny(t, db), addAllowDeny(t, db), addAllowDeny(t, db)
	if err := repo.ReplaceAllowDeny(ctx, assetID, []*uuid.UUID{old}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		// the first replace, as ReplaceAllowDeny runs it, not committed yet
		return (&Asset{DB: tx}).ReplaceAllowDeny(ctx, assetID, []*uuid.UUID{first, shared})
	}, func() error {
		return repo.ReplaceAllowDeny(ctx, assetID, []*uuid.UUID{shared, second})
	})
	if err != nil {
		t.Fatalf("second replace: %v", err)
	}
	if got, want := assetLists(t, db, assetID), sortedIDs(shared, second); !equalStrings(got, want) {
		t.Fatalf("lists %v, want %v", got, want)
	}
}

// TestAssetReplaceHeadersConcurrent is the same for the headers of an asset,
// which have no unique index, so both sets would be kept
func TestAssetReplaceHeadersConcurrent(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newTxAuditDB(t)
	ctx := context.Background()
	repo := &Asset{DB: db}
	assetID := ptrUUID()
	if err := db.Create(&database.Asset{ID: assetID, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "a", Path: "a.png"}).Error; err != nil {
		t.Fatalf("asset: %v", err)
	}
	header := func(key string) *model.AssetHeader {
		return &model.AssetHeader{
			Key:   nullable.NewNullableWithValue(*vo.NewString127Must(key)),
			Value: nullable.NewNullableWithValue(*vo.NewString2048Must("v")),
		}
	}
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		return (&Asset{DB: tx}).ReplaceHeaders(ctx, assetID, []*model.AssetHeader{header("X-First")})
	}, func() error {
		return repo.ReplaceHeaders(ctx, assetID, []*model.AssetHeader{header("X-Second")})
	})
	if err != nil {
		t.Fatalf("second replace: %v", err)
	}
	var keys []string
	if err := db.Model(&database.AssetHeader{}).Where("asset_id = ?", assetID).Pluck("key", &keys).Error; err != nil {
		t.Fatalf("headers: %v", err)
	}
	if len(keys) != 1 || keys[0] != "X-Second" {
		t.Fatalf("headers %v, want [X-Second]", keys)
	}
}

// TestCampaignDeleteWhileEventInsertOpen deletes a campaign while a tracking
// event of it is saved in an open transaction: the delete waits for the event
// and removes it with the campaign, it does not fail on the foreign key
func TestCampaignDeleteWhileEventInsertOpen(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newTxAuditDB(t)
	ctx := context.Background()
	campaignID, eventType := ptrUUID(), ptrUUID()
	if err := db.Create(&database.Event{ID: eventType, CreatedAt: ptrNow(), Name: "click " + eventType.String()}).Error; err != nil {
		t.Fatalf("event type: %v", err)
	}
	if err := db.Create(&database.Campaign{ID: campaignID, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "c"}).Error; err != nil {
		t.Fatalf("campaign: %v", err)
	}
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		return tx.Model(&database.CampaignEvent{}).Create(map[string]any{
			"id": ptrUUID().String(), "created_at": utils.NowRFC3339UTC(), "updated_at": utils.NowRFC3339UTC(),
			"data": "", "campaign_id": campaignID.String(), "event_id": eventType.String(),
		}).Error
	}, func() error {
		return (&Campaign{DB: db}).DeleteByID(ctx, campaignID)
	})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if n := countWhere(t, db, &database.Campaign{}, "id", campaignID); n != 0 {
		t.Fatalf("campaign left: %d", n)
	}
	if n := countWhere(t, db, &database.CampaignEvent{}, "campaign_id", campaignID); n != 0 {
		t.Fatalf("events left: %d", n)
	}
}

// TestInstallOptionLocked runs two install checks at once: the second waits
// for the first to commit and then reads installed
func TestInstallOptionLocked(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newTxAuditDB(t)
	ctx := context.Background()
	key := "is_installed"
	if err := db.Create(&database.Option{ID: ptrUUID(), Key: key, Value: "false"}).Error; err != nil {
		t.Fatalf("option: %v", err)
	}
	var seen string
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		opt, err := (&Option{DB: tx}).GetByKeyForUpdate(ctx, key)
		if err != nil {
			return err
		}
		if opt.Value.String() != "false" {
			t.Fatalf("first read %q", opt.Value.String())
		}
		return tx.Model(&database.Option{}).Where("key = ?", key).Update("value", "true").Error
	}, func() error {
		return db.Transaction(func(tx *gorm.DB) error {
			opt, err := (&Option{DB: tx}).GetByKeyForUpdate(ctx, key)
			if err != nil {
				return err
			}
			seen = opt.Value.String()
			return nil
		})
	})
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if seen != "true" {
		t.Fatalf("second install read %q, want true", seen)
	}
}

// TestLureCodeInsertRace inserts the same lure code from two connections at
// once: the second waits for the first and fails on the lure code index, the
// error the schedule redraws a code on
func TestLureCodeInsertRace(t *testing.T) {
	testdb.SkipUnlessPostgres(t)
	db := newTxAuditDB(t)
	campaignID := ptrUUID()
	if err := db.Create(&database.Campaign{ID: campaignID, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "c"}).Error; err != nil {
		t.Fatalf("campaign: %v", err)
	}
	code := "abc123"
	send := func() *database.CampaignRecipient {
		c := code
		return &database.CampaignRecipient{ID: ptrUUID(), CreatedAt: ptrNow(), UpdatedAt: ptrNow(), CampaignID: campaignID, LureCode: &c}
	}
	err := whileHeld(t, db, func(tx *gorm.DB) error {
		return tx.Create(send()).Error
	}, func() error {
		return db.Create(send()).Error
	})
	if !IsUniqueViolation(err, UniqueKey{SQLite: "campaign_recipients.lure_code", Postgres: "idx_campaign_recipients_lure_code"}) {
		t.Fatalf("second insert: %v, want a lure code unique violation", err)
	}
	if n := countWhere(t, db, &database.CampaignRecipient{}, "lure_code", code); n != 1 {
		t.Fatalf("rows with the code: %d", n)
	}
}

// TestReportClaimConcurrent claims the same report period from many
// connections at once: exactly one wins, on both engines
func TestReportClaimConcurrent(t *testing.T) {
	db := newTxAuditDB(t)
	ctx := context.Background()
	repo := &Program{DB: db}
	id := ptrUUID()
	if err := db.Create(&database.Program{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "p"}).Error; err != nil {
		t.Fatalf("program: %v", err)
	}
	// a period end with nanoseconds, written and compared as a time.Time
	prev := time.Date(2026, 1, 31, 23, 0, 0, 123456789, time.UTC)
	if err := db.Model(&database.Program{}).Where("id = ?", id).UpdateColumn("report_last_period_end", prev).Error; err != nil {
		t.Fatalf("prev: %v", err)
	}
	end := prev.AddDate(0, 1, 0)
	const claimers = 8
	var won atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < claimers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := repo.ClaimReportPeriod(ctx, id, &prev, &end)
			if err != nil {
				t.Errorf("claim: %v", err)
			}
			if ok {
				won.Add(1)
			}
		}()
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("claims won %d, want 1", won.Load())
	}
	if err := repo.FinishReportClaim(ctx, id, &end); err != nil {
		t.Fatalf("finish: %v", err)
	}
	var row database.Program
	if err := db.Where("id = ?", id).First(&row).Error; err != nil {
		t.Fatalf("read: %v", err)
	}
	if row.ReportClaimedAt != nil {
		t.Fatal("the claim was not finished: the end did not match as stored")
	}
}

// TestClearReplanPendingKeepsNewerMark clears an older replan mark after a
// newer edit set its own: the newer mark stays, the matching one is cleared
func TestClearReplanPendingKeepsNewerMark(t *testing.T) {
	db := newTxAuditDB(t)
	ctx := context.Background()
	repo := &Program{DB: db}
	id := ptrUUID()
	if err := db.Create(&database.Program{ID: id, CreatedAt: ptrNow(), UpdatedAt: ptrNow(), Name: "p"}).Error; err != nil {
		t.Fatalf("program: %v", err)
	}
	older := time.Now().UTC()
	newer := older.Add(time.Millisecond)
	set := func(mark time.Time) {
		t.Helper()
		if err := db.Model(&database.Program{}).Where("id = ?", id).UpdateColumn("replan_pending_at", mark).Error; err != nil {
			t.Fatalf("mark: %v", err)
		}
	}
	read := func() *time.Time {
		t.Helper()
		var row database.Program
		if err := db.Where("id = ?", id).First(&row).Error; err != nil {
			t.Fatalf("read: %v", err)
		}
		return row.ReplanPendingAt
	}
	set(older)
	set(newer)
	if err := repo.ClearReplanPending(ctx, id, older); err != nil {
		t.Fatalf("clear older: %v", err)
	}
	if read() == nil {
		t.Fatal("the newer mark was cleared by the older one")
	}
	// the Go value the edit wrote, nanoseconds and all, clears it
	if err := repo.ClearReplanPending(ctx, id, newer); err != nil {
		t.Fatalf("clear newer: %v", err)
	}
	if read() != nil {
		t.Fatal("the written mark did not match")
	}
	// and so does the value read back from the row
	set(newer)
	if err := repo.ClearReplanPending(ctx, id, *read()); err != nil {
		t.Fatalf("clear read back: %v", err)
	}
	if read() != nil {
		t.Fatal("the read back mark did not match")
	}
}
