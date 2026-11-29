package seed

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/app"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// TestRowOrderColumn checks the seq column of the postgres migration: added
// to tables that already hold rows, which get numbers, kept by a second
// install, never written by gorm, given out on insert, and with its unique
// index. sqlite gets no such column.
func TestRowOrderColumn(t *testing.T) {
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "roworder.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if testdb.IsPostgres() {
		// the test helper adds the column when gorm creates the table, the
		// migration must add it without that help
		if err := db.Exec("DROP EVENT TRIGGER pctest_row_order").Error; err != nil {
			t.Fatalf("drop helper trigger: %v", err)
		}
	}
	// rows from before the column existed
	if err := db.AutoMigrate(&database.CampaignEvent{}, &database.Recipient{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	now := time.Now().UTC()
	for i := 0; i < 3; i++ {
		id := uuid.New()
		campaign := uuid.New()
		event := uuid.New()
		if err := db.Create(&database.CampaignEvent{
			ID: &id, CreatedAt: &now, UpdatedAt: &now, CampaignID: &campaign, EventID: &event,
		}).Error; err != nil {
			t.Fatalf("insert event: %v", err)
		}
	}
	repos := app.NewRepositories(db)
	log := zap.NewNop().Sugar()
	if err := initialInstallAndSeed(db, repos, log, false); err != nil {
		t.Fatalf("install: %v", err)
	}
	if !testdb.IsPostgres() {
		for _, table := range []string{database.CAMPAIGN_EVENT_TABLE, database.RECIPIENT_TABLE} {
			if db.Migrator().HasColumn(table, database.ROW_ORDER_COLUMN) {
				t.Errorf("sqlite table %s has a seq column", table)
			}
		}
		return
	}
	seqs := func() []int64 {
		t.Helper()
		var out []int64
		if err := db.Table(database.CAMPAIGN_EVENT_TABLE).Order("seq").Pluck("seq", &out).Error; err != nil {
			t.Fatalf("read seq: %v", err)
		}
		return out
	}
	if got := seqs(); len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("existing rows numbered %v, want [1 2 3]", got)
	}
	// a second install keeps the column and its numbers
	if err := initialInstallAndSeed(db, repos, log, false); err != nil {
		t.Fatalf("second install: %v", err)
	}
	campaignID := uuid.New()
	eventID := uuid.New()
	newID := uuid.New()
	if err := db.Create(&database.CampaignEvent{
		ID: &newID, CreatedAt: &now, UpdatedAt: &now, CampaignID: &campaignID, EventID: &eventID,
	}).Error; err != nil {
		t.Fatalf("insert event: %v", err)
	}
	if got := seqs(); len(got) != 4 || got[3] != 4 {
		t.Fatalf("seq after insert %v, want 4 numbers ending in 4", got)
	}
	// a struct read ignores the column gorm does not know
	var rows []database.CampaignEvent
	if err := db.Find(&rows).Error; err != nil || len(rows) != 4 {
		t.Fatalf("read events: %d rows, %v", len(rows), err)
	}
	for _, index := range []string{"idx_campaign_events_seq", "idx_recipients_seq", "idx_recipients_company_seq"} {
		if ok, err := testdb.HasIndex(db, index); err != nil || !ok {
			t.Errorf("index %s missing: %v", index, err)
		}
	}
	if !db.Migrator().HasColumn(database.RECIPIENT_TABLE, database.ROW_ORDER_COLUMN) {
		t.Error("recipients has no seq column")
	}
	// the unique index refuses a number twice
	dup := uuid.New()
	err = db.Exec("INSERT INTO campaign_events (id, created_at, updated_at, data, campaign_id, event_id, seq) VALUES (?, ?, ?, '', ?, ?, 1)",
		dup, now, now, campaignID, eventID).Error
	if !errors.Is(err, gorm.ErrDuplicatedKey) {
		t.Fatalf("a second row with seq 1: %v, want a duplicate key error", err)
	}
}
