package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/testdb"
	"github.com/phishingclub/phishingclub/vo"
	"go.uber.org/zap/zapcore"
)

func TestAuthorizeExportAudit(t *testing.T) {
	auditLogger, buf := bufferLogger(zapcore.InfoLevel)
	common := Common{Logger: auditLogger}
	// the export event counts the programs it lists
	company := &Company{Common: common, CampaignService: newProgramServiceTest(t).svc.CampaignService}
	recipient := &Recipient{Common: common}
	admin := adminSession(uuid.New(), data.RoleSuperAdministrator)
	other := adminSession(uuid.New(), data.RoleCompanyUser)
	companyID := uuid.New()
	recipientID := uuid.New()

	done, err := company.AuthorizeExport(context.Background(), admin, &companyID)
	if err != nil {
		t.Fatal(err)
	}
	if got := auditEventsNamed(t, buf.String(), "Company.Export"); len(got) != 0 {
		t.Fatalf("nothing is written before the file is built: %v", got)
	}
	done(true)
	done(true)
	done, err = company.AuthorizeExport(context.Background(), admin, nil)
	if err != nil {
		t.Fatal(err)
	}
	done(true)
	if err := recipient.AuthorizeExport(other, &recipientID); err == nil {
		t.Fatal("expected a role without permissions to be refused")
	}

	ce := auditEventsNamed(t, buf.String(), "Company.Export")
	if len(ce) != 2 || ce[0]["result"] != "success" || ce[1]["result"] != "success" {
		t.Fatalf("company export events: %v", ce)
	}
	if d, _ := ce[0]["details"].(map[string]any); d["companyId"] != companyID.String() {
		t.Errorf("company export should name the company: %v", ce[0])
	}
	if d, _ := ce[1]["details"].(map[string]any); d["shared"] != true {
		t.Errorf("shared export should say so: %v", ce[1])
	}
	// an export whose file was not built is written as failed
	done, err = company.AuthorizeExport(context.Background(), admin, &companyID)
	if err != nil {
		t.Fatal(err)
	}
	done(false)
	ce = auditEventsNamed(t, buf.String(), "Company.Export")
	if len(ce) != 3 || ce[2]["result"] != "failed" {
		t.Fatalf("an export not built must be written as failed: %v", ce)
	}
	re := auditEventsNamed(t, buf.String(), "Recipient.Export")
	if len(re) != 1 || re[0]["result"] != "denied" {
		t.Fatalf("recipient export events: %v", re)
	}
}

// deleteFixture is a company and recipient group service on the program test
// database
type deleteFixture struct {
	*programTest
	groups    *RecipientGroup
	companies *Company
}

func newDeleteFixture(t *testing.T) *deleteFixture {
	t.Helper()
	p := newProgramLifecycleTest(t, testdb.AutoMigrate(
		&database.Company{},
		&database.Domain{},
		&database.Page{},
		&database.ResourceTag{},
		&database.Email{},
		&database.Attachment{},
		&database.EmailAttachment{},
		&database.APISender{},
		&database.APISenderHeader{},
		&database.Webhook{},
		&database.Script{},
		&database.AllowDeny{},
		&database.Asset{},
		&database.AssetAllowDeny{},
		&database.CompanyReportConfig{},
		&database.ReportSendLog{},
		&database.CompanyScimConfig{},
		&database.Role{},
		&database.User{},
		&database.Passkey{},
		&database.SMTPConfiguration{},
		&database.Proxy{},
		&database.OAuthProvider{},
		&database.RemoteBrowser{},
		&database.ReportTemplate{},
		&database.CompanyPortalPolicy{},
		&database.CompanyPortalPolicyAllowDeny{},
		&database.CompanyPortalSSO{},
		&database.CompanyPortalSSODomain{},
		&database.PortalBranding{},
		&database.Option{},
	))
	log := p.svc.Logger
	common := Common{Logger: log}
	groupRepo := &repository.RecipientGroup{DB: p.db}
	recipientRepo := &repository.Recipient{DB: p.db}
	campaignRepo := &repository.Campaign{DB: p.db}
	programRepo := p.svc.ProgramRepository
	recipients := &Recipient{
		Common:                      common,
		RecipientRepository:         recipientRepo,
		RecipientGroupRepository:    groupRepo,
		CampaignRepository:          campaignRepo,
		CampaignRecipientRepository: &repository.CampaignRecipient{DB: p.db},
		ProgramRepository:           programRepo,
		ProgramService:              p.svc,
	}
	groups := &RecipientGroup{
		Common:                      common,
		CampaignRepository:          campaignRepo,
		CampaignRecipientRepository: &repository.CampaignRecipient{DB: p.db},
		RecipientGroupRepository:    groupRepo,
		RecipientRepository:         recipientRepo,
		RecipientService:            recipients,
		ProgramRepository:           programRepo,
		DB:                          p.db,
	}
	templates := &CampaignTemplate{
		Common:                     common,
		CampaignTemplateRepository: &repository.CampaignTemplate{DB: p.db},
		CampaignRepository:         campaignRepo,
		IdentifierRepository:       &repository.Identifier{DB: p.db},
		ProgramRepository:          programRepo,
		ProgramService:             p.svc,
	}
	p.svc.CampaignTemplateService = templates
	p.svc.CampaignService.CampaignTemplateService = templates
	companyRepo := &repository.Company{DB: p.db}
	p.svc.CompanyRepository = companyRepo
	groups.CompanyRepository = companyRepo
	domainRepo := &repository.Domain{DB: p.db}
	companies := &Company{
		Common: common,
		DomainService: &Domain{
			Common: common, DomainRepository: domainRepo, CompanyRepository: companyRepo,
			CampaignTemplateService: templates, PortalPolicyRepository: &repository.CompanyPortalPolicy{DB: p.db},
			OptionRepository: &repository.Option{DB: p.db},
		},
		PageService: &Page{
			Common: common, PageRepository: &repository.Page{DB: p.db}, CampaignRepository: campaignRepo,
			CampaignTemplateService: templates, DomainRepository: domainRepo, ProgramRepository: programRepo,
		},
		EmailService: &Email{
			Common: common, EmailRepository: &repository.Email{DB: p.db}, RecipientService: recipients,
			CampaignTemplateService: templates,
		},
		APISenderService: &APISender{
			Common: common, CampaignTemplateService: templates, APISenderRepository: &repository.APISender{DB: p.db},
		},
		RecipientService:      recipients,
		RecipientGroupService: groups,
		CampaignService:       p.svc.CampaignService,
		CampaignTemplate:      templates,
		ProgramService:        p.svc,
		AllowDenyService: &AllowDeny{
			Common: common, AllowDenyRepository: &repository.AllowDeny{DB: p.db}, CampaignRepository: campaignRepo,
			ProgramRepository: programRepo, AssetRepository: &repository.Asset{DB: p.db},
			PortalPolicyService: &PortalPolicy{Common: common, PortalPolicyRepository: &repository.CompanyPortalPolicy{DB: p.db}},
		},
		WebhookService: &Webhook{
			Common: common, CampaignRepository: campaignRepo, WebhookRepository: &repository.Webhook{DB: p.db},
			ProgramRepository: programRepo,
		},
		ScriptService: &Script{
			Common: common, CampaignRepository: campaignRepo, ScriptRepository: &repository.Script{DB: p.db},
		},
		AssetService: &Asset{
			Common: common, RootFolder: t.TempDir(), AssetRepository: &repository.Asset{DB: p.db},
			DomainRepository: domainRepo, CompanyRepository: companyRepo,
			AllowDenyRepository: &repository.AllowDeny{DB: p.db},
		},
		CompanyRepository:             companyRepo,
		CompanyReportConfigRepository: &repository.CompanyReportConfig{DB: p.db},
		ReportSendLogRepository:       &repository.ReportSendLog{DB: p.db},
		CompanyScimConfigRepository:   &repository.CompanyScimConfig{DB: p.db},
		PortalPolicyRepository:        &repository.CompanyPortalPolicy{DB: p.db},
		PortalSSORepository:           &repository.CompanyPortalSSO{DB: p.db},
		UserRepository:                &repository.User{DB: p.db},
		PortalHooks:                   NewPortalHooks(),
	}
	companies.AttachmentService = &Attachment{
		Common: common, RootFolder: t.TempDir(), FileService: &File{Common: common},
		AttachmentRepository: &repository.Attachment{DB: p.db}, EmailRepository: &repository.Email{DB: p.db},
		CompanyRepository: companyRepo,
	}
	companies.BrandingService = &Branding{
		Common: common, RootFolder: t.TempDir(), FileService: &File{Common: common},
		OptionRepository:         &repository.Option{DB: p.db},
		PortalBrandingRepository: &repository.PortalBranding{DB: p.db},
		CompanyRepository:        companyRepo,
	}
	companies.DomainService.AssetService = companies.AssetService
	// every service that writes rows of a company refuses a deleting one
	companies.PageService.CompanyRepository = companyRepo
	companies.EmailService.CompanyRepository = companyRepo
	companies.APISenderService.CompanyRepository = companyRepo
	companies.AllowDenyService.CompanyRepository = companyRepo
	companies.WebhookService.CompanyRepository = companyRepo
	companies.ScriptService.CompanyRepository = companyRepo
	templates.CompanyRepository = companyRepo
	recipients.CompanyRepository = companyRepo
	p.svc.CampaignService.CompanyRepository = companyRepo
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = groups.deletes.wait(ctx)
		_ = companies.deletes.wait(ctx)
	})
	return &deleteFixture{programTest: p, groups: groups, companies: companies}
}

func (f *deleteFixture) company(name string) uuid.UUID {
	f.t.Helper()
	now := time.Now().UTC()
	id := uuid.New()
	f.create(&database.Company{ID: id, CreatedAt: &now, UpdatedAt: &now, Name: name, AssetsKey: id.String()})
	return id
}

func (f *deleteFixture) group(companyID *uuid.UUID, members ...uuid.UUID) uuid.UUID {
	f.t.Helper()
	now := time.Now().UTC()
	id := uuid.New()
	f.create(&database.RecipientGroup{ID: &id, CreatedAt: &now, UpdatedAt: &now, Name: "group " + id.String(), CompanyID: companyID})
	for _, m := range members {
		m := m
		f.create(&database.RecipientGroupRecipient{RecipientGroupID: &id, RecipientID: &m})
	}
	return id
}

func (f *deleteFixture) companyRecipient(companyID uuid.UUID, email string) uuid.UUID {
	f.t.Helper()
	id := f.recipient(email)
	if err := f.db.Model(&database.Recipient{}).Where("id = ?", id).Update("company_id", companyID).Error; err != nil {
		f.t.Fatalf("set company: %v", err)
	}
	return id
}

func (f *deleteFixture) exists(row any, id uuid.UUID) bool {
	f.t.Helper()
	var n int64
	if err := f.db.Model(row).Where("id = ?", id).Count(&n).Error; err != nil {
		f.t.Fatalf("count: %v", err)
	}
	return n > 0
}

func (f *deleteFixture) waitDeletes() {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for i := 0; i < 3; i++ {
		if err := f.groups.deletes.wait(ctx); err != nil {
			f.t.Fatalf("group deletes: %v", err)
		}
		if err := f.companies.deletes.wait(ctx); err != nil {
			f.t.Fatalf("company deletes: %v", err)
		}
		mustSettle(f.t, f.svc)
	}
}

func (f *deleteFixture) groupRow(id uuid.UUID) database.RecipientGroup {
	f.t.Helper()
	var row database.RecipientGroup
	if err := f.db.Where("id = ?", id).First(&row).Error; err != nil {
		f.t.Fatalf("load group: %v", err)
	}
	return row
}

// TestCompanyDeleteInBackground checks a company delete marks the company,
// refuses a rename while it is marked, and removes the company with its
// programs, groups and recipients in the background, also after a restart
func TestCompanyDeleteInBackground(t *testing.T) {
	f := newDeleteFixture(t)
	session := authorizedSession(t)
	companyID := f.company("Acme")
	alice := f.companyRecipient(companyID, "alice@acme.example")
	groupID := f.group(&companyID, alice)
	programID := f.program(model.ProgramLoopComplete)
	if err := f.db.Model(&database.Program{}).Where("id = ?", programID).Update("company_id", companyID).Error; err != nil {
		t.Fatalf("program company: %v", err)
	}
	stepID := f.step(programID, 0, true)
	campaignID := f.stepCampaign(programID, stepID, 0)
	f.send(campaignID, alice, true)

	if err := f.companies.CompanyRepository.MarkDeleting(f.ctx, &companyID, time.Now()); err != nil {
		t.Fatalf("mark: %v", err)
	}
	name := vo.NewString64Must("Renamed")
	if err := f.companies.UpdateByID(f.ctx, session, &companyID, &model.Company{Name: nullable.NewNullableWithValue(*name)}); !isErr(err, errCompanyDeleting) {
		t.Fatalf("expected a refused rename, got %v", err)
	}
	// the task runner pass finishes a marked company, as after a restart
	if err := f.companies.FinishDeletesInBackground(f.ctx, session); err != nil {
		t.Fatalf("finish: %v", err)
	}
	f.waitDeletes()
	for what, gone := range map[string]bool{
		"company":   !f.exists(&database.Company{}, companyID),
		"group":     !f.exists(&database.RecipientGroup{}, groupID),
		"recipient": !f.exists(&database.Recipient{}, alice),
		"program":   !f.exists(&database.Program{}, programID),
		"campaign":  !f.exists(&database.Campaign{}, campaignID),
	} {
		if !gone {
			t.Fatalf("the company delete must remove the %s", what)
		}
	}

	// a delete request marks the company and the pass removes it
	other := f.company("Other")
	if _, err := f.companies.DeleteByID(f.ctx, session, &other); err != nil {
		t.Fatalf("delete: %v", err)
	}
	f.waitDeletes()
	if f.exists(&database.Company{}, other) {
		t.Fatal("the background delete must remove the company")
	}
	if _, err := f.companies.DeleteByID(f.ctx, unauthorizedSession(t), &other); !errors.Is(err, errs.ErrAuthorizationFailed) {
		t.Fatalf("expected a refused delete, got %v", err)
	}
}

// isErr reports whether err is a validation error that wraps target
func isErr(err, target error) bool {
	var v errs.ValidationError
	return errors.As(err, &v) && errors.Is(v.Err, target)
}

// enableForeignKeys turns foreign keys on, as in production. The pool is one
// connection so the setting holds for every query.
func (f *deleteFixture) enableForeignKeys() {
	f.t.Helper()
	sqlDB, err := f.db.DB()
	if err != nil {
		f.t.Fatalf("db: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := testdb.SetForeignKeys(f.db, true); err != nil {
		f.t.Fatalf("foreign keys: %v", err)
	}
}

func (f *deleteFixture) reportTemplate(companyID uuid.UUID) uuid.UUID {
	f.t.Helper()
	now := time.Now().UTC()
	id := uuid.New()
	f.create(&database.ReportTemplate{ID: &id, CreatedAt: &now, UpdatedAt: &now, CompanyID: &companyID, Content: "x"})
	return id
}

// TestCompanyDeleteWithForeignKeys checks with foreign keys on that a
// company holding rows its delete does not remove is refused up front and
// named, that the SCIM config goes with the company, and that a row added
// after the mark makes the delete wait with its mark kept and the reason
// shown, and the delete goes on once the row is removed
func TestCompanyDeleteWithForeignKeys(t *testing.T) {
	f := newDeleteFixture(t)
	f.enableForeignKeys()
	session := authorizedSession(t)
	companyID := f.company("Blocked")
	templateID := f.reportTemplate(companyID)

	_, err := f.companies.DeleteByID(f.ctx, session, &companyID)
	var v errs.ValidationError
	if !errors.As(err, &v) || !strings.Contains(v.Err.Error(), "report templates") {
		t.Fatalf("expected a refusal naming the report templates, got %v", err)
	}
	if row := f.companyRow(companyID); row.DeletingAt != nil {
		t.Fatal("a refused delete must not mark the company")
	}

	// without the template the company and its SCIM config are removed
	if err := f.db.Delete(&database.ReportTemplate{}, "id = ?", templateID).Error; err != nil {
		t.Fatalf("delete template: %v", err)
	}
	now := time.Now().UTC()
	scimID := uuid.New()
	f.create(&database.CompanyScimConfig{ID: &scimID, CreatedAt: &now, UpdatedAt: &now, CompanyID: &companyID, TokenHash: "h", TokenPrefix: "p"})
	if _, err := f.companies.DeleteByID(f.ctx, session, &companyID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	f.waitDeletes()
	if f.exists(&database.Company{}, companyID) || f.exists(&database.CompanyScimConfig{}, scimID) {
		t.Fatal("the company and its SCIM config must be removed")
	}

	// a blocking row added after the mark makes the delete wait, the mark
	// stays and the reason is shown
	late := f.company("Late")
	if err := f.companies.CompanyRepository.MarkDeleting(f.ctx, &late, time.Now()); err != nil {
		t.Fatalf("mark: %v", err)
	}
	lateTemplate := f.reportTemplate(late)
	if err := f.companies.FinishDeletesInBackground(f.ctx, session); err != nil {
		t.Fatalf("finish: %v", err)
	}
	f.waitDeletes()
	if row := f.companyRow(late); row.DeletingAt == nil {
		t.Fatal("the pass must never remove the mark")
	}
	c, err := f.companies.GetByID(f.ctx, session, &late)
	if err != nil || !strings.Contains(c.DeleteFailure, "report templates") {
		t.Fatalf("the company must show why the delete waits, got %+v %v", c, err)
	}
	// new data in a company that is being deleted is refused
	if _, err := refuseDeletingCompany(f.ctx, f.companies.CompanyRepository, &late); !isErr(err, errCompanyDeleting) {
		t.Fatalf("expected new data refused, got %v", err)
	}
	// once the row is removed the delete goes on
	if err := f.db.Delete(&database.ReportTemplate{}, "id = ?", lateTemplate).Error; err != nil {
		t.Fatalf("delete template: %v", err)
	}
	f.companies.deletes.mu.Lock()
	f.companies.deletes.retryAt = nil
	f.companies.deletes.mu.Unlock()
	if err := f.companies.FinishDeletesInBackground(f.ctx, session); err != nil {
		t.Fatalf("finish: %v", err)
	}
	f.waitDeletes()
	if f.exists(&database.Company{}, late) {
		t.Fatal("the delete must go on once the row is removed")
	}
}

func (f *deleteFixture) companyRow(id uuid.UUID) database.Company {
	f.t.Helper()
	var row database.Company
	if err := f.db.Where("id = ?", id).First(&row).Error; err != nil {
		f.t.Fatalf("load company: %v", err)
	}
	return row
}

// TestCompanyDeleteNeverUnmarksAfterRemoval checks with foreign keys on that
// a company delete keeps its mark once it removed something: a busy program
// and a failing last write are tried again until the delete finishes
func TestCompanyDeleteNeverUnmarksAfterRemoval(t *testing.T) {
	f := newDeleteFixture(t)
	f.enableForeignKeys()
	session := authorizedSession(t)
	companyID := f.company("Busy")
	programID := f.program(model.ProgramLoopComplete)
	if err := f.db.Model(&database.Program{}).Where("id = ?", programID).Update("company_id", companyID).Error; err != nil {
		t.Fatalf("program company: %v", err)
	}
	now := time.Now().UTC()
	scimID := uuid.New()
	f.create(&database.CompanyScimConfig{ID: &scimID, CreatedAt: &now, UpdatedAt: &now, CompanyID: &companyID, TokenHash: "h", TokenPrefix: "p"})
	// a close of the program runs now, the delete must wait for it
	f.svc.claimStopping(programID)
	if _, err := f.companies.DeleteByID(f.ctx, session, &companyID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	f.waitDeletes()
	if f.exists(&database.CompanyScimConfig{}, scimID) {
		t.Fatal("the SCIM config goes first")
	}
	if row := f.companyRow(companyID); row.DeletingAt == nil {
		t.Fatal("a delete that removed something must keep its mark")
	}
	f.svc.releaseStopping(programID)

	// the last write fails, the programs are gone and the mark stays
	if err := testdb.CreateFailTrigger(f.db, "fail_company", "BEFORE DELETE", "companies", "", "company delete refused"); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	f.companies.deletes.mu.Lock()
	f.companies.deletes.retryAt = nil
	f.companies.deletes.mu.Unlock()
	if err := f.companies.FinishDeletesInBackground(f.ctx, session); err != nil {
		t.Fatalf("finish: %v", err)
	}
	f.waitDeletes()
	if f.exists(&database.Program{}, programID) {
		t.Fatal("the program must be removed")
	}
	if row := f.companyRow(companyID); row.DeletingAt == nil {
		t.Fatal("a delete that removed something must keep its mark")
	}
	c, err := f.companies.GetByID(f.ctx, session, &companyID)
	if err != nil || c.DeleteFailure == "" {
		t.Fatalf("a delete that is tried again shows why it waits: %+v %v", c, err)
	}
	if err := testdb.DropFailTrigger(f.db, "fail_company", "companies"); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	f.companies.deletes.mu.Lock()
	f.companies.deletes.retryAt = nil
	f.companies.deletes.mu.Unlock()
	if err := f.companies.FinishDeletesInBackground(f.ctx, session); err != nil {
		t.Fatalf("finish: %v", err)
	}
	f.waitDeletes()
	if f.exists(&database.Company{}, companyID) {
		t.Fatal("the delete must finish")
	}
}

// TestCompanyDeleteRemovesStatsAndAttachments checks the manual campaign
// stats are refused while the company is being deleted and removed with it,
// and its attachments are removed with their files, shared ones are kept
func TestCompanyDeleteRemovesStatsAndAttachments(t *testing.T) {
	f := newDeleteFixture(t)
	f.enableForeignKeys()
	session := authorizedSession(t)
	companyID := f.company("Files")
	now := time.Now().UTC()
	statsID := uuid.New()
	f.create(&database.CampaignStats{ID: &statsID, CreatedAt: &now, UpdatedAt: &now, CampaignName: "manual", CompanyID: &companyID})
	att := f.companies.AttachmentService
	attachmentID, sharedID := uuid.New(), uuid.New()
	f.create(&database.Attachment{ID: &attachmentID, CreatedAt: &now, UpdatedAt: &now, CompanyID: &companyID, Filename: "a.pdf"})
	f.create(&database.Attachment{ID: &sharedID, CreatedAt: &now, UpdatedAt: &now, Filename: "s.pdf"})
	dir := filepath.Join(att.RootFolder, companyID.String())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	file := filepath.Join(dir, "a.pdf")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	if err := f.companies.CompanyRepository.MarkDeleting(f.ctx, &companyID, time.Now()); err != nil {
		t.Fatalf("mark: %v", err)
	}
	_, err := f.svc.CampaignService.CreateManualCampaignStats(f.ctx, session, &database.CampaignStats{CampaignName: "late", CompanyID: &companyID})
	if !isErr(err, errCompanyDeleting) {
		t.Fatalf("expected manual stats refused, got %v", err)
	}
	if err := f.companies.FinishDeletesInBackground(f.ctx, session); err != nil {
		t.Fatalf("finish: %v", err)
	}
	f.waitDeletes()
	if f.exists(&database.Company{}, companyID) {
		t.Fatal("the company must be removed")
	}
	if f.exists(&database.CampaignStats{}, statsID) {
		t.Fatal("the manual stats must be removed")
	}
	if f.exists(&database.Attachment{}, attachmentID) {
		t.Fatal("the attachment must be removed")
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("the attachment file must be removed: %v", err)
	}
	if !f.exists(&database.Attachment{}, sharedID) {
		t.Fatal("a shared attachment must be kept")
	}
}

// TestCompanyDeleteWithTemplateLanguages checks with foreign keys on that a
// company whose template has a language row with the company's email and
// pages is removed, with the template, its language rows and the content
func TestCompanyDeleteWithTemplateLanguages(t *testing.T) {
	f := newDeleteFixture(t)
	f.enableForeignKeys()
	session := authorizedSession(t)
	companyID := f.company("Languages")
	now := time.Now().UTC()
	content := func(row any) {
		f.create(row)
	}
	newID := func() *uuid.UUID {
		id := uuid.New()
		return &id
	}
	emailID, deEmailID := newID(), newID()
	pageID, dePageID := newID(), newID()
	for _, id := range []*uuid.UUID{emailID, deEmailID} {
		content(&database.Email{ID: id, CreatedAt: &now, UpdatedAt: &now, Name: "email " + id.String()[:8],
			Content: "x", MailFrom: "a@b.test", Subject: "s", From: "a@b.test", CompanyID: &companyID})
	}
	for _, id := range []*uuid.UUID{pageID, dePageID} {
		content(&database.Page{ID: id, CreatedAt: &now, UpdatedAt: &now, Name: "page " + id.String()[:8],
			Content: "x", CompanyID: &companyID})
	}
	templateID, rowID, urlID := newID(), newID(), newID()
	content(&database.Identifier{ID: urlID, Name: "id" + urlID.String()[:8]})
	content(&database.CampaignTemplate{ID: templateID, CreatedAt: &now, UpdatedAt: &now, Name: "multi",
		CompanyID: &companyID, URLIdentifierID: urlID, EmailID: emailID, LandingPageID: pageID, Language: "en"})
	content(&database.CampaignTemplateLanguage{ID: rowID, CreatedAt: &now, UpdatedAt: &now,
		CampaignTemplateID: templateID, Language: "de", EmailID: deEmailID, LandingPageID: dePageID, IsUsable: true})

	if _, err := f.companies.DeleteByID(f.ctx, session, &companyID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	f.waitDeletes()
	for what, gone := range map[string]bool{
		"company":       !f.exists(&database.Company{}, companyID),
		"template":      !f.exists(&database.CampaignTemplate{}, *templateID),
		"language row":  !f.exists(&database.CampaignTemplateLanguage{}, *rowID),
		"language page": !f.exists(&database.Page{}, *dePageID),
		"language mail": !f.exists(&database.Email{}, *deEmailID),
	} {
		if !gone {
			t.Fatalf("the company delete must remove the %s", what)
		}
	}
}

// TestCompanyDeleteRemovesPortal checks with foreign keys on that a company
// delete removes its company admins and portal policy, its own portal login
// host included, and ends its portal sessions, while a user of another role
// in the company blocks the delete
func TestCompanyDeleteRemovesPortal(t *testing.T) {
	f := newDeleteFixture(t)
	f.enableForeignKeys()
	session := authorizedSession(t)
	sessions := &fakePortalSessions{}
	f.companies.PortalHooks.SetSessionStore(sessions)
	now := time.Now().UTC()
	roles := map[string]uuid.UUID{}
	for _, name := range []string{data.RoleCompanyUser, data.RoleSuperAdministrator} {
		id := uuid.New()
		f.create(&database.Role{ID: &id, Name: name})
		roles[name] = id
	}
	companyID := f.company("Portal")
	domainID := uuid.New()
	f.create(&database.Domain{ID: domainID, CreatedAt: &now, UpdatedAt: &now, Name: "portal.delete.test", Type: model.DomainTypePortal, CompanyID: &companyID})
	policyID := uuid.New()
	set := true
	f.create(&database.CompanyPortalPolicy{ID: &policyID, CreatedAt: &now, UpdatedAt: &now, CompanyID: &companyID, DomainID: &domainID, AllowDenySet: &set})
	// the company's own network filter: the policy goes first, so the list
	// it uses can be deleted
	listID := uuid.New()
	f.create(&database.AllowDeny{ID: &listID, CreatedAt: &now, UpdatedAt: &now, CompanyID: &companyID, Name: "office", Cidrs: "198.51.100.0/24", Allowed: true})
	f.create(&database.CompanyPortalPolicyAllowDeny{PortalPolicyID: &policyID, AllowDenyID: &listID})
	ssoID := uuid.New()
	f.create(&database.CompanyPortalSSO{ID: &ssoID, CreatedAt: &now, UpdatedAt: &now, CompanyID: &companyID, Enabled: true, IssuerURL: "https://idp.test", ClientID: "c"})
	portalSSO := &PortalSSO{}
	portalSSO.storeClient(companyID, "key", nil)
	f.companies.PortalHooks.OnChange(portalSSO.OnPortalChange)
	adminID := uuid.New()
	cuRole := roles[data.RoleCompanyUser]
	f.create(&database.User{ID: &adminID, Name: "A", Username: "portaladmin", Email: "pa@example.test", RoleID: &cuRole, CompanyID: &companyID})
	otherID := uuid.New()
	superRole := roles[data.RoleSuperAdministrator]
	f.create(&database.User{ID: &otherID, Name: "B", Username: "stray", Email: "stray@example.test", RoleID: &superRole, CompanyID: &companyID})

	// portal branding of the company and the global one
	branding := f.companies.BrandingService
	otherCompany := f.company("Other")
	for _, id := range []*uuid.UUID{&companyID, nil, &otherCompany} {
		if err := branding.SetPortalImage(f.ctx, session, id, data.BrandingSlotLoginLogo, testPNG(t, 4, 4)); err != nil {
			t.Fatalf("branding image: %v", err)
		}
		if _, err := branding.SetPortalText(f.ctx, session, id, strp("Title"), nil, nil); err != nil {
			t.Fatalf("branding text: %v", err)
		}
	}
	companyFolder := filepath.Join(branding.RootFolder, "portal", "company", companyID.String())
	if _, err := os.Stat(filepath.Join(companyFolder, "login-logo.png")); err != nil {
		t.Fatalf("company branding image: %v", err)
	}

	_, err := f.companies.DeleteByID(f.ctx, session, &companyID)
	var v errs.ValidationError
	if !errors.As(err, &v) || !strings.Contains(v.Err.Error(), "users") {
		t.Fatalf("a user of another role must block the delete, got %v", err)
	}
	if err := f.db.Model(&database.User{}).Where("id = ?", otherID).Update("company_id", nil).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := f.companies.DeleteByID(f.ctx, session, &companyID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	f.waitDeletes()
	if f.exists(&database.Company{}, companyID) || f.exists(&database.CompanyPortalPolicy{}, policyID) || f.exists(&database.Domain{}, domainID) {
		t.Fatal("the company, its portal policy and its portal domain must be removed")
	}
	if f.exists(&database.CompanyPortalSSO{}, ssoID) {
		t.Fatal("the portal SSO config must be removed")
	}
	if f.exists(&database.AllowDeny{}, listID) {
		t.Fatal("the network filter of the company must be removed")
	}
	if _, cached := portalSSO.clients[companyID]; cached {
		t.Fatal("the SSO client of the company must be dropped")
	}
	var admin database.User
	if err := f.db.Unscoped().Where("id = ?", adminID).First(&admin).Error; err != nil {
		t.Fatal(err)
	}
	if !admin.DeletedAt.Valid || admin.CompanyID != nil {
		t.Fatalf("the company admin must be removed and detached, got %+v", admin)
	}
	if !sessions.expiredCompany(companyID) {
		t.Fatal("the portal sessions of the company must end when it is marked")
	}
	if _, err := os.Stat(companyFolder); !os.IsNotExist(err) {
		t.Fatalf("the portal branding folder of the company must be removed, got %v", err)
	}
	var rows []database.PortalBranding
	if err := f.db.Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("only the global and the other company branding rows must stay, got %d", len(rows))
	}
	for _, r := range rows {
		if r.CompanyID != nil && *r.CompanyID == companyID {
			t.Fatal("the portal branding row of the company must be removed")
		}
	}
	for _, p := range []string{
		filepath.Join(branding.RootFolder, "portal", "global", "login-logo.png"),
		filepath.Join(branding.RootFolder, "portal", "company", otherCompany.String(), "login-logo.png"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("other branding must stay: %v", err)
		}
	}
}

// TestCompanyListPortalState checks the companies list resolves the portal
// state of each company from its own row: on only when the company turned
// it on with a login host
func TestCompanyListPortalState(t *testing.T) {
	f := newPortalFixture(t)
	c3 := f.company("c3")
	host := f.domainOfType("portal-c1.test", model.DomainTypePortal, nil)
	host3 := f.domainOfType("portal-c3.test", model.DomainTypePortal, nil)
	if _, err := f.policy.Upsert(f.ctx, f.session, &f.c1, &model.CompanyPortalPolicy{Enabled: boolp(true), DomainID: &host}); err != nil {
		t.Fatalf("c1: %v", err)
	}
	// a login host alone does not turn the portal on
	if _, err := f.policy.Upsert(f.ctx, f.session, &c3, &model.CompanyPortalPolicy{DomainID: &host3}); err != nil {
		t.Fatalf("c3: %v", err)
	}
	companies := &Company{
		Common:                 f.policy.Common,
		CompanyRepository:      &repository.Company{DB: f.db},
		PortalPolicyRepository: &repository.CompanyPortalPolicy{DB: f.db},
	}
	result, err := companies.GetAll(f.ctx, f.session, &vo.QueryArgs{Limit: 50})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	want := map[uuid.UUID]string{
		f.c1: model.PortalStateOn,
		f.c2: model.PortalStateOff,
		c3:   model.PortalStateOff,
	}
	for _, c := range result.Rows {
		id := c.ID.MustGet()
		if c.PortalState != want[id] {
			t.Fatalf("company %s: want state %q, got %q", id, want[id], c.PortalState)
		}
	}
	if len(result.Rows) != len(want) {
		t.Fatalf("want %d companies, got %d", len(want), len(result.Rows))
	}
}
