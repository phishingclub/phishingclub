package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/go-errors/errors"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/lure"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/validate"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
)

// CampaignTemplate is a campaign template service
type CampaignTemplate struct {
	Common
	CampaignTemplateRepository *repository.CampaignTemplate
	CampaignRepository         *repository.Campaign
	IdentifierRepository       *repository.Identifier
	ProgramRepository          *repository.Program
	// ProgramService forgets the cached program results that name a template
	// after it is renamed or deleted
	ProgramService *Program
	// CompanyRepository refuses new data in a company that is being deleted
	CompanyRepository *repository.Company
	// TemplateService checks that the emails of the template languages parse
	// and run, without it they are only parsed
	TemplateService *Template
}

// Create creates a new campaign template
func (c *CampaignTemplate) Create(
	ctx context.Context,
	session *model.Session,
	campaignTemplate *model.CampaignTemplate,
) (_ *uuid.UUID, err error) {
	ae := NewAuditEvent("CampaignTemplate.Create", session)
	defer c.auditDone(ae, &err)
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	// check uniqueness
	var companyID *uuid.UUID
	if cid, err := campaignTemplate.CompanyID.Get(); err == nil {
		companyID = &cid
	}
	unlockCompany, err := refuseDeletingCompany(ctx, c.CompanyRepository, companyID)
	if err != nil {
		return nil, err
	}
	defer unlockCompany()
	name := campaignTemplate.Name.MustGet()
	isOK, err := repository.CheckNameIsUnique(
		ctx,
		c.CampaignRepository.DB,
		"campaign_templates",
		name.String(),
		companyID,
		nil,
	)
	if err != nil {
		c.Logger.Errorw("failed to check campaign template uniqueness", "error", err)
		return nil, errs.Wrap(err)
	}
	if !isOK {
		c.Logger.Debugw("campagin template name is already taken", "error", name.String())
		return nil, validate.WrapErrorWithField(errors.New("is not unique"), "name")
	}
	// if no urlIdentifierID is set, get the id of the name 'id'
	if !campaignTemplate.URLIdentifierID.IsSpecified() || campaignTemplate.URLIdentifierID.IsNull() {
		urlIdentifier, err := c.IdentifierRepository.GetByName(ctx, "id")
		if err != nil {
			c.Logger.Errorw("failed to get url identifier by name", "error", err)
			return nil, errs.Wrap(err)
		}
		campaignTemplate.URLIdentifierID = urlIdentifier.ID
	}
	// if no cookieIdentifierID is set, get the id of the name 'session'
	if !campaignTemplate.StateIdentifierID.IsSpecified() || campaignTemplate.StateIdentifierID.IsNull() {
		stateIdentifier, err := c.IdentifierRepository.GetByName(ctx, "p")
		if err != nil {
			c.Logger.Errorw("failed to get state identifier by name", "error", err)
			return nil, errs.Wrap(err)
		}
		campaignTemplate.StateIdentifierID = stateIdentifier.ID
	}
	// if no path set to ''
	if !campaignTemplate.URLPath.IsSpecified() || campaignTemplate.URLPath.IsNull() {
		campaignTemplate.URLPath = nullable.NewNullableWithValue(*vo.NewURLPathMust(""))
	}
	// default to the query parameter behaviour, so a template created without
	// them keeps producing the URLs it always did
	if !campaignTemplate.LureURLMode.IsSpecified() || campaignTemplate.LureURLMode.IsNull() {
		campaignTemplate.LureURLMode = nullable.NewNullableWithValue(data.LureURLModeQuery)
	}
	if !campaignTemplate.LureCodeAlgo.IsSpecified() || campaignTemplate.LureCodeAlgo.IsNull() {
		campaignTemplate.LureCodeAlgo = nullable.NewNullableWithValue(string(lure.DefaultAlgorithm))
	}
	if !campaignTemplate.LureCodeLength.IsSpecified() || campaignTemplate.LureCodeLength.IsNull() {
		campaignTemplate.LureCodeLength = nullable.NewNullableWithValue(lure.DefaultLength)
	}
	// if no afterLandingPageRedirectURL set to ''
	if !campaignTemplate.AfterLandingPageRedirectURL.IsSpecified() || campaignTemplate.AfterLandingPageRedirectURL.IsNull() {
		campaignTemplate.AfterLandingPageRedirectURL = nullable.NewNullableWithValue(*vo.NewOptionalString255Must(""))
	}
	// validate
	if err := campaignTemplate.Validate(); err != nil {
		c.Logger.Errorw("failed to validate campaign template", "error", err)
		return nil, errs.Wrap(err)
	}
	// every referenced record must be global or owned by the template company
	if err := ValidateCompanyRefs(
		ctx,
		c.CampaignTemplateRepository.DB,
		companyID,
		campaignTemplateCompanyRefs(campaignTemplate),
	); err != nil {
		return nil, err
	}
	if err := c.refusePortalDomain(ctx, campaignTemplate.DomainID); err != nil {
		return nil, err
	}
	languages := languagesOf(campaignTemplate)
	if err := c.validateLanguageEmails(ctx, companyID, languages); err != nil {
		return nil, err
	}
	// create
	id, err := c.CampaignTemplateRepository.Insert(ctx, campaignTemplate)
	if err != nil {
		c.Logger.Errorw("failed to create campaign template", "error", err)
		return nil, errs.Wrap(err)
	}
	ae.Details["id"] = id.String()
	if language := campaignTemplate.TemplateLanguage(); language != "" {
		ae.Details["language"] = language
	}
	if len(languages) > 0 {
		changes := compareLanguages(nil, languages)
		ae.Details["languagesAdded"] = changes.added
	}
	c.AuditLogAuthorized(ae)

	return id, nil
}

// GetByID gets a campaign template by id
func (c *CampaignTemplate) GetByID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
	options *repository.CampaignTemplateOption,
) (*model.CampaignTemplate, error) {
	ae := NewAuditEvent("CampaignTemplate.GetById", session)
	ae.Details["id"] = id.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	// get the campaign template
	tmpl, err := c.CampaignTemplateRepository.GetByID(ctx, id, options)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// a deleted template is looked up in normal use, not an error
		c.Logger.Debugw("campaign template not found", "id", id.String())
		return nil, errs.Wrap(err)
	}
	if err != nil {
		c.Logger.Errorw("failed to get campaign template by id", "error", err)
		return nil, errs.Wrap(err)
	}
	// no audit on read
	return tmpl, nil
}

// GetByIDForLanguage gets a campaign template with the email and pages of the
// language code, see repository.CampaignTemplate.GetByIDForLanguage. A
// template with no usable content in code returns an error that matches
// repository.ErrTemplateLanguageUnavailable.
func (c *CampaignTemplate) GetByIDForLanguage(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
	code string,
	options *repository.CampaignTemplateOption,
) (*model.CampaignTemplate, error) {
	ae := NewAuditEvent("CampaignTemplate.GetById", session)
	ae.Details["id"] = id.String()
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	tmpl, err := c.CampaignTemplateRepository.GetByIDForLanguage(ctx, id, code, options)
	if errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, repository.ErrTemplateLanguageUnavailable) {
		c.Logger.Debugw("campaign template content not found", "id", id.String(), "error", err)
		return nil, errs.Wrap(err)
	}
	if err != nil {
		c.Logger.Errorw("failed to get campaign template by id", "error", err)
		return nil, errs.Wrap(err)
	}
	// no audit on read
	return tmpl, nil
}

// GetByCompanyID gets a campaign templates by company id
func (c *CampaignTemplate) GetByCompanyID(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	options *repository.CampaignTemplateOption,
) (*model.Result[model.CampaignTemplate], error) {
	result := model.NewEmptyResult[model.CampaignTemplate]()
	ae := NewAuditEvent("CampaignTemplate.GetByCompanyID", session)
	if companyID != nil {
		ae.Details["companyId"] = companyID.String()
	}
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return result, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return result, errs.ErrAuthorizationFailed
	}
	// get the campaign template
	result, err = c.CampaignTemplateRepository.GetAllByCompanyID(ctx, companyID, options)
	if err != nil {
		c.Logger.Errorw("failed to get campaign templates by company id", "error", err)
		return result, errs.Wrap(err)
	}
	// no audit on read
	return result, nil
}

// GetAll gets all campaign templates
func (c *CampaignTemplate) GetAll(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	pagination *vo.Pagination,
	options *repository.CampaignTemplateOption,
) (*model.Result[model.CampaignTemplate], error) {
	result := model.NewEmptyResult[model.CampaignTemplate]()
	ae := NewAuditEvent("CampaignTemplate.GetAll", session)
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return result, errs.Wrap(err)
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return result, errs.ErrAuthorizationFailed
	}
	// get all campaign templates
	result, err = c.CampaignTemplateRepository.GetAll(
		ctx,
		companyID,
		options,
	)
	if err != nil {
		c.Logger.Errorw("failed to get all campaign templates", "error", err)
		return result, errs.Wrap(err)
	}
	// no audit on read
	return result, nil
}

// RemoveAPISenderByAPISenderID removes the api sender id ID from a templates
// this makes the templates unusable until a domain has been added.
func (c *CampaignTemplate) removeAPISenderIDBySenderID(
	ctx context.Context,
	session *model.Session,
	apiSenderID *uuid.UUID,
) (err error) {
	ae := NewAuditEvent("CampaignTemplate.RemoveAPISenderIDBySenderID", session)
	defer c.auditDone(ae, &err)
	if apiSenderID != nil {
		ae.Details["apiSenderId"] = apiSenderID.String()
	}
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return err
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}

	// all active campaigns that use this template ID which is becoming unusable due to
	// the domain being removed will be set to close on the next schedule tick.
	templatesAffected, err := c.CampaignTemplateRepository.GetByAPISenderID(
		ctx,
		apiSenderID,
		&repository.CampaignTemplateOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get affected campaign templates", "error", err)
		return err
	}
	templateIDs := []*uuid.UUID{}
	for _, t := range templatesAffected {
		id := t.ID.MustGet()
		templateIDs = append(templateIDs, &id)
	}
	campaignsAffected, err := c.CampaignRepository.GetByTemplateIDs(ctx, templateIDs)
	if err != nil {
		c.Logger.Errorw("failed to get affected campaigns by template IDs", "error", err)
		return err
	}

	// a hidden campaign of a program stays open, its sends wait while the
	// template can not be sent and the program page warns about it
	c.closeCampaignsNow(ctx, ae, campaignsAffected)
	// remove the domain id from the templates
	err = c.CampaignTemplateRepository.RemoveAPISenderIDFromAll(ctx, apiSenderID)
	if err != nil {
		c.Logger.Errorw("failed to remove domain ID from all campaign templates", "error", err)
		return err
	}
	c.AuditLogAuthorized(ae)
	return nil
}

// RemoveDomainByDomainID removes the domain ID from a template
// this makes the template unusable until a domain has been added.
func (c *CampaignTemplate) RemoveDomainByDomainID(
	ctx context.Context,
	session *model.Session,
	domainID *uuid.UUID,
) (err error) {
	ae := NewAuditEvent("CampaignTemplate.RemoveDomainByDomainID", session)
	defer c.auditDone(ae, &err)
	if domainID != nil {
		ae.Details["domainId"] = domainID.String()
	}
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return err
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}

	// all active campaigns that use this template ID which is becoming unusable due to
	// the domain being removed will be set to close on the next schedule tick.
	templatesAffected, err := c.CampaignTemplateRepository.GetByDomainID(
		ctx,
		domainID,
		&repository.CampaignTemplateOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get affected campaign templates", "error", err)
		return err
	}
	templateIDs := []*uuid.UUID{}
	for _, t := range templatesAffected {
		id := t.ID.MustGet()
		templateIDs = append(templateIDs, &id)
	}
	campaignsAffected, err := c.CampaignRepository.GetByTemplateIDs(ctx, templateIDs)
	if err != nil {
		c.Logger.Errorw("failed to get affected campaigns", "error", err)
		return err
	}

	// a hidden campaign of a program stays open, its sends wait while the
	// template can not be sent and the program page warns about it
	c.closeCampaignsNow(ctx, ae, campaignsAffected)
	// remove the domain id from the templates
	err = c.CampaignTemplateRepository.RemoveDomainIDFromAll(ctx, domainID)
	if err != nil {
		c.Logger.Errorw("failed to remove domain ID from all campaign templates", "error", err)
		return err
	}
	c.AuditLogAuthorized(ae)
	return nil
}

// RemoveSmtpBySmtpID removes the smtp configuration ID from a template
// this makes the template unusable until a domain has been added.
func (c *CampaignTemplate) RemoveSmtpBySmtpID(
	ctx context.Context,
	session *model.Session,
	smtpID *uuid.UUID,
) (err error) {
	ae := NewAuditEvent("CampaignTemplate.RemoveSmtpBySmtpID", session)
	defer c.auditDone(ae, &err)
	if smtpID != nil {
		ae.Details["smtpId"] = smtpID.String()
	}
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return err
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	// all active campaigns that use this template ID which is becoming unusable due to
	// the domain being removed will be set to close on the next schedule tick.
	// templatesAffected, err := c.CampaignTemplateRepository.GetBySmtpID(
	templatesAffected, err := c.CampaignTemplateRepository.GetBySmtpID(
		ctx,
		smtpID,
		&repository.CampaignTemplateOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get affected campaign templates", "error", err)
		return err
	}
	templateIDs := []*uuid.UUID{}
	for _, t := range templatesAffected {
		id := t.ID.MustGet()
		templateIDs = append(templateIDs, &id)
	}
	campaignsAffected, err := c.CampaignRepository.GetByTemplateIDs(ctx, templateIDs)
	if err != nil {
		c.Logger.Errorw("failed to get affected campaigns", "error", err)
		return err
	}

	// a hidden campaign of a program stays open, its sends wait while the
	// template can not be sent and the program page warns about it
	c.closeCampaignsNow(ctx, ae, campaignsAffected)
	// remove the domain id from the templates
	err = c.CampaignTemplateRepository.RemoveSmtpIDFromAll(ctx, smtpID)
	if err != nil {
		c.Logger.Errorw("failed to remove domain ID from all campaign templates", "error", err)
		return err
	}
	c.AuditLogAuthorized(ae)
	return nil
}

// RemoveEmailByEmailID removes the email ID from all campaign templates that reference it,
// marks them as not usable, and closes any active campaigns that use those templates.
func (c *CampaignTemplate) RemoveEmailByEmailID(
	ctx context.Context,
	session *model.Session,
	emailID *uuid.UUID,
) (err error) {
	ae := NewAuditEvent("CampaignTemplate.RemoveEmailByEmailID", session)
	defer c.auditDone(ae, &err)
	if emailID != nil {
		ae.Details["emailId"] = emailID.String()
	}
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return err
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	// find all campaign templates that reference this email, on the template
	// or through a language row
	templatesAffected, err := c.CampaignTemplateRepository.GetByEmailID(
		ctx,
		emailID,
		&repository.CampaignTemplateOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get affected campaign templates", "error", err)
		return err
	}
	languageUses, err := c.CampaignTemplateRepository.GetLanguageUsesByEmailID(ctx, emailID)
	if err != nil {
		c.Logger.Errorw("failed to get affected template languages", "error", err)
		return err
	}
	direct := []*uuid.UUID{}
	for _, t := range templatesAffected {
		if v, err := t.EmailID.Get(); err == nil && v == *emailID {
			id := t.ID.MustGet()
			direct = append(direct, &id)
		}
	}
	// close the active campaigns that use the affected templates
	if err := c.closeCampaignsUsingContent(ctx, ae, direct, languageUses); err != nil {
		return err
	}
	// remove the email id from all affected templates
	err = c.CampaignTemplateRepository.RemoveEmailIDFromAll(ctx, emailID)
	if err != nil {
		c.Logger.Errorw("failed to remove email ID from all campaign templates", "error", err)
		return err
	}
	c.AuditLogAuthorized(ae)
	return nil
}

// RemovePagesByPageID removes the page ID from the templates and language
// rows that use it and closes the active campaigns that use them.
func (c *CampaignTemplate) RemovePagesByPageID(
	ctx context.Context,
	session *model.Session,
	pageID *uuid.UUID,
) (err error) {
	ae := NewAuditEvent("CampaignTemplate.RemovePagesByPageID", session)
	defer c.auditDone(ae, &err)
	if pageID != nil {
		ae.Details["pageId"] = pageID.String()
	}
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return err
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}

	// all active campaigns that use a template which is becoming unusable due
	// to the page being removed, on the template or through a language row,
	// are closed
	templatesAffected, err := c.CampaignTemplateRepository.GetByPageID(
		ctx,
		pageID,
		&repository.CampaignTemplateOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get affected campaign templates", "error", err)
		return err
	}
	languageUses, err := c.CampaignTemplateRepository.GetLanguageUsesByPageID(ctx, pageID)
	if err != nil {
		c.Logger.Errorw("failed to get affected template languages", "error", err)
		return err
	}
	direct := []*uuid.UUID{}
	for _, t := range templatesAffected {
		for _, pageOf := range []nullable.Nullable[uuid.UUID]{t.BeforeLandingPageID, t.LandingPageID, t.AfterLandingPageID} {
			if v, err := pageOf.Get(); err == nil && v == *pageID {
				id := t.ID.MustGet()
				direct = append(direct, &id)
				break
			}
		}
	}
	if err := c.closeCampaignsUsingContent(ctx, ae, direct, languageUses); err != nil {
		return err
	}
	// remove the page id from the templates and their language rows
	err = c.CampaignTemplateRepository.RemovePageIDFromAll(ctx, pageID)
	if err != nil {
		c.Logger.Errorw("failed to remove page ID from all campaign templates", "error", err)
		return err
	}
	c.AuditLogAuthorized(ae)
	return nil
}

// closeCampaignsUsingContent closes the active campaigns that use content
// which is being removed. direct are the templates that hold it themselves,
// every campaign using one of them is closed. uses are the language rows that
// hold it, a campaign using such a template is closed when it can reach that
// language, see FilterCampaignsUsingTemplateLanguage. A hidden campaign of a
// program stays open, its sends wait while the content can not be sent and
// the program page warns about it. The audit event gets the closed campaigns
// and the affected template languages.
func (c *CampaignTemplate) closeCampaignsUsingContent(
	ctx context.Context,
	ae *AuditEvent,
	direct []*uuid.UUID,
	uses []repository.TemplateLanguageUse,
) error {
	affected := make([]map[string]string, 0, len(uses))
	for _, use := range uses {
		affected = append(affected, map[string]string{
			"templateId": use.TemplateID.String(),
			"language":   use.Language,
		})
	}
	if len(affected) > 0 {
		ae.Details["affectedTemplateLanguages"] = affected
	}
	toClose := map[uuid.UUID]*model.Campaign{}
	order := []uuid.UUID{}
	add := func(campaign *model.Campaign) {
		if !campaign.IsActive() || campaign.IsProgramManaged() {
			return
		}
		id := campaign.ID.MustGet()
		if _, ok := toClose[id]; ok {
			return
		}
		toClose[id] = campaign
		order = append(order, id)
	}
	campaigns, err := c.CampaignRepository.GetByTemplateIDs(ctx, direct)
	if err != nil {
		c.Logger.Errorw("failed to get affected campaigns", "error", err)
		return err
	}
	for _, campaign := range campaigns {
		add(campaign)
	}
	for _, use := range uses {
		templateID := use.TemplateID
		using, err := c.CampaignRepository.GetByTemplateIDs(ctx, []*uuid.UUID{&templateID})
		if err != nil {
			c.Logger.Errorw("failed to get affected campaigns", "error", err)
			return err
		}
		byID := map[uuid.UUID]*model.Campaign{}
		candidates := []uuid.UUID{}
		for _, campaign := range using {
			if !campaign.IsActive() || campaign.IsProgramManaged() {
				continue
			}
			id := campaign.ID.MustGet()
			if _, ok := toClose[id]; ok {
				continue
			}
			byID[id] = campaign
			candidates = append(candidates, id)
		}
		reach, err := c.CampaignRepository.FilterCampaignsUsingTemplateLanguage(ctx, candidates, templateID, use.Language)
		if err != nil {
			c.Logger.Errorw("failed to get campaigns using the language", "error", err)
			return err
		}
		for _, id := range reach {
			if campaign, ok := byID[id]; ok {
				add(campaign)
			}
		}
	}
	closing := make([]*model.Campaign, 0, len(order))
	for _, campaignID := range order {
		closing = append(closing, toClose[campaignID])
	}
	c.closeCampaignsNow(ctx, ae, closing)
	return nil
}

// closeCampaignsNow closes the given campaigns now because content they use
// is removed, also when a campaign has a later close time. Campaigns that are
// closed already and hidden campaigns of a program are left open. Only the
// close time is written, so changes made since a campaign was loaded are not
// undone. The audit event lists the campaigns that were set to close and the
// ones whose write failed.
func (c *CampaignTemplate) closeCampaignsNow(
	ctx context.Context,
	ae *AuditEvent,
	campaigns []*model.Campaign,
) {
	closedIDs := []string{}
	closeFailedIDs := []string{}
	for _, campaign := range campaigns {
		if campaign == nil || !campaign.IsActive() || campaign.IsProgramManaged() {
			continue
		}
		if err := campaign.CloseNow(); err != nil {
			c.Logger.Debugw("campaign not closed", "error", err)
			continue
		}
		closeAt, err := campaign.CloseAt.Get()
		if err != nil {
			continue
		}
		campaignID := campaign.ID.MustGet()
		if err := c.CampaignRepository.SetCloseAtByID(ctx, &campaignID, closeAt); err != nil {
			c.Logger.Errorw("failed to update closed campaign", "error", err)
			closeFailedIDs = append(closeFailedIDs, campaignID.String())
			continue
		}
		closedIDs = append(closedIDs, campaignID.String())
	}
	// the campaigns this removal closed, set before the next step so a
	// failure after this point still names them
	ae.Details["closedCampaignIds"] = closedIDs
	if len(closeFailedIDs) > 0 {
		ae.Details["closeFailedCampaignIds"] = closeFailedIDs
	}
}

// UpdateByID updates a campaign template by id
func (c *CampaignTemplate) UpdateByID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
	campaignTemplate *model.CampaignTemplate,
) (err error) {
	ae := NewAuditEvent("CampaignTemplate.UpdateByID", session)
	defer c.auditDone(ae, &err)
	ae.Details["id"] = id.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return err
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	/* TODO consider to reintroduce this, but only stop updates towards templates that are used in scheduled or
	   	    not stopped/closed campaigns

	// if this template is used by a campaign, we cannot update it as it has been used for scheduling
	campaignCount, err := c.CampaignRepository.GetCampaignCountByTemplateID(ctx, id)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		c.Logger.Errorw("failed to get campaign by campaign template id","error ,err)
		return err
	}
	if campaignCount > 0 {
		c.Logger.Error("cannot update campaign template as it is used by a campaign")
		s := "campaign"
		if campaignCount > 1 {
			s = "campaigns"
		}
		return validate.WrapErrorWithField(
			fmt.Errorf("template used by %d %s", campaignCount, s),
			"cant update",
		)
	}
	*/

	// get the campaign template and change values
	incoming, err := c.CampaignTemplateRepository.GetByID(ctx, id, nil)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.Logger.Errorw("campaign template not found", "error", err)
		return err
	}
	if err != nil {
		c.Logger.Errorw("failed to update campaign template by id", "error", err)
		return err
	}
	storedRedirectURL := ""
	if v, err := incoming.AfterLandingPageRedirectURL.Get(); err == nil {
		storedRedirectURL = v.String()
	}
	storedMode, storedAlgorithm, storedLength, storedTraining := lureSettingsOf(incoming)
	storedLanguage := incoming.TemplateLanguage()
	storedContent := contentOfTemplate(incoming)
	storedLanguages, err := c.CampaignTemplateRepository.GetLanguagesByTemplateID(ctx, id, false)
	if err != nil {
		c.Logger.Errorw("failed to get campaign template languages", "error", err)
		return err
	}
	// the size of the language list is checked before its refs are read
	if err := model.ValidateTemplateLanguageCount(languagesOf(campaignTemplate)); err != nil {
		return err
	}
	// the company is never changed by an update, so the stored company decides
	// which records the request may reference
	companyID := companyIDPtr(incoming.CompanyID)
	if err := ValidateCompanyRefs(
		ctx,
		c.CampaignTemplateRepository.DB,
		companyID,
		append(
			newCompanyRefs(
				campaignTemplateMainCompanyRefs(campaignTemplate),
				append(campaignTemplateMainCompanyRefs(incoming), templateLanguageCompanyRefs(storedLanguages)...),
			),
			// a language row only reuses without a check what a stored language
			// row holds, not the template's own fields
			newCompanyRefs(
				templateLanguageCompanyRefs(languagesOf(campaignTemplate)),
				templateLanguageCompanyRefs(storedLanguages),
			)...,
		),
	); err != nil {
		return err
	}
	// update the campaign CampaignTemplate
	if v, err := campaignTemplate.Name.Get(); err == nil {
		// check uniqueness
		name := campaignTemplate.Name.MustGet()
		isOK, err := repository.CheckNameIsUnique(
			ctx,
			c.CampaignRepository.DB,
			"campaign_templates",
			name.String(),
			companyID,
			id,
		)
		if err != nil {
			c.Logger.Errorw("failed to check campaign template uniqueness", "error", err)
			return err
		}
		if !isOK {
			c.Logger.Debugw("campagin template name is already taken", "error", name.String())
			return validate.WrapErrorWithField(errors.New("is not unique"), "name")
		}
		incoming.Name.Set(v)
	}
	if err := c.refusePortalDomain(ctx, campaignTemplate.DomainID); err != nil {
		return err
	}
	if campaignTemplate.DomainID.IsSpecified() {
		if v, err := campaignTemplate.DomainID.Get(); err == nil {
			incoming.DomainID.Set(v)
		} else {
			incoming.DomainID.SetNull()
		}
	}
	if campaignTemplate.SMTPConfigurationID.IsSpecified() {
		if v, err := campaignTemplate.SMTPConfigurationID.Get(); err == nil {
			incoming.SMTPConfigurationID.Set(v)
			incoming.APISenderID.SetNull()
		} else {
			incoming.SMTPConfigurationID.SetNull()
		}
	}
	if campaignTemplate.APISenderID.IsSpecified() {
		if v, err := campaignTemplate.APISenderID.Get(); err == nil {
			incoming.APISenderID.Set(v)
			incoming.SMTPConfigurationID.SetNull()
		} else {
			incoming.APISenderID.SetNull()
		}
	}
	if campaignTemplate.EmailID.IsSpecified() {
		if v, err := campaignTemplate.EmailID.Get(); err == nil {
			incoming.EmailID.Set(v)
		} else {
			incoming.EmailID.SetNull()
		}
	}
	if campaignTemplate.BeforeLandingPageID.IsSpecified() {
		if v, err := campaignTemplate.BeforeLandingPageID.Get(); err == nil {
			incoming.BeforeLandingPageID.Set(v)
			incoming.BeforeLandingProxyID.SetNull() // clear proxy if page is set
		} else {
			incoming.BeforeLandingPageID.SetNull()
		}
	}
	if campaignTemplate.BeforeLandingProxyID.IsSpecified() {
		if v, err := campaignTemplate.BeforeLandingProxyID.Get(); err == nil {
			incoming.BeforeLandingProxyID.Set(v)
			incoming.BeforeLandingPageID.SetNull() // clear page if proxy is set
		} else {
			incoming.BeforeLandingProxyID.SetNull()
		}
	}
	if campaignTemplate.LandingPageID.IsSpecified() {
		if v, err := campaignTemplate.LandingPageID.Get(); err == nil {
			incoming.LandingPageID.Set(v)
			incoming.LandingProxyID.SetNull() // clear proxy if page is set
		} else {
			incoming.LandingPageID.SetNull()
		}
	}
	if campaignTemplate.LandingProxyID.IsSpecified() {
		if v, err := campaignTemplate.LandingProxyID.Get(); err == nil {
			incoming.LandingProxyID.Set(v)
			incoming.LandingPageID.SetNull() // clear page if proxy is set
		} else {
			incoming.LandingProxyID.SetNull()
		}
	}
	if campaignTemplate.AfterLandingPageID.IsSpecified() {
		if v, err := campaignTemplate.AfterLandingPageID.Get(); err == nil {
			incoming.AfterLandingPageID.Set(v)
			incoming.AfterLandingProxyID.SetNull() // clear proxy if page is set
		} else {
			incoming.AfterLandingPageID.SetNull()
		}
	}
	if campaignTemplate.AfterLandingProxyID.IsSpecified() {
		if v, err := campaignTemplate.AfterLandingProxyID.Get(); err == nil {
			incoming.AfterLandingProxyID.Set(v)
			incoming.AfterLandingPageID.SetNull() // clear page if proxy is set
		} else {
			incoming.AfterLandingProxyID.SetNull()
		}
	}
	if campaignTemplate.AfterLandingPageRedirectURL.IsSpecified() {
		if v, err := campaignTemplate.AfterLandingPageRedirectURL.Get(); err == nil {
			incoming.AfterLandingPageRedirectURL.Set(v)
		} else {
			// if AfterLandingPageRedirectURL is null, set to empty string
			incoming.AfterLandingPageRedirectURL.Set(*vo.NewOptionalString255Must(""))
		}
	}
	if v, err := campaignTemplate.URLIdentifierID.Get(); err == nil {
		incoming.URLIdentifierID.Set(v)
	}
	if v, err := campaignTemplate.StateIdentifierID.Get(); err == nil {
		incoming.StateIdentifierID.Set(v)
	}
	if campaignTemplate.URLPath.IsSpecified() {
		if v, err := campaignTemplate.URLPath.Get(); err == nil {
			incoming.URLPath.Set(v)
		} else {
			// if URLPath is null, set to empty string
			incoming.URLPath.Set(*vo.NewURLPathMust(""))
		}
	}
	if v, err := campaignTemplate.LureURLMode.Get(); err == nil {
		incoming.LureURLMode.Set(v)
	}
	if v, err := campaignTemplate.LureCodeAlgo.Get(); err == nil {
		incoming.LureCodeAlgo.Set(v)
	}
	if v, err := campaignTemplate.LureCodeLength.Get(); err == nil {
		incoming.LureCodeLength.Set(v)
	}
	if v, err := campaignTemplate.IsTraining.Get(); err == nil {
		incoming.IsTraining.Set(v)
	}
	if campaignTemplate.Language.IsSpecified() {
		incoming.Language.Set(model.NormalizeLanguageCode(campaignTemplate.TemplateLanguage()))
	}
	// given languages replace the stored rows as a whole
	incoming.Languages = campaignTemplate.Languages
	// templates in one pool must keep the same lure and training settings
	mode, algorithm, length, training := lureSettingsOf(incoming)
	if mode != storedMode || algorithm != storedAlgorithm || length != storedLength || training != storedTraining {
		names, err := c.CampaignRepository.GetOpenCampaignNamesSharingTemplate(ctx, id, 4)
		if err != nil {
			c.Logger.Errorw("failed to check campaign template pools", "error", err)
			return err
		}
		if len(names) > 0 {
			listed := names
			if len(listed) > 3 {
				listed = listed[:3]
			}
			text := strings.Join(listed, ", ")
			if len(names) > 3 {
				text += " and more"
			}
			return validate.WrapErrorWithField(
				fmt.Errorf(
					"the lure and training settings can not change while the template shares a pool with other templates in open campaigns: %s",
					text,
				),
				"lureURLMode",
			)
		}
		// a program copies the settings to its campaigns when it makes them,
		// so a change would count its later sends as the other kind
		if c.ProgramRepository != nil {
			programs, err := c.ProgramRepository.GetStartedUsingTemplate(ctx, id)
			if err != nil {
				c.Logger.Errorw("failed to check programs using the campaign template", "error", err)
				return err
			}
			if len(programs) > 0 {
				listed := []string{}
				for i, p := range programs {
					if i == 3 {
						break
					}
					listed = append(listed, p.Name)
				}
				text := strings.Join(listed, ", ")
				if len(programs) > 3 {
					text += " and more"
				}
				return validate.WrapErrorWithField(
					fmt.Errorf(
						"the lure and training settings can not change while the template is used by programs that have started and are not closed: %s",
						text,
					),
					"lureURLMode",
				)
			}
		}
	}
	// validate
	if err := incoming.ValidateUpdate(storedRedirectURL); err != nil {
		c.Logger.Errorw("failed to validate campaign template", "error", err)
		return err
	}
	// the languages after the update, the stored rows when none are sent
	newLanguage := incoming.TemplateLanguage()
	finalLanguages := storedLanguages
	if incoming.Languages.IsSpecified() {
		finalLanguages = languagesOf(incoming)
		if err := c.validateLanguageEmails(ctx, companyID, languageEmailChanged(storedLanguages, finalLanguages)); err != nil {
			return err
		}
	} else if err := checkStoredLanguages(newLanguage, storedLanguages); err != nil {
		return err
	} else if err := checkStoredLanguageStages(model.StagesOf(incoming), storedLanguages); err != nil {
		return err
	}
	// a language people are stamped with must keep its content until they are
	// sent to
	gone := goneLanguages(
		storedLanguage,
		newLanguage,
		repository.LanguageCodes(storedLanguages),
		repository.LanguageCodes(finalLanguages),
	)
	// recipients with no language get the template's own content. When that
	// content moves to another code they are stamped with the code that now
	// holds what they were getting, in every campaign and program
	nullStamp := nullStampLanguage(storedLanguage, newLanguage, storedContent, incoming, finalLanguages)
	if err := c.refuseGoneLanguagesInUse(ctx, id, companyID, gone, nullStamp); err != nil {
		return err
	}
	stamped, err := c.CampaignTemplateRepository.UpdateByIDStampingNull(
		ctx,
		id,
		incoming,
		nullStamp,
	)
	if err != nil {
		c.Logger.Errorw("failed to update campaign template by id", "error", err)
		return err
	}
	if storedLanguage != newLanguage {
		ae.Details["previousLanguage"] = storedLanguage
		ae.Details["language"] = newLanguage
	}
	if stamped > 0 {
		ae.Details["noLanguageStamped"] = stamped
		ae.Details["noLanguageStampedWith"] = nullStamp
	}
	if incoming.Languages.IsSpecified() {
		changes := compareLanguages(storedLanguages, finalLanguages)
		if len(changes.added) > 0 {
			ae.Details["languagesAdded"] = changes.added
		}
		if len(changes.removed) > 0 {
			ae.Details["languagesRemoved"] = changes.removed
		}
		if len(changes.changed) > 0 {
			ae.Details["languagesChanged"] = changes.changed
		}
	}
	// the program results name the template and its languages. The kept
	// facts hold the language of each send, so they are read again when sends
	// were stamped or the template language changed
	if stamped > 0 || storedLanguage != newLanguage {
		c.ProgramService.ForgetTemplateFacts(id)
	} else {
		c.ProgramService.ForgetTemplateResults(id)
	}
	c.AuditLogAuthorized(ae)

	return nil
}

// DeleteByID deletes a campaign template by id
func (c *CampaignTemplate) DeleteByID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
) (err error) {
	ae := NewAuditEvent("CampaignTemplate.DeleteByID", session)
	addDeleteOrigin(ctx, ae)
	defer c.auditDone(ae, &err)
	ae.Details["id"] = id.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return err
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}

	// a program step needs its template, so the step must be removed first
	if c.ProgramRepository != nil {
		programNames, err := c.ProgramRepository.GetNamesByCampaignTemplateID(ctx, id)
		if err != nil {
			c.Logger.Errorw("failed to get programs using the campaign template", "error", err)
			return errs.Wrap(err)
		}
		if len(programNames) > 0 {
			return errs.NewValidationError(errors.Errorf(
				"template is used by program: %s. Remove it from the program steps first",
				strings.Join(programNames, ", "),
			))
		}
	}
	// all active campaigns that use this template ID which is becoming unusable due to
	// the domain being removed will be set to close on the next schedule tick.
	campaignsAffected, err := c.CampaignRepository.GetByTemplateIDs(
		ctx,
		[]*uuid.UUID{id},
	)
	if err != nil {
		c.Logger.Errorw(
			"failed to get campaign affected by template deletion",
			"error", err,
		)
		ae.Details["step"] = "failed to find the campaigns using the template"
		c.AuditLogFailed(ae, err)
		return err
	}
	affectedIDs := []string{}
	for _, campaign := range campaignsAffected {
		if v, err := campaign.ID.Get(); err == nil {
			affectedIDs = append(affectedIDs, v.String())
		}
	}
	// the campaigns closed here or changed by the pool removal below
	ae.Details["campaignIds"] = affectedIDs
	for _, campaign := range campaignsAffected {
		if !campaign.IsActive() {
			continue
		}
		// a campaign that loses a template closes now, also when it already
		// had a later close time
		err := campaign.CloseNow()
		if err != nil {
			c.Logger.Errorw("failed to close campaign", "error", err)
		}
		campaignID := campaign.ID.MustGet()
		// only the close time is written, so a sender or pool change that ran
		// since this campaign was loaded is not undone
		closeAt, getErr := campaign.CloseAt.Get()
		if getErr != nil {
			continue
		}
		err = c.CampaignRepository.SetCloseAtByID(ctx, &campaignID, closeAt)
		if err != nil {
			// the template stays, so no campaign keeps running on a deleted one
			c.Logger.Errorw("failed to update closed campaign", "error", err)
			ae.Details["step"] = "failed to close a campaign using the template"
			c.AuditLogFailed(ae, err)
			return err
		}
	}
	// remove the template from every campaign pool. a campaign whose first
	// template it was moves to the next one in its pool, or has none.
	err = c.CampaignRepository.RemoveTemplateFromPools(
		ctx,
		id,
	)
	if err != nil {
		c.Logger.Errorw("failed to remove template from campaign pools", "error", err)
		// the campaigns above are already closed, so that is audited
		ae.Details["step"] = "failed to remove the template from campaign pools"
		c.AuditLogFailed(ae, err)
		return err
	}
	// a closed program keeps its results but no longer holds the template, its
	// step is removed so the template can go
	if c.ProgramRepository != nil {
		if err = c.ProgramRepository.RemoveCampaignTemplateFromClosedPrograms(ctx, id); err != nil {
			c.Logger.Errorw("failed to remove the template from closed programs", "error", err)
			ae.Details["step"] = "failed to remove the template from closed programs"
			c.AuditLogFailed(ae, err)
			return err
		}
	}
	// delete the campaign template
	err = c.CampaignTemplateRepository.DeleteByID(ctx, id)
	if err != nil {
		c.Logger.Errorw("failed to delete campaign template by id", "error", err)
		ae.Details["step"] = "failed to delete the template"
		c.AuditLogFailed(ae, err)
		return err
	}
	c.ProgramService.ForgetTemplateResults(id)
	c.AuditLogAuthorized(ae)
	return nil
}

// RemoveProxiesByProxyID removes the Proxy ID from templates
func (c *CampaignTemplate) RemoveProxiesByProxyID(
	ctx context.Context,
	session *model.Session,
	proxyID *uuid.UUID,
) (err error) {
	ae := NewAuditEvent("CampaignTemplate.RemoveProxiesByProxyID", session)
	defer c.auditDone(ae, &err)
	if proxyID != nil {
		ae.Details["proxyId"] = proxyID.String()
	}
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		c.LogAuthError(err)
		return err
	}
	if !isAuthorized {
		c.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}

	// get all templates that use this proxy
	templatesAffected, err := c.CampaignTemplateRepository.GetByProxyID(
		ctx,
		proxyID,
		&repository.CampaignTemplateOption{},
	)
	if err != nil {
		c.Logger.Errorw("failed to get affected campaign templates", "error", err)
		return err
	}

	// get all campaigns using these templates and close active ones
	templateIDs := []*uuid.UUID{}
	for _, t := range templatesAffected {
		id := t.ID.MustGet()
		templateIDs = append(templateIDs, &id)
	}

	if len(templateIDs) > 0 {
		campaignsAffected, err := c.CampaignRepository.GetByTemplateIDs(ctx, templateIDs)
		if err != nil {
			c.Logger.Errorw("failed to get affected campaigns by template IDs", "error", err)
			return err
		}
		// a hidden campaign of a program stays open, its sends wait while
		// the template can not be sent and the program page warns about it
		c.closeCampaignsNow(ctx, ae, campaignsAffected)
	} else {
		ae.Details["closedCampaignIds"] = []string{}
	}

	// remove the Proxy id from the templates
	err = c.CampaignTemplateRepository.RemoveProxyIDFromAll(ctx, proxyID)
	if err != nil {
		c.Logger.Errorw("failed to remove Proxy ID from all campaign templates", "error", err)
		return err
	}
	c.AuditLogAuthorized(ae)
	return nil
}

// refusePortalDomain refuses a company portal login host as the domain of a
// template, it never serves lures
func (c *CampaignTemplate) refusePortalDomain(ctx context.Context, domainID nullable.Nullable[uuid.UUID]) error {
	id, err := domainID.Get()
	if err != nil {
		return nil
	}
	domains := &repository.Domain{DB: c.CampaignTemplateRepository.DB}
	domain, err := domains.GetByID(ctx, &id, &repository.DomainOption{})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// a missing domain is refused by the company reference check
		return nil
	}
	if err != nil {
		return errs.Wrap(err)
	}
	if domain.IsPortal() {
		return validate.WrapErrorWithField(errors.New("is a company portal domain"), "domainID")
	}
	return nil
}
