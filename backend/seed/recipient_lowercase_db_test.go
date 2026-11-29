package seed

import (
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/testdb"
	"go.uber.org/zap"
)

// TestLowercaseRecipientEmailsASCIIOnly checks the merge of recipients that
// differ only in letter case: ASCII casing merges into the lowercased row on
// both engines, an address that only a Unicode case fold makes equal, here
// with the Kelvin sign U+212A, stays its own recipient as on sqlite
func TestLowercaseRecipientEmailsASCIIOnly(t *testing.T) {
	db, err := testdb.Open(t, filepath.Join(t.TempDir(), "lower.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(
		&database.Recipient{},
		&database.CampaignRecipient{},
		&database.RecipientGroupRecipient{},
		&database.MicrosoftDeviceCode{},
		&database.CampaignEvent{},
	); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, email := range []string{"kate@corp.com", "KATE@Corp.com", "Kate@corp.com", "Bob@Corp.com"} {
		id := uuid.New()
		at := base.Add(time.Duration(i) * time.Minute)
		e := email
		if err := db.Create(&database.Recipient{ID: &id, CreatedAt: &at, UpdatedAt: &at, Email: &e}).Error; err != nil {
			t.Fatal(err)
		}
	}
	report, err := LowercaseRecipientEmails(db, zap.NewNop().Sugar(), false)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var emails []string
	if err := db.Model(&database.Recipient{}).Pluck("email", &emails).Error; err != nil {
		t.Fatal(err)
	}
	sort.Strings(emails)
	want := []string{"bob@corp.com", "kate@corp.com", "Kate@corp.com"}
	if len(emails) != len(want) {
		t.Fatalf("emails %q, want %q", emails, want)
	}
	for i := range want {
		if emails[i] != want[i] {
			t.Fatalf("emails %q, want %q", emails, want)
		}
	}
	if report.RecipientsMerged != 1 || report.EmailsLowercased != 1 {
		t.Fatalf("report %+v, want one merge and one lowercased", report)
	}
}
