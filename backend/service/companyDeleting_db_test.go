package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/vo"
)

// TestCompanyDeletingRefusesWrites checks a company marked as being deleted
// takes no new pages, groups or program copies
func TestCompanyDeletingRefusesWrites(t *testing.T) {
	f := newDeleteFixture(t)
	f.enableForeignKeys()
	session := authorizedSession(t)
	companyID := f.company("Inert")
	programID := f.program(model.ProgramLoopComplete)
	if err := f.companies.CompanyRepository.MarkDeleting(f.ctx, &companyID, time.Now()); err != nil {
		t.Fatalf("mark: %v", err)
	}
	pageName := vo.NewString64Must("page")
	_, err := f.companies.PageService.Create(f.ctx, session, &model.Page{
		Name: nullable.NewNullableWithValue(*pageName), CompanyID: nullable.NewNullableWithValue(companyID),
	})
	if !isErr(err, errCompanyDeleting) {
		t.Fatalf("expected a refused page, got %v", err)
	}
	groupName := vo.NewString127Must("group")
	_, err = f.groups.Create(f.ctx, session, &model.RecipientGroup{
		Name: nullable.NewNullableWithValue(*groupName), CompanyID: nullable.NewNullableWithValue(companyID),
	})
	if !isErr(err, errCompanyDeleting) {
		t.Fatalf("expected a refused group, got %v", err)
	}
	_, err = f.svc.Clone(f.ctx, session, &programID, *vo.NewString64Must("copy"), &companyID)
	if !isErr(err, errCompanyDeleting) {
		t.Fatalf("expected a refused copy, got %v", err)
	}
}

// TestDeletingCompanyStopsSending checks a company marked as being deleted
// sends nothing more: its due sends are not read or claimed and its programs
// are not advanced or enrolled
func TestDeletingCompanyStopsSending(t *testing.T) {
	f := newDeleteFixture(t)
	f.enableForeignKeys()
	companyID := f.company("Quiet")
	alice := f.companyRecipient(companyID, "gina@quiet.example")
	now := time.Now().UTC()
	campaignID := uuid.New()
	f.create(&database.Campaign{ID: &campaignID, CreatedAt: &now, UpdatedAt: &now, Name: "campaign " + campaignID.String(), CompanyID: &companyID})
	due := f.sendAt(campaignID, alice, time.Now().Add(-time.Minute), false)
	programID := f.program(model.ProgramLoopComplete)
	if err := f.db.Model(&database.Program{}).Where("id = ?", programID).Update("company_id", companyID).Error; err != nil {
		t.Fatalf("program company: %v", err)
	}
	f.enroll(programID, alice, 0)
	sends := &repository.CampaignRecipient{DB: f.db}
	before, err := sends.GetUnsendRecipientsForSending(f.ctx, 100, &repository.CampaignRecipientOption{})
	if err != nil || len(before) != 1 {
		t.Fatalf("the due send must be read before the mark: %d %v", len(before), err)
	}
	if err := f.companies.CompanyRepository.MarkDeleting(f.ctx, &companyID, time.Now()); err != nil {
		t.Fatalf("mark: %v", err)
	}
	after, err := sends.GetUnsendRecipientsForSending(f.ctx, 100, &repository.CampaignRecipientOption{})
	if err != nil || len(after) != 0 {
		t.Fatalf("a deleting company sends nothing, read %d %v", len(after), err)
	}
	if ok, err := sends.ClaimForSending(f.ctx, &due, time.Now()); err != nil || ok {
		t.Fatalf("a send read before the mark must not be claimed: %v %v", ok, err)
	}
	enrollments, err := f.svc.ProgramRepository.GetDueEnrollments(f.ctx, time.Now().Add(time.Hour), 100)
	if err != nil || len(enrollments) != 0 {
		t.Fatalf("a program of a deleting company is not advanced: %d %v", len(enrollments), err)
	}
	active, err := f.svc.ProgramRepository.GetActivePrograms(f.ctx, time.Now())
	if err != nil || len(active) != 0 {
		t.Fatalf("a program of a deleting company enrolls nobody: %d %v", len(active), err)
	}
}
