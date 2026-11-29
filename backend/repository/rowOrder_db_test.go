package repository

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
	"gorm.io/gorm/clause"
)

// nullableKeyRow is a table without a primary key whose only unique key has
// a nullable column
type nullableKeyRow struct {
	A *uuid.UUID `gorm:"not null;uniqueIndex:idx_nullable_key_row"`
	B *uuid.UUID `gorm:"uniqueIndex:idx_nullable_key_row"`
}

func (nullableKeyRow) TableName() string { return "nullable_key_rows" }

// TestRowKeyColumnsRefusesNullableKey checks a batch is never keyed by a
// unique index with a nullable column, whose rows `(a, b) IN (...)` can not
// name, while a key of not null columns is used
func TestRowKeyColumnsRefusesNullableKey(t *testing.T) {
	db := newProgramTestDB(t)
	if _, err := rowKeyColumns(db, &nullableKeyRow{}); !errors.Is(err, errNoRowKey) {
		t.Fatalf("nullable key: want errNoRowKey, got %v", err)
	}
	keys, err := rowKeyColumns(db, &database.RecipientGroupRecipient{})
	if err != nil || len(keys) != 2 {
		t.Fatalf("not null key: %v %v", keys, err)
	}
}

// TestBatchWritesNoProgress checks a postgres batch loop whose write changed
// no row while rows still match ends with an error, not a loop for ever.
// sqlite ends on a short batch as before.
func TestBatchWritesNoProgress(t *testing.T) {
	db := newProgramTestDB(t)
	ctx := context.Background()
	camp := ptrUUID()
	addSends(t, db, camp, 3)
	matching := clause.Eq{Column: clause.Column{Name: "campaign_id"}, Value: *camp}
	none := clause.Eq{Column: clause.Column{Name: "campaign_id"}, Value: uuid.New()}
	done, err := batchWritesDone(ctx, db, &database.CampaignRecipient{}, matching, 0, 10)
	if testdb.IsPostgres() {
		if !errors.Is(err, errNoBatchProgress) || done {
			t.Fatalf("no progress: want errNoBatchProgress, got %v %v", done, err)
		}
	} else if err != nil || !done {
		t.Fatalf("sqlite short batch: %v %v", done, err)
	}
	// progress while rows match goes on, no match left ends
	if done, err := batchWritesDone(ctx, db, &database.CampaignRecipient{}, matching, 2, 10); err != nil || done == testdb.IsPostgres() {
		t.Fatalf("progress: %v %v", done, err)
	}
	if done, err := batchWritesDone(ctx, db, &database.CampaignRecipient{}, none, 0, 10); err != nil || !done {
		t.Fatalf("nothing left: %v %v", done, err)
	}
}
