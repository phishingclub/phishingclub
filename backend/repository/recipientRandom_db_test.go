package repository

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
)

// TestGetRandomByCompanyID checks the random pick on both engines: only
// recipients of the company, or of no company, are picked, the excluded one
// never is, every one of them is picked over many calls, and a company
// without recipients gives an error
func TestGetRandomByCompanyID(t *testing.T) {
	db := newProgramTestDB(t)
	repo := &Recipient{DB: db}
	ctx := context.Background()
	now := time.Now().UTC()
	companyA, companyB := ptrUUID(), ptrUUID()
	byCompany := map[*uuid.UUID][]uuid.UUID{}
	// interleaved, so the rows of one company are spread over the table
	for i := 0; i < 12; i++ {
		var company *uuid.UUID
		switch i % 3 {
		case 0:
			company = companyA
		case 1:
			company = companyB
		}
		id := uuid.New()
		email := id.String() + "@example.com"
		if err := db.Create(&database.Recipient{ID: &id, CreatedAt: &now, UpdatedAt: &now, Email: &email, CompanyID: company}).Error; err != nil {
			t.Fatalf("recipient: %v", err)
		}
		byCompany[company] = append(byCompany[company], id)
	}
	for _, company := range []*uuid.UUID{companyA, companyB, nil} {
		want := byCompany[company]
		excluded := want[0]
		seen := map[uuid.UUID]int{}
		for i := 0; i < 300; i++ {
			r, err := repo.GetRandomByCompanyID(ctx, company, &excluded)
			if err != nil {
				t.Fatalf("pick: %v", err)
			}
			seen[r.ID.MustGet()]++
		}
		if seen[excluded] != 0 {
			t.Fatal("the excluded recipient was picked")
		}
		for _, id := range want[1:] {
			if seen[id] == 0 {
				t.Fatalf("recipient %s of the company never picked: %v", id, seen)
			}
		}
		if len(seen) != len(want)-1 {
			t.Fatalf("picked %d recipients, want %d of the company", len(seen), len(want)-1)
		}
	}
	if _, err := repo.GetRandomByCompanyID(ctx, ptrUUID(), nil); err == nil {
		t.Fatal("a company without recipients must give an error")
	}
}
