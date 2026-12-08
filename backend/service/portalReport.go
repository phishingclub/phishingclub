package service

import (
	"bytes"
	"context"
	"strconv"
	"text/template"
	"time"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/embedded"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"gorm.io/gorm"
)

// ErrPortalReportBusy is a report PDF asked for while another one of the
// same company is being made
var ErrPortalReportBusy = errors.New("A report is being generated, try again in a moment")

// portalReportTimeout bounds a portal report PDF, so it can not hold a report
// browser for long
const portalReportTimeout = programReportPDFTimeout

// portalReportView is what a company portal report may show beyond the
// totals: results by group from grouped detail, one row per person only at
// named detail, and only the recipients of the company
type portalReportView struct {
	companyID uuid.UUID
	grouped   bool
	named     bool
}

func portalReportViewOf(companyID uuid.UUID, policy *model.ResolvedPortalPolicy) portalReportView {
	return portalReportView{companyID: companyID, grouped: portalShowsGroups(policy), named: portalShowsNamed(policy)}
}

// AcquireReportSlot takes the one report PDF a company may have in the making
// at a time from the portal, so a company admin can not hold every report
// browser. ok is false when the slot is taken; release gives it back.
func (s *Portal) AcquireReportSlot(companyID uuid.UUID) (release func(), ok bool) {
	if _, taken := s.reportBusy.LoadOrStore(companyID, struct{}{}); taken {
		return nil, false
	}
	return func() { s.reportBusy.Delete(companyID) }, true
}

// portalReportGroups prepares results by group for a portal report: below
// named detail small groups are merged like an anonymous campaign does
func portalReportGroups(raw []model.CampaignGroupStat, hideOutcomes bool, view portalReportView) []model.CampaignGroupStat {
	if view.named {
		return groupStats(raw, hideOutcomes)
	}
	return suppressSmallGroups(raw, hideOutcomes)
}

// portalReportData builds the report data of a campaign for the company
// portal. It never holds the templates, the phishing domain, the sender, the
// subject or a screenshot; the rest follows view.
func (c *Campaign) portalReportData(
	ctx context.Context,
	campaignID *uuid.UUID,
	view portalReportView,
) (*model.ReportData, string, error) {
	campaign, err := c.CampaignRepository.GetByID(ctx, campaignID, &repository.CampaignOption{WithCompany: true})
	if err != nil {
		return nil, "", errs.Wrap(err)
	}
	if campaign.IsProgramManaged() {
		return nil, "", errs.Wrap(gorm.ErrRecordNotFound)
	}
	stats, err := c.CampaignRepository.GetResultStats(ctx, campaignID)
	if err != nil {
		return nil, "", errs.Wrap(err)
	}
	isTraining := false
	if v, err := campaign.IsTraining.Get(); err == nil {
		isTraining = v
	}
	content := embedded.DefaultReportHTML
	if isTraining {
		content = embedded.DefaultTrainingReportHTML
	}
	if c.ReportTemplateRepository != nil {
		tmpl, err := c.ReportTemplateRepository.GetForCampaign(ctx, &view.companyID, isTraining)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, "", errs.Wrap(err)
		}
		if err == nil {
			if v, err := tmpl.Content.Get(); err == nil {
				content = v.String()
			}
		}
	}
	name := ""
	if n, err := campaign.Name.Get(); err == nil {
		name = n.String()
	}
	companyName := ""
	if campaign.Company != nil {
		if n, err := campaign.Company.Name.Get(); err == nil {
			companyName = n.String()
		}
	}
	isAnon := campaignAnonymous(campaign)
	isAnonymized := campaign.AnonymizedAt.IsSpecified() && !campaign.AnonymizedAt.IsNull()
	hide := isAnon || isAnonymized

	var recipients []model.ReportRecipient
	if view.named && !hide {
		recipients, err = c.CampaignRepository.GetReportRecipientsOfCompany(ctx, campaignID, view.companyID)
		if err != nil {
			return nil, "", errs.Wrap(err)
		}
	}
	var groups, departmentGroups, positionGroups, languageGroups []model.CampaignGroupStat
	groupsBy := "Department"
	if view.grouped {
		raw, err := c.CampaignRepository.GetGroupedResultStats(ctx, campaignID, "department")
		if err != nil {
			return nil, "", errs.Wrap(err)
		}
		departmentGroups = portalReportGroups(raw, hide, view)
		raw, err = c.CampaignRepository.GetGroupedResultStats(ctx, campaignID, "position")
		if err != nil {
			return nil, "", errs.Wrap(err)
		}
		positionGroups = portalReportGroups(raw, hide, view)
		if hasNamedGroups(departmentGroups) {
			groups = departmentGroups
		} else if hasNamedGroups(positionGroups) {
			groups, groupsBy = positionGroups, "Position"
		}
		raw, err = c.CampaignRepository.GetGroupedResultStats(ctx, campaignID, repository.GroupedStatByLanguage)
		if err != nil {
			return nil, "", errs.Wrap(err)
		}
		if len(raw) > 1 {
			languageGroups = sortLanguageGroupStats(portalReportGroups(raw, hide, view))
		}
	}
	rd := buildReportData(name, companyName, campaign, stats, recipients, groups, groupsBy, departmentGroups, positionGroups)
	rd.LanguageGroups = toReportGroupStats(languageGroups)
	rd.Anonymous = hide
	return rd, content, nil
}

// portalReportPDF renders the portal report of a campaign
func (c *Campaign) portalReportPDF(
	ctx context.Context,
	campaignID *uuid.UUID,
	view portalReportView,
) ([]byte, string, error) {
	rd, content, err := c.portalReportData(ctx, campaignID, view)
	if err != nil {
		return nil, "", err
	}
	tmpl, err := template.New("report").Funcs(TemplateFuncs()).Parse(content)
	if err != nil {
		c.Logger.Errorw("failed to parse report template", "error", err)
		return nil, "", errs.Wrap(err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, htmlEscapeReportData(rd)); err != nil {
		c.Logger.Errorw("failed to execute report template", "error", err)
		return nil, "", errs.Wrap(err)
	}
	htmlContent := buf.String()
	rb := newReportBrowser(ctx, c.RemoteBrowserExecPath, c.Logger)
	defer rb.close()
	rb.useAssets(loadReportAssets(ctx, c.DomainService, &view.companyID, c.Logger))
	pdf, err := rb.renderPDF(htmlContent)
	if err != nil {
		c.Logger.Errorw("failed to render portal report PDF", "error", err)
		return nil, "", reportPDFError(err)
	}
	return pdf, reportPDFFilename(htmlContent, ""), nil
}

// portalReportData builds the report data of a program for the company
// portal over its whole run: no template names, no results by template, no
// repeat offenders, as the portal program page, and the recipient groups as
// a count only
func (s *Program) portalReportData(ctx context.Context, program *model.Program, now time.Time) (*programReportData, error) {
	results, err := s.programResults(ctx, nil, program, now, nil, nil)
	if err != nil {
		return nil, err
	}
	setup := &programReportSetup{CompanyName: s.programCompanyName(ctx, program)}
	d := programReportFromResults(program, setup, results, now, nil, nil)
	d.Templates, d.TemplatesTotal = nil, 0
	cards := d.Results[:0]
	for _, l := range d.Results {
		if l.Label != programReportRepeatOffenders {
			cards = append(cards, l)
		}
	}
	d.Results = cards
	d.HasRepeatOffenders = false
	for i := range d.Details {
		if d.Details[i].Label == "Groups" {
			d.Details[i].Value = strconv.Itoa(len(program.RecipientGroups))
		}
	}
	return d, nil
}

// portalReportPDF renders the portal report of a program
func (s *Program) portalReportPDF(ctx context.Context, program *model.Program, now time.Time) ([]byte, string, error) {
	d, err := s.portalReportData(ctx, program, now)
	if err != nil {
		return nil, "", err
	}
	htmlContent, err := s.renderProgramReport(ctx, program, d)
	if err != nil {
		return nil, "", err
	}
	rb := newReportBrowser(ctx, s.RemoteBrowserExecPath, s.Logger)
	defer rb.close()
	rb.useAssets(s.reportAssets(ctx, program))
	pdf, err := rb.renderPDF(htmlContent)
	if err != nil {
		s.Logger.Errorw("failed to render portal program report PDF", "error", err)
		return nil, "", reportPDFError(err)
	}
	return pdf, reportPDFFilename(htmlContent, ""), nil
}

// campaignReport checks the policy and the campaign give a report PDF and
// returns what it may show. A refusal by the policy is ErrPortalForbidden.
func (s *Portal) campaignReport(ctx context.Context, ps *model.PortalSession, id uuid.UUID) (portalReportView, error) {
	companyID, policy, err := portalScope(ps)
	if err != nil {
		return portalReportView{}, err
	}
	if !policy.DownloadReports {
		return portalReportView{}, ErrPortalForbidden
	}
	row, err := s.campaignFor(ctx, ps, id, time.Now())
	if err != nil {
		return portalReportView{}, err
	}
	if row.ClosedAt == nil {
		return portalReportView{}, ErrPortalForbidden
	}
	if !s.reportsEnabled(ctx) {
		return portalReportView{}, errs.Wrap(gorm.ErrRecordNotFound)
	}
	return portalReportViewOf(companyID, policy), nil
}

// CampaignReportData returns the data the portal report PDF of a campaign is
// rendered from, after the checks of the download
func (s *Portal) CampaignReportData(ctx context.Context, ps *model.PortalSession, id uuid.UUID) (*model.ReportData, error) {
	view, err := s.campaignReport(ctx, ps, id)
	if err != nil {
		return nil, err
	}
	rd, _, err := s.CampaignService.portalReportData(ctx, &id, view)
	return rd, err
}

// GetCampaignReportPDF renders the report of a closed campaign with the
// report template of the company, as the portal may show it. The download is
// audited.
func (s *Portal) GetCampaignReportPDF(
	ctx context.Context,
	ps *model.PortalSession,
	id uuid.UUID,
) (_ []byte, _ string, err error) {
	if _, _, err := portalScope(ps); err != nil {
		return nil, "", err
	}
	ae := newPortalReadEvent("Portal.CampaignReport", ps)
	ae.Details["campaignId"] = id.String()
	defer s.auditDone(ae, &err)
	view, err := s.campaignReport(ctx, ps, id)
	if errors.Is(err, ErrPortalForbidden) {
		s.AuditLogNotAuthorized(ae)
	}
	if err != nil {
		return nil, "", err
	}
	release, ok := s.AcquireReportSlot(view.companyID)
	if !ok {
		return nil, "", ErrPortalReportBusy
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, portalReportTimeout)
	defer cancel()
	pdf, filename, err := s.CampaignService.portalReportPDF(ctx, &id, view)
	if err != nil {
		return nil, "", err
	}
	s.AuditLogAuthorized(ae)
	return pdf, filename, nil
}

// programReport checks the policy and the program give a report PDF and
// loads the program. A refusal by the policy is ErrPortalForbidden.
func (s *Portal) programReport(ctx context.Context, ps *model.PortalSession, id uuid.UUID, now time.Time) (*model.Program, error) {
	_, policy, err := portalScope(ps)
	if err != nil {
		return nil, err
	}
	if !policy.DownloadReports || !policy.ViewPrograms {
		return nil, ErrPortalForbidden
	}
	row, _, err := s.portalProgram(ctx, ps, id, now)
	if err != nil {
		return nil, err
	}
	if portalProgramState(row, now) == model.PortalStateUpcoming {
		return nil, ErrPortalForbidden
	}
	if !s.reportsEnabled(ctx) {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	return s.loadPortalProgram(ctx, row, &repository.ProgramOption{
		WithSteps:           true,
		WithRecipientGroups: true,
	}, now)
}

// ProgramReportData returns the data the portal report PDF of a program is
// rendered from, after the checks of the download
func (s *Portal) ProgramReportData(ctx context.Context, ps *model.PortalSession, id uuid.UUID) (*programReportData, error) {
	now := time.Now()
	program, err := s.programReport(ctx, ps, id, now)
	if err != nil {
		return nil, err
	}
	return s.ProgramService.portalReportData(ctx, program, now)
}

// GetProgramReportPDF renders the report of a started program over its whole
// run, as the portal may show it. The download is audited.
func (s *Portal) GetProgramReportPDF(
	ctx context.Context,
	ps *model.PortalSession,
	id uuid.UUID,
) (_ []byte, _ string, err error) {
	if _, _, err := portalScope(ps); err != nil {
		return nil, "", err
	}
	ae := newPortalReadEvent("Portal.ProgramReport", ps)
	ae.Details["programId"] = id.String()
	defer s.auditDone(ae, &err)
	now := time.Now()
	program, err := s.programReport(ctx, ps, id, now)
	if errors.Is(err, ErrPortalForbidden) {
		s.AuditLogNotAuthorized(ae)
	}
	if err != nil {
		return nil, "", err
	}
	release, ok := s.AcquireReportSlot(ps.CompanyID)
	if !ok {
		return nil, "", ErrPortalReportBusy
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, portalReportTimeout)
	defer cancel()
	pdf, filename, err := s.ProgramService.portalReportPDF(ctx, program, now)
	if err != nil {
		return nil, "", err
	}
	s.AuditLogAuthorized(ae)
	return pdf, filename, nil
}
