package service

import (
	"context"
	"errors"
	"net/mail"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"gorm.io/gorm"
)

// the most emails the campaign details list, every template of a pool in
// every language it sends
const portalDetailsMaxEmails = 100

// the largest inline image an email preview shows, and the most bytes of
// inline images one preview shows in all. Larger images keep their cid: link.
const (
	portalPreviewImageMax  = 4 << 20
	portalPreviewImagesMax = 12 << 20
)

// what a preview key opens
const (
	portalPreviewEmail   = "email"
	portalPreviewBefore  = "before"
	portalPreviewLanding = "landing"
	portalPreviewAfter   = "after"
)

// portalPreviewKeyPattern is a preview key: the place of the email in the
// details list and what to open. Nothing else is a key.
var portalPreviewKeyPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,2})-(email|before|landing|after)$`)

// portalPreviewKey is the key of a preview of the email at index
func portalPreviewKey(index int, kind string) string {
	return strconv.Itoa(index) + "-" + kind
}

// portalLure is one email a campaign sends, in one language, with its
// pages. It holds ids only, the content is read when it is shown.
type portalLure struct {
	// languageName is shown, empty when the campaign uses one language
	languageName string
	emailID      uuid.UUID
	domainName   string
	// proxyIDs are the AiTM proxies of the page stages, their domains are
	// phishing domains too
	proxyIDs []uuid.UUID
	// beforePageID, landingPageID and afterPageID are the pages of these
	// stages, nil when the stage has no page or is a proxy
	beforePageID  *uuid.UUID
	landingPageID *uuid.UUID
	afterPageID   *uuid.UUID
}

// campaignDetailsFor loads a campaign whose details the session may see.
// The policy is checked before any lookup, so an id reveals nothing while
// the details are off; under After close an open campaign is refused too.
func (s *Portal) campaignDetailsFor(ctx context.Context, ps *model.PortalSession, id uuid.UUID) (*model.Campaign, error) {
	_, policy, err := portalScope(ps)
	if err != nil {
		return nil, err
	}
	if policy.CampaignDetails != model.PortalCampaignDetailsAlways &&
		policy.CampaignDetails != model.PortalCampaignDetailsAfterClose {
		return nil, ErrPortalForbidden
	}
	row, err := s.campaignFor(ctx, ps, id, time.Now())
	if err != nil {
		return nil, err
	}
	if !policy.AllowsCampaignDetails(row.ClosedAt != nil) {
		return nil, ErrPortalForbidden
	}
	campaign, err := s.CampaignRepository.GetByID(ctx, &row.ID, &repository.CampaignOption{})
	if err != nil {
		return nil, err
	}
	return campaign, nil
}

// stampedLanguages returns for each template of a campaign the languages
// its recipients were stamped with. A row with no template counts as the
// campaign template, a row with no language as the template language ("").
func (s *Portal) stampedLanguages(ctx context.Context, campaign *model.Campaign) (map[uuid.UUID]map[string]bool, error) {
	out := map[uuid.UUID]map[string]bool{}
	campaignID, err := campaign.ID.Get()
	if err != nil {
		return out, nil
	}
	pairs, err := s.PortalRepository.CampaignTemplateLanguages(ctx, campaignID)
	if err != nil {
		return nil, err
	}
	campaignTemplate, _ := campaign.TemplateID.Get()
	for _, p := range pairs {
		templateID := campaignTemplate
		if p.TemplateID != nil {
			templateID = *p.TemplateID
		}
		code := ""
		if p.Language != nil {
			code = *p.Language
		}
		if out[templateID] == nil {
			out[templateID] = map[string]bool{}
		}
		out[templateID][code] = true
	}
	return out, nil
}

// portalLures returns the emails of a campaign in pool order: every
// template, and with Language by on each language its recipients were
// stamped with, the template language first. A template no recipient has
// yet is listed in its template language. Lures with the same email, pages,
// domain and language are listed once. A campaign whose templates were all
// deleted has no lures.
func (s *Portal) portalLures(ctx context.Context, campaign *model.Campaign) ([]portalLure, error) {
	pool, err := s.CampaignService.templatePool(ctx, campaign)
	if errors.Is(err, errCampaignNoTemplate) {
		return []portalLure{}, nil
	}
	if err != nil {
		return nil, err
	}
	byLanguage := campaign.LanguageRouteField() != ""
	stamped := map[uuid.UUID]map[string]bool{}
	if byLanguage {
		if stamped, err = s.stampedLanguages(ctx, campaign); err != nil {
			return nil, err
		}
	}
	seen := map[string]bool{}
	out := []portalLure{}
	add := func(l portalLure) {
		key := strings.Join([]string{l.emailID.String(), idOrEmpty(l.beforePageID), idOrEmpty(l.landingPageID), idOrEmpty(l.afterPageID),
			l.domainName, l.languageName}, " ")
		if seen[key] || len(out) >= portalDetailsMaxEmails {
			return
		}
		seen[key] = true
		out = append(out, l)
	}
	options := &repository.CampaignTemplateOption{WithDomain: true}
	for _, templateID := range pool {
		templateID := templateID
		main, err := s.CampaignTemplateRepository.GetByIDForLanguage(ctx, &templateID, "", options)
		if err != nil {
			return nil, err
		}
		mainLanguage := main.TemplateLanguage()
		codes := []string{}
		for code := range stamped[templateID] {
			if code != "" && code != mainLanguage {
				codes = append(codes, code)
			}
		}
		sort.Slice(codes, func(i, j int) bool { return data.LanguageName(codes[i]) < data.LanguageName(codes[j]) })
		// the template language is listed when a recipient has it, or when
		// no recipient has another language of this template
		_, hasNull := stamped[templateID][""]
		_, hasMain := stamped[templateID][mainLanguage]
		if hasNull || hasMain || len(codes) == 0 {
			codes = append([]string{""}, codes...)
		}
		for _, code := range codes {
			tmpl := main
			if code != "" {
				tmpl, err = s.CampaignTemplateRepository.GetByIDForLanguage(ctx, &templateID, code, options)
				if errors.Is(err, repository.ErrTemplateLanguageUnavailable) {
					// the language was removed from the template, its
					// recipients get the template language
					tmpl, code = main, ""
				} else if err != nil {
					return nil, err
				}
			}
			l := lureOf(tmpl)
			if byLanguage {
				if code == "" {
					code = mainLanguage
				}
				l.languageName = data.LanguageName(code)
			}
			add(l)
		}
	}
	return out, nil
}

// lureOf reads the email, pages, domain and proxies of a template loaded
// in one language
func lureOf(tmpl *model.CampaignTemplate) portalLure {
	l := portalLure{}
	if tmpl.Domain != nil {
		if n, err := tmpl.Domain.Name.Get(); err == nil {
			l.domainName = n.String()
		}
	}
	if id, err := tmpl.EmailID.Get(); err == nil {
		l.emailID = id
	}
	for _, v := range []interface{ Get() (uuid.UUID, error) }{
		tmpl.BeforeLandingProxyID, tmpl.LandingProxyID, tmpl.AfterLandingProxyID,
	} {
		if id, err := v.Get(); err == nil {
			l.proxyIDs = append(l.proxyIDs, id)
		}
	}
	if _, err := tmpl.BeforeLandingProxyID.Get(); err != nil {
		if id, err := tmpl.BeforeLandingPageID.Get(); err == nil {
			l.beforePageID = &id
		}
	}
	if _, err := tmpl.LandingProxyID.Get(); err != nil {
		if id, err := tmpl.LandingPageID.Get(); err == nil {
			l.landingPageID = &id
		}
	}
	if _, err := tmpl.AfterLandingProxyID.Get(); err != nil {
		if id, err := tmpl.AfterLandingPageID.Get(); err == nil {
			l.afterPageID = &id
		}
	}
	return l
}

func idOrEmpty(id *uuid.UUID) string {
	if id == nil {
		return ""
	}
	return id.String()
}

// portalServedDomains is the lower case names of the domains a campaign
// of the company can use: the global domains and the company's own
func (s *Portal) portalServedDomains(ctx context.Context, companyID uuid.UUID) (map[string]bool, error) {
	names, err := s.DomainRepository.GetAllNames(ctx)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	served := map[string]bool{}
	for _, d := range names {
		if d.CompanyID == nil || *d.CompanyID == companyID {
			served[strings.ToLower(d.Name)] = true
		}
	}
	return served, nil
}

// portalOwned reports whether a row of companyOf belongs to the company or
// is global
func portalOwned(companyOf interface{ Get() (uuid.UUID, error) }, companyID uuid.UUID) bool {
	owner, err := companyOf.Get()
	return err != nil || owner == companyID
}

// portalPage reads a page of a lure, not found when it is another
// company's
func (s *Portal) portalPage(ctx context.Context, id uuid.UUID, companyID uuid.UUID) (*model.Page, error) {
	page, err := s.PageRepository.GetByID(ctx, &id, &repository.PageOption{})
	if err != nil {
		return nil, err
	}
	if !portalOwned(page.CompanyID, companyID) {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	return page, nil
}

// portalEmail reads the email of a lure, not found when it is another
// company's
func (s *Portal) portalEmail(ctx context.Context, id uuid.UUID, companyID uuid.UUID) (*model.Email, error) {
	email, err := s.EmailRepository.GetByID(ctx, &id, &repository.EmailOption{})
	if err != nil {
		return nil, err
	}
	if !portalOwned(email.CompanyID, companyID) {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	return email, nil
}

// portalPreviewable reports whether a page is shown as a preview. A remote
// browser page drives a live session, it is not shown.
func portalPreviewable(page *model.Page) bool {
	content, err := page.Content.Get()
	return err == nil && !strings.Contains(content.String(), "RemoteBrowserScript")
}

// GetCampaignDetails returns what a campaign sends: subject and sender of
// each email, the keys of its previews and the host names of the phishing
// domains. Template names, sender configuration and proxy settings are left
// out.
func (s *Portal) GetCampaignDetails(ctx context.Context, ps *model.PortalSession, id uuid.UUID) (*model.PortalCampaignDetails, error) {
	campaign, err := s.campaignDetailsFor(ctx, ps, id)
	if err != nil {
		return nil, err
	}
	lures, err := s.portalLures(ctx, campaign)
	if err != nil {
		return nil, err
	}
	served, err := s.portalServedDomains(ctx, ps.CompanyID)
	if err != nil {
		return nil, err
	}
	out := &model.PortalCampaignDetails{Emails: []model.PortalDetailEmail{}, Domains: []string{}}
	domains := map[string]bool{}
	addDomain := func(name string) {
		// only domains a campaign of the company can use are named
		if served[strings.ToLower(name)] {
			domains[strings.ToLower(name)] = true
		}
	}
	// whether a page is shown, read once per page
	previewable := map[uuid.UUID]bool{}
	pageKey := func(index int, kind string, pageID *uuid.UUID) (string, error) {
		if pageID == nil {
			return "", nil
		}
		ok, known := previewable[*pageID]
		if !known {
			page, err := s.portalPage(ctx, *pageID, ps.CompanyID)
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return "", err
			}
			ok = err == nil && portalPreviewable(page)
			previewable[*pageID] = ok
		}
		if !ok {
			return "", nil
		}
		return portalPreviewKey(index, kind), nil
	}
	proxyIDs := []uuid.UUID{}
	for i, l := range lures {
		e := model.PortalDetailEmail{Language: l.languageName}
		if l.domainName != "" {
			addDomain(l.domainName)
		}
		if l.emailID != uuid.Nil {
			email, err := s.portalEmail(ctx, l.emailID, ps.CompanyID)
			if err != nil {
				return nil, err
			}
			if v, err := email.MailHeaderSubject.Get(); err == nil {
				subject, err := s.TemplateService.RenderForPortal(v.String(), email, l.domainName)
				if err != nil {
					s.Logger.Warnw("failed to render a portal email subject", "error", err)
				}
				e.Subject = subject
			}
			if v, err := email.MailHeaderFrom.Get(); err == nil {
				if addr, err := mail.ParseAddress(v.String()); err == nil {
					e.FromName, e.FromAddress = addr.Name, addr.Address
				} else {
					e.FromAddress = v.String()
				}
			}
			e.Preview.Email = portalPreviewKey(i, portalPreviewEmail)
		}
		if e.Preview.Before, err = pageKey(i, portalPreviewBefore, l.beforePageID); err != nil {
			return nil, err
		}
		if e.Preview.Landing, err = pageKey(i, portalPreviewLanding, l.landingPageID); err != nil {
			return nil, err
		}
		if e.Preview.After, err = pageKey(i, portalPreviewAfter, l.afterPageID); err != nil {
			return nil, err
		}
		proxyIDs = append(proxyIDs, l.proxyIDs...)
		out.Emails = append(out.Emails, e)
	}
	if len(proxyIDs) > 0 {
		byProxy, err := s.DomainRepository.GetNamesByProxyIDs(ctx, proxyIDs)
		if err != nil {
			return nil, errs.Wrap(err)
		}
		for _, names := range byProxy {
			for _, n := range names {
				addDomain(n)
			}
		}
	}
	for name := range domains {
		out.Domains = append(out.Domains, name)
	}
	sort.Strings(out.Domains)
	return out, nil
}

// GetCampaignPreview renders the email or a page of one entry of the
// campaign details as an html document. key is a key GetCampaignDetails
// gives for the campaign; any other key is not found. The render uses the
// example recipient and "#" for every recipient link (see
// Template.RenderForPortal), reads no recipient and records nothing. The
// caller must serve it in a sandbox, it runs the template's own scripts.
func (s *Portal) GetCampaignPreview(ctx context.Context, ps *model.PortalSession, id uuid.UUID, key string) ([]byte, error) {
	campaign, err := s.campaignDetailsFor(ctx, ps, id)
	if err != nil {
		return nil, err
	}
	m := portalPreviewKeyPattern.FindStringSubmatch(key)
	if m == nil {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	index, err := strconv.Atoi(m[1])
	if err != nil {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	lures, err := s.portalLures(ctx, campaign)
	if err != nil {
		return nil, err
	}
	if index >= len(lures) {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	l := lures[index]
	var email *model.Email
	if l.emailID != uuid.Nil {
		if email, err = s.portalEmail(ctx, l.emailID, ps.CompanyID); err != nil {
			return nil, err
		}
	}
	if m[2] == portalPreviewEmail {
		if email == nil {
			return nil, errs.Wrap(gorm.ErrRecordNotFound)
		}
		body, err := s.portalEmailHTML(ctx, email, ps.CompanyID, l.domainName)
		if err != nil {
			return nil, err
		}
		return []byte(body), nil
	}
	pageID := l.landingPageID
	switch m[2] {
	case portalPreviewBefore:
		pageID = l.beforePageID
	case portalPreviewAfter:
		pageID = l.afterPageID
	}
	if pageID == nil {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	page, err := s.portalPage(ctx, *pageID, ps.CompanyID)
	if err != nil {
		return nil, err
	}
	if !portalPreviewable(page) {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	body, err := s.TemplateService.RenderForPortal(page.Content.MustGet().String(), email, l.domainName)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return []byte(body), nil
}

// portalEmailHTML renders an email body for a portal preview with its
// inline attachments shown in place of their cid: links. Only attachments
// the company may use are read, as sending reads them.
func (s *Portal) portalEmailHTML(ctx context.Context, email *model.Email, companyID uuid.UUID, domainName string) (string, error) {
	content, err := email.Content.Get()
	if err != nil {
		return "", errs.Wrap(gorm.ErrRecordNotFound)
	}
	body, err := s.TemplateService.RenderForPortal(content.String(), email, domainName)
	if err != nil {
		return "", errs.Wrap(err)
	}
	if err := s.MailService.loadEmailAttachmentsWithContext(ctx, email, &companyID); err != nil {
		return "", err
	}
	images := map[string][]byte{}
	total := 0
	for _, ea := range email.Attachments {
		if !ea.IsInline || ea.Attachment == nil {
			continue
		}
		p, err := s.MailService.AttachmentService.GetPath(ea.Attachment)
		if err != nil {
			continue
		}
		image, err := readFileLimited(p, portalPreviewImageMax)
		if err != nil {
			continue
		}
		if embedded, err := ea.Attachment.EmbeddedContent.Get(); err == nil && embedded {
			// a templated inline attachment is rendered like the body
			rendered, err := s.TemplateService.RenderForPortal(string(image), email, domainName)
			if err != nil {
				continue
			}
			image = []byte(rendered)
		}
		if total+len(image) > portalPreviewImagesMax {
			continue
		}
		total += len(image)
		images[filepath.Base(p)] = image
	}
	return withInlineImages(body, images), nil
}

// GetCampaignAllowListing returns the lists of the allow listing of a
// campaign the session may see. The policy is checked before any lookup.
func (s *Portal) GetCampaignAllowListing(ctx context.Context, ps *model.PortalSession, id uuid.UUID) (*model.PortalAllowListing, error) {
	_, policy, err := portalScope(ps)
	if err != nil {
		return nil, err
	}
	if !policy.AllowListing {
		return nil, ErrPortalForbidden
	}
	row, err := s.campaignFor(ctx, ps, id, time.Now())
	if err != nil {
		return nil, err
	}
	campaign, err := s.CampaignRepository.GetByID(ctx, &row.ID, &repository.CampaignOption{})
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return s.AllowListingService.ForPortalCampaign(ctx, ps.CompanyID, campaign)
}

// GetProgramAllowListing returns the lists of the allow listing of a
// program the session may see. The policy is checked before any lookup.
func (s *Portal) GetProgramAllowListing(ctx context.Context, ps *model.PortalSession, id uuid.UUID) (*model.PortalAllowListing, error) {
	_, policy, err := portalScope(ps)
	if err != nil {
		return nil, err
	}
	if !policy.AllowListing {
		return nil, ErrPortalForbidden
	}
	now := time.Now()
	row, _, err := s.portalProgram(ctx, ps, id, now)
	if err != nil {
		return nil, err
	}
	program, err := s.loadPortalProgram(ctx, row, &repository.ProgramOption{WithSteps: true}, now)
	if err != nil {
		return nil, err
	}
	return s.AllowListingService.ForPortalProgram(ctx, ps.CompanyID, program)
}
