package service

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"go.uber.org/zap"
)

// TestScimCreateUserConcurrent provisions the same person from many
// connections at once, the way an IdP retry storm does: one create wins, the
// others get the 409 conflict, and only one recipient exists. Both engines;
// on postgres the inserts wait for each other on the email index.
func TestScimCreateUserConcurrent(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "scim.db") + "?_foreign_keys=OFF&_busy_timeout=5000"
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := db.AutoMigrate(
		&database.Company{},
		&database.Recipient{},
		&database.RecipientGroup{},
		&database.RecipientGroupRecipient{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	now := time.Now().UTC()
	companyID := uuid.New()
	if err := db.Create(&database.Company{ID: companyID, CreatedAt: &now, UpdatedAt: &now, Name: "co", AssetsKey: companyID.String()}).Error; err != nil {
		t.Fatalf("company: %v", err)
	}
	svc := &Scim{
		Common:                   Common{Logger: zap.NewNop().Sugar()},
		CompanyRepository:        &repository.Company{DB: db},
		RecipientRepository:      &repository.Recipient{DB: db},
		RecipientGroupRepository: &repository.RecipientGroup{DB: db},
	}
	const callers = 6
	var wg sync.WaitGroup
	results := make([]error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, results[i] = svc.CreateUser(context.Background(), &companyID, nil, &ScimUser{
				UserName: "same.person@example.test",
				Emails:   []ScimEmail{{Value: "same.person@example.test", Primary: true}},
			}, "https://scim.test")
		}(i)
	}
	wg.Wait()
	created := 0
	for i, err := range results {
		if err == nil {
			created++
			continue
		}
		var conflict errs.ConflictError
		if !errors.As(err, &conflict) {
			t.Fatalf("call %d: %v, want a conflict", i, err)
		}
	}
	if created != 1 {
		t.Fatalf("created %d, want 1", created)
	}
	var n int64
	if err := db.Model(&database.Recipient{}).Where("company_id = ?", companyID).Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Fatalf("recipients %d, want 1", n)
	}
}
