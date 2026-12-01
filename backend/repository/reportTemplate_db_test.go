package repository

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/embedded"
	"github.com/phishingclub/phishingclub/testdb"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// newReportTemplateDB opens a test db with the report template table,
// without the indexes Migrate adds
func newReportTemplateDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "report.db") + "?_foreign_keys=OFF&_busy_timeout=5000"
	db, err := testdb.Open(t, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := db.AutoMigrate(&database.ReportTemplate{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

// addReportTemplate stores a report template and returns its id
func addReportTemplate(t *testing.T, db *gorm.DB, content string, companyID *uuid.UUID, training, program bool) *uuid.UUID {
	t.Helper()
	id := uuid.New()
	now := time.Now()
	if err := db.Create(&database.ReportTemplate{
		ID: &id, CreatedAt: &now, UpdatedAt: &now, Content: content,
		CompanyID: companyID, IsTraining: training, IsProgram: program,
	}).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	return &id
}

// reportTemplateContent reads the content of a stored report template
func reportTemplateContent(t *testing.T, db *gorm.DB, id *uuid.UUID) string {
	t.Helper()
	var row database.ReportTemplate
	if err := db.Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id}).First(&row).Error; err != nil {
		t.Fatalf("read: %v", err)
	}
	return row.Content
}

// TestReportTemplateKinds checks one global and one company template is
// allowed per kind, and the template read for a campaign or a program falls
// back to the global one
func TestReportTemplateKinds(t *testing.T) {
	db := newReportTemplateDB(t)
	if err := (&database.ReportTemplate{}).Migrate(db); err != nil {
		t.Fatalf("indexes: %v", err)
	}
	ctx := context.Background()
	repo := &ReportTemplate{DB: db}
	company := uuid.New()
	add := func(content string, companyID *uuid.UUID, training, program bool) error {
		id := uuid.New()
		now := time.Now()
		return db.Create(&database.ReportTemplate{
			ID: &id, CreatedAt: &now, UpdatedAt: &now, Content: content,
			CompanyID: companyID, IsTraining: training, IsProgram: program,
		}).Error
	}
	for _, r := range []struct {
		content           string
		company           *uuid.UUID
		training, program bool
	}{
		{"sim", nil, false, false},
		{"train", nil, true, false},
		{"prog", nil, false, true},
		{"company prog", &company, false, true},
	} {
		if err := add(r.content, r.company, r.training, r.program); err != nil {
			t.Fatalf("add %s: %v", r.content, err)
		}
	}
	// one global and one per company template per kind
	if err := add("second prog", nil, false, true); err == nil {
		t.Fatalf("a second global program template must be refused")
	}
	if err := add("second company prog", &company, false, true); err == nil {
		t.Fatalf("a second company program template must be refused")
	}
	content := func(companyID *uuid.UUID, training, program bool) string {
		var got string
		if program {
			m, err := repo.GetForProgram(ctx, companyID)
			if err != nil {
				t.Fatalf("program: %v", err)
			}
			got = m.Content.MustGet().String()
		} else {
			m, err := repo.GetForCampaign(ctx, companyID, training)
			if err != nil {
				t.Fatalf("campaign: %v", err)
			}
			got = m.Content.MustGet().String()
		}
		return got
	}
	other := uuid.New()
	cases := []struct {
		company           *uuid.UUID
		training, program bool
		want              string
	}{
		{nil, false, false, "sim"},
		{&company, false, false, "sim"},
		{nil, true, false, "train"},
		{nil, false, true, "prog"},
		{&company, false, true, "company prog"},
		{&other, false, true, "prog"},
	}
	for _, c := range cases {
		if got := content(c.company, c.training, c.program); got != c.want {
			t.Fatalf("got %q want %q", got, c.want)
		}
	}
}

// TestUpgradeGlobalProgramDefault checks that only an unedited global
// program template gets the new default
func TestUpgradeGlobalProgramDefault(t *testing.T) {
	db := newReportTemplateDB(t)
	add := func(content string, companyID *uuid.UUID, program bool) *uuid.UUID {
		return addReportTemplate(t, db, content, companyID, false, program)
	}
	content := func(id *uuid.UUID) string { return reportTemplateContent(t, db, id) }
	earlier := "<p>earlier default</p>"
	current := "<p>current default</p>"
	known := map[string]bool{embedded.ReportContentHash(earlier): true}
	company := uuid.New()
	global := add("\n"+earlier+"\n", nil, true)
	edited := add(earlier+"<p>edited</p>", nil, true)
	companyRow := add(earlier, &company, true)
	campaign := add(earlier, nil, false)
	repo := &ReportTemplate{DB: db}
	if err := repo.UpgradeGlobalProgramDefault(context.Background(), known, embedded.ReportContentHash, current); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	if content(global) != current {
		t.Fatalf("an unedited global program template must get the new default")
	}
	if content(edited) != earlier+"<p>edited</p>" {
		t.Fatalf("an edited global program template must be kept")
	}
	if content(companyRow) != earlier {
		t.Fatalf("a company program template must be kept")
	}
	if content(campaign) != earlier {
		t.Fatalf("a campaign report template must be kept")
	}
}

// TestUpgradeGlobalCampaignDefault checks that only an unedited global
// simulation or training template of the asked kind gets the new default
func TestUpgradeGlobalCampaignDefault(t *testing.T) {
	db := newReportTemplateDB(t)
	add := func(content string, companyID *uuid.UUID, training bool, program bool) *uuid.UUID {
		return addReportTemplate(t, db, content, companyID, training, program)
	}
	content := func(id *uuid.UUID) string { return reportTemplateContent(t, db, id) }
	earlier := "<p>earlier default</p>"
	current := "<p>current default</p>"
	known := map[string]bool{embedded.ReportContentHash(earlier): true}
	company := uuid.New()
	simulation := add(earlier+"\n", nil, false, false)
	edited := add(earlier+"<p>edited</p>", nil, false, false)
	companyRow := add(earlier, &company, false, false)
	training := add(earlier, nil, true, false)
	program := add(earlier, nil, false, true)
	repo := &ReportTemplate{DB: db}
	if err := repo.UpgradeGlobalCampaignDefault(context.Background(), false, known, embedded.ReportContentHash, current); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	if content(simulation) != current {
		t.Fatal("an unedited global simulation template must get the new default")
	}
	if content(edited) != earlier+"<p>edited</p>" {
		t.Fatal("an edited global template must be kept")
	}
	if content(companyRow) != earlier {
		t.Fatal("a company template must be kept")
	}
	if content(training) != earlier || content(program) != earlier {
		t.Fatal("templates of another kind must be kept")
	}
	if err := repo.UpgradeGlobalCampaignDefault(context.Background(), true, known, embedded.ReportContentHash, current); err != nil {
		t.Fatalf("upgrade training: %v", err)
	}
	if content(training) != current || content(program) != earlier {
		t.Fatal("only the unedited global training template must get the new training default")
	}
	// every earlier built in default is upgraded, the current one is not listed
	if embedded.PreviousDefaultReportHashes[embedded.ReportContentHash(embedded.DefaultReportHTML)] ||
		embedded.PreviousDefaultTrainingReportHashes[embedded.ReportContentHash(embedded.DefaultTrainingReportHTML)] {
		t.Fatal("the current default must not be listed as an earlier one")
	}
}
