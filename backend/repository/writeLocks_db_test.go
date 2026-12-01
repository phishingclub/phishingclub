package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/utils"
	"gorm.io/gorm"
)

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
