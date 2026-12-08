package service

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/validate"
	"gorm.io/gorm"
)

// PortalPolicy is the service for the company portal policy. A nil companyID
// is the global default every company inherits from.
type PortalPolicy struct {
	Common
	PortalPolicyRepository *repository.CompanyPortalPolicy
	// CompanyRepository checks the company exists and is not being deleted
	CompanyRepository *repository.Company
	// DomainRepository checks the login host
	DomainRepository *repository.Domain
	// DomainService gives the shared registrable domain warning
	DomainService *Domain
	// SSORepository checks a company on the shared login host can still
	// sign in with SSO only
	SSORepository *repository.CompanyPortalSSO
	// PortalHooks is told about every change and ends portal sessions the
	// change no longer allows
	PortalHooks *PortalHooks
	// AllowDenyRepository reads the network filters
	AllowDenyRepository *repository.AllowDeny

	// hostMu keeps the login host checks and saves of a company and of the
	// shared login host from running at the same time
	hostMu sync.Mutex
}

// portalPolicyScope names the scope in the audit log
func portalPolicyScope(companyID *uuid.UUID) string {
	if companyID == nil {
		return "global"
	}
	return companyID.String()
}

// authorize checks the session may manage the portal policy
func (s *PortalPolicy) authorize(session *model.Session, ae *AuditEvent) error {
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil {
		s.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		s.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	return nil
}

// getOrNil returns the row of the scope, nil when none is stored
func (s *PortalPolicy) getOrNil(ctx context.Context, companyID *uuid.UUID) (*model.CompanyPortalPolicy, error) {
	row, err := s.PortalPolicyRepository.GetByCompanyID(ctx, companyID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		s.Logger.Errorw("failed to get portal policy", "error", err)
		return nil, errs.Wrap(err)
	}
	return row, nil
}

// requireCompany returns gorm.ErrRecordNotFound for an unknown company
func (s *PortalPolicy) requireCompany(ctx context.Context, companyID *uuid.UUID) error {
	if companyID == nil {
		return nil
	}
	if _, err := s.CompanyRepository.GetByID(ctx, companyID); err != nil {
		return errs.Wrap(err)
	}
	return nil
}

// Resolve returns the policy that applies to a company, every field filled,
// dependent fields narrowed. A nil companyID resolves the global row alone.
// It has no auth: the portal calls it for the company of a portal session
// or host. A company without a row gets the global values and no login
// host.
func (s *PortalPolicy) Resolve(ctx context.Context, companyID *uuid.UUID) (*model.ResolvedPortalPolicy, error) {
	global, err := s.getOrNil(ctx, nil)
	if err != nil {
		return nil, err
	}
	var company *model.CompanyPortalPolicy
	if companyID != nil {
		company, err = s.getOrNil(ctx, companyID)
		if err != nil {
			return nil, err
		}
	}
	out := model.ResolvePortalPolicy(company, global)
	if companyID != nil {
		id := *companyID
		out.CompanyID = &id
	}
	return out, nil
}

// Get returns the stored row of a company, or of the global default when
// companyID is nil, nil when none is stored, and the resolved values
func (s *PortalPolicy) Get(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
) (*model.CompanyPortalPolicyView, error) {
	ae := NewAuditEvent("PortalPolicy.Get", session)
	ae.Details["scope"] = portalPolicyScope(companyID)
	if err := s.authorize(session, ae); err != nil {
		return nil, err
	}
	if err := s.requireCompany(ctx, companyID); err != nil {
		return nil, err
	}
	stored, err := s.getOrNil(ctx, companyID)
	if err != nil {
		return nil, err
	}
	resolved, err := s.Resolve(ctx, companyID)
	if err != nil {
		return nil, err
	}
	view := &model.CompanyPortalPolicyView{Policy: stored, Resolved: resolved, Global: companyID == nil}
	if companyID == nil {
		view.SharedHost, err = s.sharedHost(ctx, stored)
		if err != nil {
			return nil, err
		}
	}
	// no audit on read
	return view, nil
}

// sharedHost returns the shared login host setting of the global row
func (s *PortalPolicy) sharedHost(ctx context.Context, global *model.CompanyPortalPolicy) (*model.PortalSharedHost, error) {
	out := &model.PortalSharedHost{}
	if global == nil || global.SharedDomainID == nil {
		return out, nil
	}
	id := *global.SharedDomainID
	out.DomainID = &id
	domain, err := s.DomainRepository.GetByID(ctx, &id, &repository.DomainOption{})
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errs.Wrap(err)
	}
	if err == nil {
		if n, err := domain.Name.Get(); err == nil {
			out.Name = strings.ToLower(n.String())
		}
	}
	count, err := s.PortalPolicyRepository.CountUsingSharedHost(ctx)
	if err != nil {
		return nil, err
	}
	out.Companies = count
	return out, nil
}

// validateDomain checks the login host of a company row: a portal domain,
// global or of the same company, not the login host of another company
func (s *PortalPolicy) validateDomain(ctx context.Context, companyID *uuid.UUID, domainID *uuid.UUID) error {
	if domainID == nil {
		return nil
	}
	domain, err := s.DomainRepository.GetByID(ctx, domainID, &repository.DomainOption{})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return validate.WrapErrorWithField(errors.New("not found"), model.PortalPolicyFieldDomainID)
	}
	if err != nil {
		return errs.Wrap(err)
	}
	// a domain of another company answers the same as a missing one
	if owner, err := domain.CompanyID.Get(); err == nil && (companyID == nil || owner != *companyID) {
		return validate.WrapErrorWithField(errors.New("not found"), model.PortalPolicyFieldDomainID)
	}
	if !domain.IsPortal() {
		return validate.WrapErrorWithField(errors.New("must be a portal domain"), model.PortalPolicyFieldDomainID)
	}
	other, err := s.PortalPolicyRepository.GetByDomainID(ctx, domainID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return errs.Wrap(err)
	}
	if err == nil && (other.CompanyID == nil || companyID == nil || *other.CompanyID != *companyID) {
		return validate.WrapErrorWithField(errors.New("is the login host of another company"), model.PortalPolicyFieldDomainID)
	}
	global, err := s.getOrNil(ctx, nil)
	if err != nil {
		return err
	}
	if global != nil && global.SharedDomainID != nil && *global.SharedDomainID == *domainID {
		return validate.WrapErrorWithField(
			errors.New("is the shared login host, pick use shared host instead"),
			model.PortalPolicyFieldDomainID,
		)
	}
	return nil
}

// Upsert stores the policy of a company, or of the global default when
// companyID is nil. Every field is replaced, a nil field inherits.
func (s *PortalPolicy) Upsert(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	incoming *model.CompanyPortalPolicy,
) (_ *model.CompanyPortalPolicyView, err error) {
	ae := NewAuditEvent("PortalPolicy.Upsert", session)
	defer s.auditDone(ae, &err)
	ae.Details["scope"] = portalPolicyScope(companyID)
	if companyID != nil {
		ae.Details["companyId"] = companyID.String()
	}
	if err := s.authorize(session, ae); err != nil {
		return nil, err
	}
	isCompanyRow := companyID != nil
	if err := incoming.Validate(isCompanyRow); err != nil {
		return nil, err
	}
	s.hostMu.Lock()
	defer s.hostMu.Unlock()
	unlockCompany, err := refuseDeletingCompany(ctx, s.CompanyRepository, companyID)
	if err != nil {
		return nil, err
	}
	defer unlockCompany()
	// checked under the delete lock, so a company deleted meanwhile is not missed
	if err := s.requireCompany(ctx, companyID); err != nil {
		return nil, err
	}
	var above *model.CompanyPortalPolicy
	if isCompanyRow {
		above, err = s.getOrNil(ctx, nil)
		if err != nil {
			return nil, err
		}
	}
	if err := model.ValidatePortalPolicyDependents(incoming, isCompanyRow, above); err != nil {
		return nil, err
	}
	if isCompanyRow {
		if err := incoming.ValidateLoginHost(above); err != nil {
			return nil, err
		}
	}
	if err := s.validateDomain(ctx, companyID, incoming.DomainID); err != nil {
		return nil, err
	}
	allowDenyIDs, err := s.validateAllowDenies(ctx, companyID, incoming)
	if err != nil {
		return nil, err
	}
	if isCompanyRow && incoming.UsesSharedHost() {
		if err := s.refuseSSOOnlyWithoutEmailDomains(ctx, *companyID); err != nil {
			return nil, err
		}
	}
	before, err := s.resolveAll(ctx, companyID)
	if err != nil {
		return nil, err
	}
	stored, err := s.PortalPolicyRepository.Upsert(ctx, companyID, incoming)
	if err != nil {
		s.Logger.Errorw("failed to save portal policy", "error", err)
		return nil, errs.Wrap(err)
	}
	if stored.ID != nil {
		ae.Details["id"] = stored.ID.String()
	}
	if stored.DomainID != nil {
		ae.Details["domainId"] = stored.DomainID.String()
	}
	if isCompanyRow {
		ae.Details["useSharedHost"] = stored.UsesSharedHost()
	}
	if allowDenyIDs != nil {
		ae.Details["allowDenyIds"] = allowDenyIDs
	}
	s.AuditLogAuthorized(ae)
	s.afterChange(ctx, companyID, before)
	resolved, err := s.Resolve(ctx, companyID)
	if err != nil {
		return nil, err
	}
	view := &model.CompanyPortalPolicyView{Policy: stored, Resolved: resolved, Global: companyID == nil}
	if companyID == nil {
		view.SharedHost, err = s.sharedHost(ctx, stored)
		if err != nil {
			return nil, err
		}
	}
	return view, nil
}

// Delete removes the policy of a company, which then inherits every field
// and has no login host, or the global default when companyID is nil
func (s *PortalPolicy) Delete(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
) (err error) {
	ae := NewAuditEvent("PortalPolicy.Delete", session)
	defer s.auditDone(ae, &err)
	ae.Details["scope"] = portalPolicyScope(companyID)
	if companyID != nil {
		ae.Details["companyId"] = companyID.String()
	}
	if err := s.authorize(session, ae); err != nil {
		return err
	}
	if err := s.requireCompany(ctx, companyID); err != nil {
		return err
	}
	s.hostMu.Lock()
	defer s.hostMu.Unlock()
	before, err := s.resolveAll(ctx, companyID)
	if err != nil {
		return err
	}
	stored, err := s.getOrNil(ctx, companyID)
	if err != nil {
		return err
	}
	if companyID == nil && stored != nil && stored.SharedDomainID != nil {
		// the shared login host is its own setting, so the global row stays
		// with every policy field cleared
		if _, err := s.PortalPolicyRepository.Upsert(ctx, nil, &model.CompanyPortalPolicy{}); err != nil {
			s.Logger.Errorw("failed to clear the global portal policy", "error", err)
			return errs.Wrap(err)
		}
	} else if err := s.PortalPolicyRepository.DeleteByCompanyID(ctx, companyID); err != nil {
		s.Logger.Errorw("failed to delete portal policy", "error", err)
		return errs.Wrap(err)
	}
	s.AuditLogAuthorized(ae)
	s.afterChange(ctx, companyID, before)
	return nil
}

// refuseSSOOnlyWithoutEmailDomains refuses the shared login host for a
// company with SSO only and no email domains: there the email domain picks
// the company, so no one of it could sign in
func (s *PortalPolicy) refuseSSOOnlyWithoutEmailDomains(ctx context.Context, companyID uuid.UUID) error {
	if s.SSORepository == nil {
		return errs.Wrap(errors.New("portal SSO repository is not set"))
	}
	cfg, err := s.SSORepository.GetByCompanyID(ctx, companyID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return errs.Wrap(err)
	}
	if !cfg.Enabled || !cfg.SSOOnly {
		return nil
	}
	domains, err := s.SSORepository.GetEmailDomains(ctx, companyID)
	if err != nil {
		return err
	}
	if len(domains) == 0 {
		return validate.WrapErrorWithField(
			errors.New("the company uses SSO only, add an SSO email domain first"),
			model.PortalPolicyFieldUseSharedHost,
		)
	}
	return nil
}

// resolveAll resolves the policy of every company a change of the scope can
// affect: the one company, or for the global scope every company with a
// row. A company without a row has no login host, so no portal.
func (s *PortalPolicy) resolveAll(ctx context.Context, companyID *uuid.UUID) (map[uuid.UUID]*model.ResolvedPortalPolicy, error) {
	out := map[uuid.UUID]*model.ResolvedPortalPolicy{}
	if companyID != nil {
		r, err := s.Resolve(ctx, companyID)
		if err != nil {
			return nil, err
		}
		out[*companyID] = r
		return out, nil
	}
	rows, err := s.PortalPolicyRepository.GetAllCompanyRows(ctx)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	global, err := s.getOrNil(ctx, nil)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.CompanyID == nil {
			continue
		}
		out[*row.CompanyID] = model.ResolvePortalPolicy(row, global)
	}
	return out, nil
}

// afterChange tells the listeners and ends the portal sessions of every
// company whose portal was turned off or got another login host. A session
// failure is logged; the portal session check refuses such sessions anyway.
func (s *PortalPolicy) afterChange(ctx context.Context, companyID *uuid.UUID, before map[uuid.UUID]*model.ResolvedPortalPolicy) {
	after, err := s.resolveAll(ctx, companyID)
	if err != nil {
		s.Logger.Errorw("failed to resolve portal policy after a change", "error", err)
		after = map[uuid.UUID]*model.ResolvedPortalPolicy{}
	}
	for id, was := range before {
		now, ok := after[id]
		if ok && portalAccessKept(was, now) {
			continue
		}
		cid := id
		if _, err := s.PortalHooks.ExpireCompanySessions(ctx, &cid); err != nil {
			s.Logger.Errorw("failed to end portal sessions after a policy change", "error", err)
		}
	}
	s.PortalHooks.Changed(ctx, PortalChange{Kind: PortalChangePolicy, CompanyID: companyID})
}

// portalAccessKept reports whether sessions made under was stay valid under
// now: the portal stays on with the same login host, own or shared
func portalAccessKept(was, now *model.ResolvedPortalPolicy) bool {
	if !was.IsActive() {
		return true
	}
	if !now.IsActive() {
		return false
	}
	return was.UseSharedHost == now.UseSharedHost && *was.LoginDomainID == *now.LoginDomainID
}

// SetSharedHost sets the shared login host, a global portal domain that is
// no company's own login host, or removes it when domainID is nil. Removing
// it is refused while a company picks it. Companies that sign in on it lose
// their sessions when it changes.
func (s *PortalPolicy) SetSharedHost(
	ctx context.Context,
	session *model.Session,
	domainID *uuid.UUID,
) (_ *model.CompanyPortalPolicyView, err error) {
	ae := NewAuditEvent("PortalPolicy.SetSharedHost", session)
	defer s.auditDone(ae, &err)
	ae.Details["scope"] = portalPolicyScope(nil)
	if domainID != nil {
		ae.Details["domainId"] = domainID.String()
	}
	if err := s.authorize(session, ae); err != nil {
		return nil, err
	}
	s.hostMu.Lock()
	defer s.hostMu.Unlock()
	if domainID == nil {
		count, err := s.PortalPolicyRepository.CountUsingSharedHost(ctx)
		if err != nil {
			return nil, err
		}
		if count > 0 {
			return nil, validate.WrapErrorWithField(
				fmt.Errorf("is used by %d companies, move them to their own login host first", count),
				model.PortalPolicyFieldSharedDomainID,
			)
		}
	} else if err := s.validateSharedDomain(ctx, domainID); err != nil {
		return nil, err
	}
	before, err := s.resolveAll(ctx, nil)
	if err != nil {
		return nil, err
	}
	if err := s.PortalPolicyRepository.SetSharedDomainID(ctx, domainID); err != nil {
		s.Logger.Errorw("failed to save the shared portal login host", "error", err)
		return nil, errs.Wrap(err)
	}
	s.AuditLogAuthorized(ae)
	s.afterChange(ctx, nil, before)
	stored, err := s.getOrNil(ctx, nil)
	if err != nil {
		return nil, err
	}
	resolved, err := s.Resolve(ctx, nil)
	if err != nil {
		return nil, err
	}
	view := &model.CompanyPortalPolicyView{Policy: stored, Resolved: resolved, Global: true}
	view.SharedHost, err = s.sharedHost(ctx, stored)
	if err != nil {
		return nil, err
	}
	return view, nil
}

// validateSharedDomain checks the shared login host: a global portal
// domain that no company uses as its own login host
func (s *PortalPolicy) validateSharedDomain(ctx context.Context, domainID *uuid.UUID) error {
	field := model.PortalPolicyFieldSharedDomainID
	domain, err := s.DomainRepository.GetByID(ctx, domainID, &repository.DomainOption{})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return validate.WrapErrorWithField(errors.New("not found"), field)
	}
	if err != nil {
		return errs.Wrap(err)
	}
	if !domain.IsPortal() {
		return validate.WrapErrorWithField(errors.New("must be a portal domain"), field)
	}
	if _, err := domain.CompanyID.Get(); err == nil {
		return validate.WrapErrorWithField(errors.New("must be a global domain, not the domain of a company"), field)
	}
	if _, err := s.PortalPolicyRepository.GetByDomainID(ctx, domainID); err == nil {
		return validate.WrapErrorWithField(errors.New("is the login host of a company"), field)
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return errs.Wrap(err)
	}
	return nil
}

// GetDomainCheck returns the shared registrable domain warning for a login host
// of a company. domainID picks the domain, nil uses the stored login host of
// the company; with neither the answer is empty.
func (s *PortalPolicy) GetDomainCheck(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	domainID *uuid.UUID,
) (*model.PortalDomainCheck, error) {
	ae := NewAuditEvent("PortalPolicy.GetDomainCheck", session)
	ae.Details["companyId"] = companyID.String()
	if err := s.authorize(session, ae); err != nil {
		return nil, err
	}
	if err := s.requireCompany(ctx, companyID); err != nil {
		return nil, err
	}
	if domainID == nil {
		row, err := s.getOrNil(ctx, companyID)
		if err != nil {
			return nil, err
		}
		if row == nil || row.DomainID == nil {
			return &model.PortalDomainCheck{SharedWith: []string{}}, nil
		}
		domainID = row.DomainID
	}
	// only a domain the company may use is checked
	domain, err := s.DomainRepository.GetByID(ctx, domainID, &repository.DomainOption{})
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if owner, err := domain.CompanyID.Get(); err == nil && owner != *companyID {
		return nil, errs.Wrap(gorm.ErrRecordNotFound)
	}
	// no audit on read
	return s.DomainService.RegistrableDomainCheck(ctx, domainID)
}
