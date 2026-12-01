package repository

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
)

// TestReportInboxCountWithError checks the dashboard inbox error count: no
// company counts only the global inbox, a company counts only its own, and
// turned off or healthy inboxes are left out
func TestReportInboxCountWithError(t *testing.T) {
	db := newProgramTestDB(t)
	if err := db.AutoMigrate(&database.ReportInbox{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx := context.Background()
	repo := &ReportInbox{DB: db}
	companyA, companyB, companyC := ptrUUID(), ptrUUID(), ptrUUID()
	create := func(companyID *uuid.UUID, enabled bool, lastError string) {
		row := &database.ReportInbox{ID: ptrUUID(), CreatedAt: ptrNow(), UpdatedAt: ptrNow(), CompanyID: companyID, Enabled: enabled, LastError: lastError}
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("create inbox: %v", err)
		}
	}
	create(nil, true, "token expired")
	create(companyA, true, "mailbox not found")
	create(companyB, false, "turned off")
	create(companyC, true, "")

	for _, tc := range []struct {
		name      string
		companyID *uuid.UUID
		want      int64
	}{
		{"global only", nil, 1},
		{"company with error", companyA, 1},
		{"turned off company", companyB, 0},
		{"healthy company", companyC, 0},
	} {
		got, err := repo.CountWithError(ctx, tc.companyID)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got != tc.want {
			t.Fatalf("%s: got %d want %d", tc.name, got, tc.want)
		}
	}
}
