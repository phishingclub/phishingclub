package service

import (
	"context"
	"net"
	"strings"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
	"gorm.io/gorm"
)

// AllowListing builds the allow listing information of templates, campaigns
// and programs. It only reads configuration, never per person data.
type AllowListing struct {
	Common
	CampaignTemplateRepository *repository.CampaignTemplate
	CampaignRepository         *repository.Campaign
	ProgramRepository          *repository.Program
	DomainRepository           *repository.Domain
}

// authorize checks the session may read allow listing information and writes
// an audit event only when it may not
func (a *AllowListing) authorize(session *model.Session, action string, id *uuid.UUID) error {
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		a.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		ae := NewAuditEvent(action, session)
		ae.Details["id"] = id.String()
		a.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	return nil
}

// inCompany reports whether an item with the given owner company is shown
// in the company in view. A nil company in view is the global view. A global
// item, with no owner, is shown in every view, the same as the program,
// campaign and template pages show it. An item a company owns is shown only
// in the view of that company.
func inCompany(companyID *uuid.UUID, owner nullable.Nullable[uuid.UUID]) bool {
	ownerID, err := owner.Get()
	if err != nil {
		return true
	}
	return companyID != nil && *companyID == ownerID
}

// GetByTemplateID returns the allow listing information of one template. The
// template must belong to the company in view or be global. The template is
// read once, with what the allow listing needs.
func (a *AllowListing) GetByTemplateID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
	companyID *uuid.UUID,
) (*model.AllowListing, error) {
	if err := a.authorize(session, "AllowListing.GetByTemplateId", id); err != nil {
		return nil, err
	}
	ids := []uuid.UUID{*id}
	templates, err := a.readTemplates(ctx, ids)
	if err != nil {
		return nil, err
	}
	if len(templates) == 0 {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	tmpl := templates[0]
	if !inCompany(companyID, tmpl.CompanyID) {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	return a.combine(ctx, ids, templates, nil)
}

// GetByCampaignID returns the allow listing information of every template in
// the template pool of a campaign. A campaign a program owns is not found, as
// it is read through its program.
func (a *AllowListing) GetByCampaignID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
	companyID *uuid.UUID,
) (*model.AllowListing, error) {
	if err := a.authorize(session, "AllowListing.GetByCampaignId", id); err != nil {
		return nil, err
	}
	campaign, err := a.CampaignRepository.GetByID(ctx, id, &repository.CampaignOption{})
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if campaign.IsProgramManaged() || !inCompany(companyID, campaign.CompanyID) {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	ids, err := a.campaignTemplateIDs(ctx, campaign)
	if err != nil {
		return nil, err
	}
	return a.build(ctx, ids, nil)
}

// campaignTemplateIDs returns the template pool of a campaign
func (a *AllowListing) campaignTemplateIDs(ctx context.Context, campaign *model.Campaign) ([]uuid.UUID, error) {
	id, err := campaign.ID.Get()
	if err != nil {
		return nil, errs.Wrap(err)
	}
	ids, err := a.CampaignRepository.GetTemplatePoolIDs(ctx, &id)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	// a campaign saved before template pools has only its template id
	if len(ids) == 0 {
		if tid, err := campaign.TemplateID.Get(); err == nil {
			ids = []uuid.UUID{tid}
		}
	}
	return ids, nil
}

// GetByProgramID returns the allow listing information of every template the
// steps of a program use
func (a *AllowListing) GetByProgramID(
	ctx context.Context,
	session *model.Session,
	id *uuid.UUID,
	companyID *uuid.UUID,
) (*model.AllowListing, error) {
	if err := a.authorize(session, "AllowListing.GetByProgramId", id); err != nil {
		return nil, err
	}
	program, err := a.ProgramRepository.GetByID(ctx, id, &repository.ProgramOption{WithSteps: true})
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if !inCompany(companyID, program.CompanyID) {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	return a.build(ctx, programTemplateIDs(program), nil)
}

// programTemplateIDs returns the templates the steps of a program use
func programTemplateIDs(program *model.Program) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(program.Steps))
	for _, step := range program.Steps {
		if step == nil {
			continue
		}
		if tid, err := step.CampaignTemplateID.Get(); err == nil {
			ids = append(ids, tid)
		}
	}
	return ids
}

// ForPortalCampaign returns the lists of the allow listing of a campaign
// for the portal of a company. The caller has checked the company may see
// the campaign. Templates, emails, senders and domains of another company
// are left out.
func (a *AllowListing) ForPortalCampaign(ctx context.Context, companyID uuid.UUID, campaign *model.Campaign) (*model.PortalAllowListing, error) {
	ids, err := a.campaignTemplateIDs(ctx, campaign)
	if err != nil {
		return nil, err
	}
	return a.forPortal(ctx, companyID, ids)
}

// ForPortalProgram is ForPortalCampaign for a program read with its steps
func (a *AllowListing) ForPortalProgram(ctx context.Context, companyID uuid.UUID, program *model.Program) (*model.PortalAllowListing, error) {
	return a.forPortal(ctx, companyID, programTemplateIDs(program))
}

func (a *AllowListing) forPortal(ctx context.Context, companyID uuid.UUID, ids []uuid.UUID) (*model.PortalAllowListing, error) {
	names, err := a.DomainRepository.GetAllNames(ctx)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	scope := &allowListingScope{companyID: companyID, hosts: map[string]bool{}}
	for _, d := range names {
		if d.CompanyID == nil || *d.CompanyID == companyID {
			scope.hosts[strings.ToLower(d.Name)] = true
		}
	}
	full, err := a.build(ctx, ids, scope)
	if err != nil {
		return nil, err
	}
	return model.ToPortalAllowListing(full), nil
}

// allowListingScope limits an allow listing to one company: templates,
// emails, senders and domains of another company are left out. A nil
// scope keeps everything.
type allowListingScope struct {
	companyID uuid.UUID
	// lower case names of the global domains and of the company's own
	hosts map[string]bool
}

// owns reports whether a row of owner is global or of the company
func (sc *allowListingScope) owns(owner nullable.Nullable[uuid.UUID]) bool {
	return sc == nil || portalOwned(owner, sc.companyID)
}

// keep drops the templates of another company and clears the domain, email
// and sender of another company from the rest
func (sc *allowListingScope) keep(templates []*model.CampaignTemplate) []*model.CampaignTemplate {
	if sc == nil {
		return templates
	}
	out := make([]*model.CampaignTemplate, 0, len(templates))
	for _, t := range templates {
		if !sc.owns(t.CompanyID) {
			continue
		}
		if t.Domain != nil && !sc.owns(t.Domain.CompanyID) {
			t.Domain = nil
		}
		if t.Email != nil && !sc.owns(t.Email.CompanyID) {
			t.Email = nil
		}
		if t.SMTPConfiguration != nil && !sc.owns(t.SMTPConfiguration.CompanyID) {
			t.SMTPConfiguration = nil
		}
		if t.APISender != nil && !sc.owns(t.APISender.CompanyID) {
			t.APISender = nil
		}
		out = append(out, t)
	}
	return out
}

// keepHosts drops the proxy domains that are not global or of the company
func (sc *allowListingScope) keepHosts(byProxy map[uuid.UUID][]string) {
	if sc == nil {
		return
	}
	for id, names := range byProxy {
		kept := []string{}
		for _, n := range names {
			if sc.hosts[strings.ToLower(n)] {
				kept = append(kept, n)
			}
		}
		byProxy[id] = kept
	}
}

// emailCompany is the company whose emails the language rows may use, nil
// for every email
func (sc *allowListingScope) emailCompany() *uuid.UUID {
	if sc == nil {
		return nil
	}
	return &sc.companyID
}

// build reads the templates and combines their values. Templates are listed
// in the order of ids, each once. scope limits it to one company, nil for
// the admin.
func (a *AllowListing) build(ctx context.Context, ids []uuid.UUID, scope *allowListingScope) (*model.AllowListing, error) {
	unique := make([]uuid.UUID, 0, len(ids))
	seen := map[uuid.UUID]bool{}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	templates, err := a.readTemplates(ctx, unique)
	if err != nil {
		return nil, err
	}
	return a.combine(ctx, unique, scope.keep(templates), scope)
}

// readTemplates reads the templates with their domain, email and sender in
// one batched read. A template that does not exist is left out.
func (a *AllowListing) readTemplates(ctx context.Context, ids []uuid.UUID) ([]*model.CampaignTemplate, error) {
	templates, err := a.CampaignTemplateRepository.GetByIDs(ctx, ids, &repository.CampaignTemplateOption{
		WithDomain:            true,
		WithEmail:             true,
		WithSMTPConfiguration: true,
		WithAPISender:         true,
	})
	if err != nil {
		a.Logger.Errorw("failed to get templates for allow listing", "error", err)
		return nil, errs.Wrap(err)
	}
	return templates, nil
}

// combine combines the values of the templates read for unique, listed in
// the order of unique. An id with no template counts as deleted.
func (a *AllowListing) combine(
	ctx context.Context,
	unique []uuid.UUID,
	templates []*model.CampaignTemplate,
	scope *allowListingScope,
) (*model.AllowListing, error) {
	result := &model.AllowListing{
		MailFromDomains:      []string{},
		SendingIPs:           []string{},
		SimulationURLs:       []string{},
		SimulationDomainURLs: []string{},
		TooLongURLs:          []string{},
		Templates:            []*model.AllowListingTemplate{},
	}
	byID := make(map[uuid.UUID]*model.CampaignTemplate, len(templates))
	proxyIDs := []uuid.UUID{}
	for _, t := range templates {
		tid, err := t.ID.Get()
		if err != nil {
			continue
		}
		byID[tid] = t
		proxyIDs = append(proxyIDs, templateProxyIDs(t)...)
	}
	proxyDomains, err := a.DomainRepository.GetNamesByProxyIDs(ctx, proxyIDs)
	if err != nil {
		a.Logger.Errorw("failed to get proxy domains for allow listing", "error", err)
		return nil, errs.Wrap(err)
	}
	scope.keepHosts(proxyDomains)
	languages, err := a.readLanguages(ctx, unique, scope.emailCompany())
	if err != nil {
		return nil, err
	}

	mailFrom := newOrderedSet()
	sendingIPs := newOrderedSet()
	hosts := newOrderedSet()
	for _, id := range unique {
		t, ok := byID[id]
		if !ok {
			result.DeletedTemplates++
			continue
		}
		entry := allowListingTemplate(id, t, proxyDomains)
		entry.Languages = languages.of(id)
		entry.Language = t.TemplateLanguage()
		mailFrom.add(entry.MailFromDomain)
		// every language email is sent from its own envelope domain
		for _, l := range entry.Languages {
			mailFrom.add(l.MailFromDomain)
		}
		for _, ip := range entry.SendingIPs {
			sendingIPs.add(ip)
		}
		hosts.add(entry.Domain)
		for _, d := range entry.ProxyDomains {
			hosts.add(d)
		}
		result.Templates = append(result.Templates, entry)
	}
	result.MailFromDomains = mailFrom.values
	result.SendingIPs = sendingIPs.values
	setSimulationURLs(result, hosts.values)
	for _, ip := range result.SendingIPs {
		if strings.Contains(ip, ":") {
			result.HasIPv6SendingIP = true
			break
		}
	}
	result.OverLimit = model.NewAllowListingOverLimit(result)
	return result, nil
}

// allowListingLanguages holds the language rows of the templates and the
// envelope sender of each language email
type allowListingLanguages struct {
	rows     map[uuid.UUID][]*model.CampaignTemplateLanguage
	mailFrom map[uuid.UUID]string
}

// readLanguages reads the language rows of the templates in one query and
// the envelope senders of their emails in one more. With a company only
// global emails and emails of that company are read.
func (a *AllowListing) readLanguages(ctx context.Context, ids []uuid.UUID, companyID *uuid.UUID) (*allowListingLanguages, error) {
	rows, err := a.CampaignTemplateRepository.GetLanguageRowsByTemplateIDs(ctx, ids)
	if err != nil {
		a.Logger.Errorw("failed to get template languages for allow listing", "error", err)
		return nil, errs.Wrap(err)
	}
	emailIDs := []uuid.UUID{}
	for _, list := range rows {
		for _, row := range list {
			if id, err := row.EmailID.Get(); err == nil {
				emailIDs = append(emailIDs, id)
			}
		}
	}
	mailFrom, err := a.CampaignTemplateRepository.GetMailFromByEmailIDs(ctx, emailIDs, companyID)
	if err != nil {
		a.Logger.Errorw("failed to get language emails for allow listing", "error", err)
		return nil, errs.Wrap(err)
	}
	return &allowListingLanguages{rows: rows, mailFrom: mailFrom}, nil
}

// of returns the allow listing values of every language row of a template,
// ordered by code
func (l *allowListingLanguages) of(templateID uuid.UUID) []*model.AllowListingTemplateLanguage {
	out := []*model.AllowListingTemplateLanguage{}
	for _, row := range l.rows[templateID] {
		entry := &model.AllowListingTemplateLanguage{
			Language: row.Language,
			Missing:  []string{},
		}
		emailID, err := row.EmailID.Get()
		from, found := l.mailFrom[emailID]
		if err != nil || !found {
			entry.Missing = append(entry.Missing, model.AllowListingMissingEmail)
			out = append(out, entry)
			continue
		}
		entry.EmailID = &emailID
		entry.MailFromDomain = envelopeDomain(from)
		if entry.MailFromDomain == "" {
			entry.Missing = append(entry.Missing, model.AllowListingMissingMailFrom)
		}
		out = append(out, entry)
	}
	return out
}

// allowListingTemplate reads the allow listing values of one template and
// lists what it is missing
func allowListingTemplate(
	id uuid.UUID,
	t *model.CampaignTemplate,
	proxyDomains map[uuid.UUID][]string,
) *model.AllowListingTemplate {
	entry := &model.AllowListingTemplate{
		ID:           id,
		ProxyDomains: []string{},
		SendingIPs:   []string{},
		Missing:      []string{},
		Languages:    []*model.AllowListingTemplateLanguage{},
	}
	if name, err := t.Name.Get(); err == nil {
		entry.Name = name.String()
	}
	if t.Domain != nil {
		if name, err := t.Domain.Name.Get(); err == nil {
			entry.Domain = normalizeHost(name.String())
		}
	}
	domains := newOrderedSet()
	for _, proxyID := range templateProxyIDs(t) {
		for _, name := range proxyDomains[proxyID] {
			if d := normalizeHost(name); d != "" && d != entry.Domain {
				domains.add(d)
			}
		}
	}
	entry.ProxyDomains = domains.values
	if entry.Domain == "" && len(entry.ProxyDomains) == 0 {
		entry.Missing = append(entry.Missing, model.AllowListingMissingDomain)
	}

	if t.Email != nil {
		if emailID, err := t.Email.ID.Get(); err == nil {
			entry.EmailID = &emailID
		}
		if from, err := t.Email.MailEnvelopeFrom.Get(); err == nil {
			entry.MailFromDomain = envelopeDomain(from.String())
		}
		if entry.MailFromDomain == "" {
			entry.Missing = append(entry.Missing, model.AllowListingMissingMailFrom)
		}
	} else {
		entry.Missing = append(entry.Missing, model.AllowListingMissingEmail)
	}

	switch {
	case t.SMTPConfiguration != nil:
		entry.SenderType = model.AllowListingSenderSMTP
		if sid, err := t.SMTPConfiguration.ID.Get(); err == nil {
			entry.SenderID = &sid
		}
		if name, err := t.SMTPConfiguration.Name.Get(); err == nil {
			entry.SenderName = name.String()
		}
		entry.SendingIPs = t.SMTPConfiguration.PublicSendingIPList()
		if len(entry.SendingIPs) == 0 {
			entry.Missing = append(entry.Missing, model.AllowListingMissingSendingIP)
		}
	case t.APISender != nil:
		// an API sender has no sending IP field, the provider holds them
		entry.SenderType = model.AllowListingSenderAPISender
		if sid, err := t.APISender.ID.Get(); err == nil {
			entry.SenderID = &sid
		}
		if name, err := t.APISender.Name.Get(); err == nil {
			entry.SenderName = name.String()
		}
	default:
		entry.Missing = append(entry.Missing, model.AllowListingMissingSender)
	}
	return entry
}

// templateProxyIDs returns the proxies a template uses before, as and after
// the landing page
func templateProxyIDs(t *model.CampaignTemplate) []uuid.UUID {
	out := []uuid.UUID{}
	for _, v := range []nullable.Nullable[uuid.UUID]{
		t.BeforeLandingProxyID, t.LandingProxyID, t.AfterLandingProxyID,
	} {
		if id, err := v.Get(); err == nil {
			out = append(out, id)
		}
	}
	return out
}

// envelopeDomain returns the domain of an envelope sender address in the form
// normalizeHost gives, empty when it has none
func envelopeDomain(from string) string {
	at := strings.LastIndex(from, "@")
	if at == -1 {
		return ""
	}
	domain := from[at+1:]
	if end := strings.IndexAny(domain, "> \t"); end != -1 {
		domain = domain[:end]
	}
	// written the same way as the hosts of the URLs: lowercase, without a
	// trailing dot and in punycode
	return normalizeHost(domain)
}

// setSimulationURLs sets the exact and the whole domain simulation URL lists
// of the hosts. An entry longer than Microsoft allows is left out and listed
// in TooLongURLs.
func setSimulationURLs(result *model.AllowListing, hosts []string) {
	exact := newOrderedSet()
	whole := newOrderedSet()
	tooLong := newOrderedSet()
	add := func(set *orderedSet, entry string) {
		if len(entry) > model.AllowListingMaxURLLength {
			tooLong.add(entry)
			return
		}
		set.add(entry)
	}
	for _, h := range hosts {
		host := normalizeHost(h)
		if host == "" {
			continue
		}
		add(exact, simulationURL(host))
		domain := registeredDomain(host)
		if domain == "" {
			add(whole, simulationURL(host))
			continue
		}
		// domain/* matches only the domain itself and *.domain/* only its
		// subdomains, so both are needed
		add(whole, simulationURL(domain))
		add(whole, simulationURL("*."+domain))
	}
	result.SimulationURLs = exact.values
	result.SimulationDomainURLs = whole.values
	result.TooLongURLs = tooLong.values
}

// normalizeHost returns the host in lower case, with an international name
// in punycode. A name that can not be converted is kept in lower case.
func normalizeHost(host string) string {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return ""
	}
	if ascii, err := idna.Lookup.ToASCII(host); err == nil && ascii != "" {
		return ascii
	}
	return host
}

// registeredDomain returns the domain a host is registered under, such as
// example.co.uk for a.b.example.co.uk. It is empty for an IP address and for
// a host that is a public suffix itself, as those are listed exactly.
func registeredDomain(host string) string {
	if net.ParseIP(strings.Trim(host, "[]")) != nil {
		return ""
	}
	if suffix, _ := publicsuffix.PublicSuffix(host); suffix == host {
		return ""
	}
	domain, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return ""
	}
	return domain
}

// simulationURL returns the URL pattern that allows every path on a host,
// empty for an empty host
func simulationURL(host string) string {
	if host == "" {
		return ""
	}
	return host + "/*"
}

// orderedSet keeps the first time each non empty value was added
type orderedSet struct {
	seen   map[string]bool
	values []string
}

func newOrderedSet() *orderedSet {
	return &orderedSet{seen: map[string]bool{}, values: []string{}}
}

func (s *orderedSet) add(v string) {
	if v == "" || s.seen[v] {
		return
	}
	s.seen[v] = true
	s.values = append(s.values, v)
}
