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
		&database.ProgramEnrollment{},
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
		&database.ProgramEnrollment{},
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
		&database.ProgramEnrollment{},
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

// TestLowercaseRecipientEmailsMovesEnrollments checks the merge keeps the
// program enrollments of a merged recipient: an enrollment in a program the
// survivor is not in moves to the survivor, one in a program the survivor is
// already in is dropped, and no enrollment is left pointing at a removed
// recipient
func TestLowercaseRecipientEmailsMovesEnrollments(t *testing.T) {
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
		&database.ProgramEnrollment{},
	); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	survivor, merged := uuid.New(), uuid.New()
	for i, r := range []struct {
		id    uuid.UUID
		email string
	}{
		{survivor, "kate@corp.com"},
		{merged, "Kate@corp.com"},
	} {
		id, e := r.id, r.email
		at := base.Add(time.Duration(i) * time.Minute)
		if err := db.Create(&database.Recipient{ID: &id, CreatedAt: &at, UpdatedAt: &at, Email: &e}).Error; err != nil {
			t.Fatal(err)
		}
	}
	shared, onlyMerged := uuid.New(), uuid.New()
	enroll := func(programID, recipientID uuid.UUID, position int) uuid.UUID {
		t.Helper()
		id, p, r := uuid.New(), programID, recipientID
		if err := db.Create(&database.ProgramEnrollment{
			ID: &id, CreatedAt: &base, UpdatedAt: &base,
			ProgramID: &p, RecipientID: &r, Position: position, Status: "active",
		}).Error; err != nil {
			t.Fatal(err)
		}
		return id
	}
	survivorShared := enroll(shared, survivor, 1)
	mergedShared := enroll(shared, merged, 2)
	mergedOnly := enroll(onlyMerged, merged, 3)

	report, err := LowercaseRecipientEmails(db, zap.NewNop().Sugar(), false)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if report.RecipientsMerged != 1 {
		t.Fatalf("report %+v, want one merge", report)
	}
	var rows []database.ProgramEnrollment
	if err := db.Order("position").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	got := map[uuid.UUID]uuid.UUID{}
	for _, row := range rows {
		if row.RecipientID == nil || *row.RecipientID != survivor {
			t.Fatalf("enrollment %s points at %v, want the survivor %s", row.ID, row.RecipientID, survivor)
		}
		got[*row.ID] = *row.ProgramID
	}
	if len(got) != 2 || got[survivorShared] != shared || got[mergedOnly] != onlyMerged {
		t.Fatalf("enrollments %v, want the survivor's in the shared program and the moved one", got)
	}
	if _, ok := got[mergedShared]; ok {
		t.Fatal("the merged recipient's enrollment in a program the survivor is in must be dropped")
	}
}
