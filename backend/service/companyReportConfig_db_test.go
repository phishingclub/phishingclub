package service

import (
	"testing"
	"time"

	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
)

// TestReportConfigRefusesDeletingGroup checks the report delivery can not
// be set to send to a group that is being deleted
func TestReportConfigRefusesDeletingGroup(t *testing.T) {
	f := newDeleteFixture(t)
	f.enableForeignKeys()
	session := authorizedSession(t)
	companyID := f.company("Reports")
	groupID := f.group(&companyID)
	if err := f.groups.RecipientGroupRepository.MarkDeleting(f.ctx, &groupID, time.Now()); err != nil {
		t.Fatalf("mark: %v", err)
	}
	svc := &CompanyReportConfig{
		Common:                        Common{Logger: f.svc.Logger},
		CompanyReportConfigRepository: &repository.CompanyReportConfig{DB: f.db},
		RecipientGroupRepository:      f.groups.RecipientGroupRepository,
		CompanyRepository:             f.companies.CompanyRepository,
	}
	_, err := svc.Upsert(f.ctx, session, &companyID, &model.CompanyReportConfig{
		RecipientGroupID: nullable.NewNullableWithValue(groupID),
	})
	if !isErr(err, errGroupDeleting) {
		t.Fatalf("expected a refused group, got %v", err)
	}
}
