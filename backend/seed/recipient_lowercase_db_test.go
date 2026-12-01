package seed

import (
	"path/filepath"
	"sort"
	"strings"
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

// TestLowercaseRecipientEmailsPerCompany checks the merge of recipients that
// differ only in letter case keeps to one company: the same address in two
// companies stays two recipients, a case variant in one company is merged
func TestLowercaseRecipientEmailsPerCompany(t *testing.T) {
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
	a, b := uuid.New(), uuid.New()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, r := range []struct {
		email     string
		companyID *uuid.UUID
	}{
		{"kate@corp.com", &a},
		{"Kate@corp.com", &a},
		{"kate@corp.com", &b},
		{"KATE@other.com", nil},
	} {
		id := uuid.New()
		at := base.Add(time.Duration(i) * time.Minute)
		e := r.email
		if err := db.Create(&database.Recipient{ID: &id, CreatedAt: &at, UpdatedAt: &at, Email: &e, CompanyID: r.companyID}).Error; err != nil {
			t.Fatal(err)
		}
	}
	report, err := LowercaseRecipientEmails(db, zap.NewNop().Sugar(), false)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if report.RecipientsMerged != 1 || report.EmailsLowercased != 1 {
		t.Fatalf("report %+v, want one merge in company a and the shared one lowercased", report)
	}
	count := func(companyID *uuid.UUID) int64 {
		var n int64
		q := db.Model(&database.Recipient{}).Where("email = ?", "kate@corp.com")
		if companyID == nil {
			q = q.Where("company_id IS NULL")
		} else {
			q = q.Where("company_id = ?", companyID)
		}
		if err := q.Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count(&a) != 1 || count(&b) != 1 || count(nil) != 0 {
		t.Fatalf("want one kate@corp.com per company and none shared, got a %d b %d shared %d", count(&a), count(&b), count(nil))
	}
	var shared int64
	if err := db.Model(&database.Recipient{}).Where("email = ? AND company_id IS NULL", "kate@other.com").Count(&shared).Error; err != nil || shared != 1 {
		t.Fatalf("shared kate@other.com %d %v, want it lowercased", shared, err)
	}
}

// TestLowercaseRecipientEmailsScopeConflict checks a recipient is not
// lowercased when that makes its email the email of a recipient in the other
// scope, a recipient without a company against one of a company. It is
// counted as a conflict and the two are never merged.
func TestLowercaseRecipientEmailsScopeConflict(t *testing.T) {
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
	a := uuid.New()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, r := range []struct {
		email     string
		companyID *uuid.UUID
	}{
		// a legacy shared row in upper case and the company row lowercased
		{"KATE@corp.com", nil},
		{"kate@corp.com", &a},
		// the other way round
		{"bob@corp.com", nil},
		{"Bob@corp.com", &a},
		// no conflict, lowercased
		{"Ann@corp.com", &a},
	} {
		id := uuid.New()
		at := base.Add(time.Duration(i) * time.Minute)
		e := r.email
		if err := db.Create(&database.Recipient{ID: &id, CreatedAt: &at, UpdatedAt: &at, Email: &e, CompanyID: r.companyID}).Error; err != nil {
			t.Fatal(err)
		}
	}
	report, err := LowercaseRecipientEmails(db, zap.NewNop().Sugar(), false)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if report.ScopeConflicts != 2 || report.EmailsLowercased != 1 || report.RecipientsMerged != 0 {
		t.Fatalf("report %+v, want two conflicts, one lowercased and no merge", report)
	}
	var rows []database.Recipient
	if err := db.Order("email").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rows {
		scope := "shared"
		if r.CompanyID != nil {
			scope = "a"
		}
		got = append(got, scope+" "+*r.Email)
	}
	sort.Strings(got)
	want := []string{"a Bob@corp.com", "a ann@corp.com", "a kate@corp.com", "shared KATE@corp.com", "shared bob@corp.com"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("recipients %q, want %q", got, want)
	}

	// a dry run reports the same conflicts and writes nothing
	report, err = LowercaseRecipientEmails(db, zap.NewNop().Sugar(), true)
	if err != nil || report.ScopeConflicts != 2 || report.EmailsLowercased != 0 {
		t.Fatalf("second run %+v %v, want the two conflicts only", report, err)
	}
}
