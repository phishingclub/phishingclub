package service

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/random"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/sso"
	"github.com/phishingclub/phishingclub/validate"
	"golang.org/x/oauth2"
	"gorm.io/gorm"
)

// PortalSSOCookieName carries the state, nonce and PKCE verifier of one SSO
// login from the start to the callback
const PortalSSOCookieName = "__Host-portal-sso"

// PortalSSOCookieLife is how long an SSO login may take
const PortalSSOCookieLife = 5 * time.Minute

// portal SSO error reasons, the codes the login page shows
const (
	PortalSSOReasonNoAccount        = "no_account"
	PortalSSOReasonEmailNotVerified = "email_not_verified"
	PortalSSOReasonNoEmail          = "no_email"
	PortalSSOReasonMFARequired      = "mfa_required"
	PortalSSOReasonExpired          = "expired"
	PortalSSOReasonProviderError    = "provider_error"
	PortalSSOReasonDisabled         = "sso_disabled"
	PortalSSOReasonFailed           = "failed"
	// the verified email of the token is not of an email domain of the
	// company, shared login host only
	PortalSSOReasonEmailDomain = "email_domain_mismatch"
)

// ErrPortalSSOEmailDomainTaken refuses an email domain another company has
var ErrPortalSSOEmailDomainTaken = errors.New("is used by another company")

// PortalSSOError is a refused SSO login. Reason is safe to show, Detail is
// for the audit log only.
type PortalSSOError struct {
	Reason string
	Detail string
}

func (e *PortalSSOError) Error() string {
	return "portal SSO refused: " + e.Reason
}

// PortalSSOReason returns the reason code of an SSO error, failed for any
// other error
func PortalSSOReason(err error) string {
	var e *PortalSSOError
	if errors.As(err, &e) {
		return e.Reason
	}
	return PortalSSOReasonFailed
}

func ssoRefused(reason string, detail string) error {
	return &PortalSSOError{Reason: reason, Detail: detail}
}

// portalSSOClient is a built provider client and the config it was built
// from
type portalSSOClient struct {
	key    string
	client *sso.OIDCClient
}

// portalSSOFailRetry is how long a failed discovery is answered from memory
// before the next attempt
const portalSSOFailRetry = 30 * time.Second

// portalSSOFailure is a failed discovery of a config
type portalSSOFailure struct {
	key   string
	err   error
	until time.Time
}

// portalSSOBuild is a discovery in progress, the callers of the same config
// wait for it
type portalSSOBuild struct {
	key    string
	done   chan struct{}
	client *sso.OIDCClient
	err    error
}

// PortalSSO is the per company OpenID Connect sign in of the portal: the
// admin side config and the login and callback of the portal
type PortalSSO struct {
	Common
	SSORepository     *repository.CompanyPortalSSO
	UserRepository    *repository.User
	CompanyRepository *repository.Company
	DomainRepository  *repository.Domain
	SessionRepository *repository.PortalSession
	PolicyService     *PortalPolicy
	// Auth makes the portal sessions and login steps
	Auth *PortalAuth

	// buildClient runs discovery and builds the client of a config, nil
	// uses the issuer of the config
	buildClient func(ctx context.Context, cfg *model.CompanyPortalSSO) (*sso.OIDCClient, error)

	mu       sync.Mutex
	clients  map[uuid.UUID]*portalSSOClient
	failures map[uuid.UUID]*portalSSOFailure
	builds   map[uuid.UUID]*portalSSOBuild
}

// OnPortalChange drops the client of a company that is being deleted, see
// PortalHooks.OnChange
func (s *PortalSSO) OnPortalChange(_ context.Context, change PortalChange) {
	if change.Kind == PortalChangeCompany && change.CompanyID != nil {
		s.dropClient(*change.CompanyID)
	}
}

// clientKey identifies the config a client is built from. It is a hash, so
// the secret is never kept in the key.
func clientKey(cfg *model.CompanyPortalSSO) string {
	h := sha256.New()
	for _, v := range []string{cfg.Preset, cfg.IssuerURL, cfg.ClientID, cfg.ClientSecret, cfg.ScopesOrDefault(), cfg.ACRValues} {
		h.Write([]byte(v))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// newClient runs discovery against the issuer of the config
func (s *PortalSSO) newClient(ctx context.Context, cfg *model.CompanyPortalSSO) (*sso.OIDCClient, error) {
	if s.buildClient != nil {
		return s.buildClient(ctx, cfg)
	}
	if len(cfg.ClientID) > model.PortalSSOMaxClientID {
		return nil, errs.Wrap(errors.New("client id is too long"))
	}
	return sso.NewOIDCClientFromConfig(ctx, sso.OIDCConfig{
		IssuerURL:    cfg.IssuerURL,
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		Scopes:       cfg.ScopesOrDefault(),
		ACRValues:    cfg.ACRValues,
	})
}

// client returns the cached client of the config, built when the config
// changed or none is cached. Callers of the same config share one
// discovery, and a failed one is answered from memory for a while, so
// anonymous logins can not make a discovery each.
func (s *PortalSSO) client(ctx context.Context, companyID uuid.UUID, cfg *model.CompanyPortalSSO) (*sso.OIDCClient, error) {
	key := clientKey(cfg)
	s.mu.Lock()
	if cached := s.clients[companyID]; cached != nil && cached.key == key {
		s.mu.Unlock()
		return cached.client, nil
	}
	if f := s.failures[companyID]; f != nil && f.key == key && time.Now().Before(f.until) {
		s.mu.Unlock()
		return nil, f.err
	}
	b := s.builds[companyID]
	if b == nil || b.key != key {
		b = &portalSSOBuild{key: key, done: make(chan struct{})}
		if s.builds == nil {
			s.builds = map[uuid.UUID]*portalSSOBuild{}
		}
		s.builds[companyID] = b
		// the discovery is shared, so it does not end with the request
		// that started it; it has its own time limit
		go s.runBuild(context.WithoutCancel(ctx), companyID, cfg, b)
	}
	s.mu.Unlock()
	select {
	case <-b.done:
		return b.client, b.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// runBuild runs one shared discovery and keeps the result
func (s *PortalSSO) runBuild(ctx context.Context, companyID uuid.UUID, cfg *model.CompanyPortalSSO, b *portalSSOBuild) {
	c := *cfg
	b.client, b.err = s.newClient(ctx, &c)
	s.mu.Lock()
	if s.builds[companyID] == b {
		delete(s.builds, companyID)
		if b.err == nil {
			s.setClientLocked(companyID, b.key, b.client)
		} else {
			if s.failures == nil {
				s.failures = map[uuid.UUID]*portalSSOFailure{}
			}
			s.failures[companyID] = &portalSSOFailure{key: b.key, err: b.err, until: time.Now().Add(portalSSOFailRetry)}
		}
	}
	s.mu.Unlock()
	close(b.done)
}

func (s *PortalSSO) storeClient(companyID uuid.UUID, key string, c *sso.OIDCClient) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setClientLocked(companyID, key, c)
	delete(s.builds, companyID)
}

func (s *PortalSSO) setClientLocked(companyID uuid.UUID, key string, c *sso.OIDCClient) {
	if s.clients == nil {
		s.clients = map[uuid.UUID]*portalSSOClient{}
	}
	s.clients[companyID] = &portalSSOClient{key: key, client: c}
	delete(s.failures, companyID)
}

func (s *PortalSSO) dropClient(companyID uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.clients, companyID)
	delete(s.failures, companyID)
	delete(s.builds, companyID)
}

// withRedirect is the client with the redirect URL of the company on the
// host. The cached client is shared, so it gets a copy.
func withRedirect(c *sso.OIDCClient, host string, companyID uuid.UUID) *sso.OIDCClient {
	cfg := *c.OAuth2
	cfg.RedirectURL = model.PortalSSOCallbackURL(host, companyID)
	out := *c
	out.OAuth2 = &cfg
	return &out
}

// getOrNil returns the SSO row of a company, nil when none is stored
func (s *PortalSSO) getOrNil(ctx context.Context, companyID uuid.UUID) (*model.CompanyPortalSSO, error) {
	row, err := s.SSORepository.GetByCompanyID(ctx, companyID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return row, nil
}

// authorize checks the session may manage portal SSO
func (s *PortalSSO) authorize(session *model.Session, ae *AuditEvent) error {
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		s.LogAuthError(err)
		return errs.Wrap(err)
	}
	if !isAuthorized {
		s.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	return nil
}

func newPortalSSOEvent(name string, session *model.Session, companyID *uuid.UUID) *AuditEvent {
	ae := NewAuditEvent(name, session)
	if companyID != nil {
		ae.Details["companyId"] = companyID.String()
	}
	return ae
}

// callbackURL is the callback of the login host of the company, empty when
// it has none
func (s *PortalSSO) callbackURL(ctx context.Context, companyID uuid.UUID) (string, error) {
	policy, err := s.PolicyService.Resolve(ctx, &companyID)
	if err != nil {
		return "", err
	}
	if policy.LoginDomainID == nil {
		return "", nil
	}
	domain, err := s.DomainRepository.GetByID(ctx, policy.LoginDomainID, &repository.DomainOption{})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	if err != nil {
		return "", errs.Wrap(err)
	}
	n, err := domain.Name.Get()
	if err != nil {
		return "", nil
	}
	name := strings.ToLower(strings.TrimSpace(n.String()))
	if name == "" {
		return "", nil
	}
	return model.PortalSSOCallbackURL(name, companyID), nil
}

// view is the admin answer of a stored row
func (s *PortalSSO) view(ctx context.Context, companyID uuid.UUID, row *model.CompanyPortalSSO) (*model.CompanyPortalSSOView, error) {
	cb, err := s.callbackURL(ctx, companyID)
	if err != nil {
		return nil, err
	}
	out := &model.CompanyPortalSSOView{SSO: row, CallbackURL: cb}
	if row != nil {
		row.ClientSecret = ""
		row.EmailDomains, err = s.SSORepository.GetEmailDomains(ctx, companyID)
		if err != nil {
			return nil, err
		}
		if row.Enabled && len(row.EmailDomains) == 0 {
			out.NoEmailDomainOnSharedHost, err = s.usesSharedHost(ctx, companyID)
			if err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// usesSharedHost reports whether the company row picks the shared login
// host
func (s *PortalSSO) usesSharedHost(ctx context.Context, companyID uuid.UUID) (bool, error) {
	row, err := s.PolicyService.getOrNil(ctx, &companyID)
	if err != nil {
		return false, err
	}
	return row != nil && row.UsesSharedHost(), nil
}

// checkEmailDomains refuses an email domain that belongs to another company
func (s *PortalSSO) checkEmailDomains(ctx context.Context, companyID uuid.UUID, domains []string) error {
	owners, err := s.SSORepository.GetEmailDomainOwners(ctx, domains)
	if err != nil {
		return err
	}
	for _, d := range domains {
		if owner, ok := owners[d]; ok && owner != companyID {
			return validate.WrapErrorWithField(
				fmt.Errorf("%s %w", d, ErrPortalSSOEmailDomainTaken),
				model.PortalSSOFieldEmailDomains,
			)
		}
	}
	return nil
}

// Get returns the SSO config of a company, the secret left out
func (s *PortalSSO) Get(ctx context.Context, session *model.Session, companyID *uuid.UUID) (*model.CompanyPortalSSOView, error) {
	ae := newPortalSSOEvent("PortalSSO.Get", session, companyID)
	if err := s.authorize(session, ae); err != nil {
		return nil, err
	}
	if companyID == nil {
		return nil, gorm.ErrRecordNotFound
	}
	if _, err := s.CompanyRepository.GetByID(ctx, companyID); err != nil {
		return nil, errs.Wrap(err)
	}
	row, err := s.getOrNil(ctx, *companyID)
	if err != nil {
		return nil, err
	}
	// no audit on read
	return s.view(ctx, *companyID, row)
}

// sameSSOClient reports whether two configs name the same client at the
// same provider, so a stored secret may be kept
func sameSSOClient(a, b *model.CompanyPortalSSO) bool {
	return a.Preset == b.Preset && a.IssuerURL == b.IssuerURL && a.TenantID == b.TenantID && a.ClientID == b.ClientID
}

// linkKey is what an SSO link belongs to: the issuer, which for entra holds
// the tenant, and the client
func linkKey(row *model.CompanyPortalSSO) string {
	if row == nil || (row.IssuerURL == "" && row.ClientID == "") {
		return ""
	}
	return row.IssuerURL + "\n" + row.ClientID
}

// Upsert stores the SSO config of a company. An enabled config is saved
// only when discovery against its issuer works. A blank secret keeps the
// stored one while the preset, issuer, tenant and client stay the same;
// otherwise, or with ClearClientSecret, no secret is stored.
func (s *PortalSSO) Upsert(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	incoming *model.CompanyPortalSSO,
) (_ *model.CompanyPortalSSOView, err error) {
	ae := newPortalSSOEvent("PortalSSO.Upsert", session, companyID)
	defer s.auditDone(ae, &err)
	if err := s.authorize(session, ae); err != nil {
		return nil, err
	}
	if companyID == nil || incoming == nil {
		return nil, gorm.ErrRecordNotFound
	}
	unlockCompany, err := refuseDeletingCompany(ctx, s.CompanyRepository, companyID)
	if err != nil {
		return nil, err
	}
	defer unlockCompany()
	if _, err := s.CompanyRepository.GetByID(ctx, companyID); err != nil {
		return nil, errs.Wrap(err)
	}
	cfg := *incoming
	cfg.Normalize()
	before, err := s.getOrNil(ctx, *companyID)
	if err != nil {
		return nil, err
	}
	switch {
	case cfg.ClearClientSecret:
		cfg.ClientSecret = ""
	case cfg.ClientSecret == "" && before != nil && sameSSOClient(before, &cfg):
		cfg.ClientSecret = before.ClientSecret
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if err := s.checkEmailDomains(ctx, *companyID, cfg.EmailDomains); err != nil {
		return nil, err
	}
	var beforeDomains []string
	if before != nil {
		beforeDomains, err = s.SSORepository.GetEmailDomains(ctx, *companyID)
		if err != nil {
			return nil, err
		}
	}
	var built *sso.OIDCClient
	if cfg.Enabled {
		built, err = s.newClient(ctx, &cfg)
		if err != nil {
			// the detail can name internal hosts, it stays in the server log
			s.Logger.Warnw("failed to configure portal SSO provider", "issuer", cfg.IssuerURL, "error", err)
			return nil, errs.NewCustomError(errors.New("Could not reach the provider, check the issuer"))
		}
	}
	// on the shared login host the email domain picks the company, so SSO
	// only needs one. The login host lock keeps a policy save from moving
	// the company to the shared host between this check and the save.
	s.PolicyService.hostMu.Lock()
	defer s.PolicyService.hostMu.Unlock()
	// email domains are only written under this lock, so a check here can
	// not be overtaken by a save of another company during discovery
	if err := s.checkEmailDomains(ctx, *companyID, cfg.EmailDomains); err != nil {
		return nil, err
	}
	if cfg.Enabled && cfg.SSOOnly && len(cfg.EmailDomains) == 0 {
		shared, err := s.usesSharedHost(ctx, *companyID)
		if err != nil {
			return nil, err
		}
		if shared {
			return nil, validate.WrapErrorWithField(
				errors.New("are required for SSO only on the shared login host"),
				model.PortalSSOFieldEmailDomains,
			)
		}
	}
	// the domains are written first, so a failed write leaves the stored
	// config as it was
	if err := s.SSORepository.ReplaceEmailDomains(ctx, *companyID, cfg.EmailDomains); err != nil {
		s.Logger.Errorw("failed to save portal SSO email domains", "error", err)
		return nil, errs.Wrap(err)
	}
	stored, err := s.SSORepository.Upsert(ctx, *companyID, &cfg)
	if err != nil {
		s.Logger.Errorw("failed to save portal SSO", "error", err)
		return nil, errs.Wrap(err)
	}
	if built != nil {
		// the key of the config the client was built from, so a cached
		// client always holds the secret it was built with
		s.storeClient(*companyID, clientKey(&cfg), built)
	} else {
		s.dropClient(*companyID)
	}
	ae.Details["enabled"] = stored.Enabled
	ae.Details["preset"] = stored.Preset
	ae.Details["ssoOnly"] = stored.SSOOnly
	ae.Details["ssoRequireTOTP"] = stored.SSORequireTOTP
	ae.Details["emailDomains"] = len(cfg.EmailDomains)
	if err := s.afterChange(ctx, ae, *companyID, before, stored); err != nil {
		return nil, err
	}
	// a removed email domain ends the SSO sessions, since on the shared
	// host it picked the company
	if removedEmailDomain(beforeDomains, cfg.EmailDomains) {
		n, err := s.SessionRepository.DeleteByCompanyIDAndAuthMethod(ctx, *companyID, model.PortalAuthSSO)
		if err != nil {
			return nil, errs.Wrap(err)
		}
		prev, _ := ae.Details["expiredSessions"].(int64)
		ae.Details["expiredSessions"] = prev + n
	}
	s.AuditLogAuthorized(ae)
	return s.view(ctx, *companyID, stored)
}

// removedEmailDomain reports whether a domain of before is not in after
func removedEmailDomain(before, after []string) bool {
	for _, d := range before {
		if !slices.Contains(after, d) {
			return true
		}
	}
	return false
}

// afterChange ends what the new config no longer allows. A new provider
// clears every SSO link of the company so it can not take over old links,
// and ends the sessions of the users who had one.
func (s *PortalSSO) afterChange(ctx context.Context, ae *AuditEvent, companyID uuid.UUID, before, after *model.CompanyPortalSSO) error {
	var ended int64
	cleared := false
	if old := linkKey(before); old != "" && old != linkKey(after) {
		cleared = true
		ids, err := s.UserRepository.ClearCompanySSOLinks(ctx, companyID)
		if err != nil {
			return errs.Wrap(err)
		}
		for _, id := range ids {
			n, err := s.SessionRepository.DeleteByUserID(ctx, id, nil)
			if err != nil {
				return errs.Wrap(err)
			}
			ended += n
		}
		ae.Details["linksCleared"] = len(ids)
	}
	wasOn := before != nil && before.Enabled
	isOn := after != nil && after.Enabled
	// sessions made before TOTP after SSO was asked for had no TOTP step
	totpAdded := after != nil && after.SSORequireTOTP && (before == nil || !before.SSORequireTOTP)
	if (wasOn && !isOn) || cleared || totpAdded {
		n, err := s.SessionRepository.DeleteByCompanyIDAndAuthMethod(ctx, companyID, model.PortalAuthSSO)
		if err != nil {
			return errs.Wrap(err)
		}
		ended += n
	}
	wasOnly := wasOn && before.SSOOnly
	if isOn && after.SSOOnly && !wasOnly {
		n, err := s.SessionRepository.DeleteByCompanyIDAndAuthMethod(ctx, companyID, model.PortalAuthPassword)
		if err != nil {
			return errs.Wrap(err)
		}
		ended += n
	}
	ae.Details["expiredSessions"] = ended
	return nil
}

// Delete removes the SSO config of a company, its links and the sessions
// made with it
func (s *PortalSSO) Delete(ctx context.Context, session *model.Session, companyID *uuid.UUID) (err error) {
	ae := newPortalSSOEvent("PortalSSO.Delete", session, companyID)
	defer s.auditDone(ae, &err)
	if err := s.authorize(session, ae); err != nil {
		return err
	}
	if companyID == nil {
		return gorm.ErrRecordNotFound
	}
	if _, err := s.CompanyRepository.GetByID(ctx, companyID); err != nil {
		return errs.Wrap(err)
	}
	before, err := s.getOrNil(ctx, *companyID)
	if err != nil {
		return err
	}
	if err := s.SSORepository.DeleteByCompanyID(ctx, *companyID); err != nil {
		return errs.Wrap(err)
	}
	s.dropClient(*companyID)
	if before != nil {
		// with no config left, nothing may stay linked to the old one
		if err := s.afterChange(ctx, ae, *companyID, before, &model.CompanyPortalSSO{}); err != nil {
			return err
		}
	}
	s.AuditLogAuthorized(ae)
	return nil
}

// Test runs discovery against the stored config of a company
func (s *PortalSSO) Test(ctx context.Context, session *model.Session, companyID *uuid.UUID) (_ *model.PortalSSOTestResult, err error) {
	ae := newPortalSSOEvent("PortalSSO.Test", session, companyID)
	defer s.auditDone(ae, &err)
	if err := s.authorize(session, ae); err != nil {
		return nil, err
	}
	if companyID == nil {
		return nil, gorm.ErrRecordNotFound
	}
	if _, err := s.CompanyRepository.GetByID(ctx, companyID); err != nil {
		return nil, errs.Wrap(err)
	}
	row, err := s.getOrNil(ctx, *companyID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, gorm.ErrRecordNotFound
	}
	out := &model.PortalSSOTestResult{Issuer: row.IssuerURL}
	if row.IssuerURL == "" || row.ClientID == "" {
		out.Error = "the issuer and client id are required"
	} else if _, err := s.newClient(ctx, row); err != nil {
		out.Error = err.Error()
	} else {
		out.OK = true
	}
	ae.Details["ok"] = out.OK
	s.AuditLogAuthorized(ae)
	return out, nil
}

// LoginInfo is what the login page of the company shows of SSO
func (s *PortalSSO) LoginInfo(ctx context.Context, companyID uuid.UUID) (*model.PortalSSOLoginInfo, error) {
	out := &model.PortalSSOLoginInfo{Label: model.PortalSSODefaultLabel}
	row, err := s.getOrNil(ctx, companyID)
	if err != nil || row == nil || !row.Enabled {
		return out, err
	}
	out.Enabled = true
	out.Label = row.LabelOrDefault()
	out.SSOOnly = row.SSOOnly
	return out, nil
}

// SharedLoginInfo is what the shared login page shows of SSO before sign
// in: an email first SSO button when any company there has SSO
func (s *PortalSSO) SharedLoginInfo(ctx context.Context) (*model.PortalSSOLoginInfo, error) {
	out := &model.PortalSSOLoginInfo{Label: model.PortalSSODefaultLabel, Discover: true}
	has, err := s.SSORepository.HasEnabledEmailDomain(ctx)
	if err != nil {
		return out, err
	}
	out.Enabled = has
	return out, nil
}

// sharedSSOCompany returns the company whose SSO signs in users of the
// email domain on the shared host, with its enabled config. ok is false
// when the domain belongs to no company, or its company has SSO off, is
// being deleted, has the portal off, does not pick the shared host or its
// network filters refuse the visitor.
func (s *PortalSSO) sharedSSOCompany(ctx context.Context, emailDomain string) (uuid.UUID, *model.CompanyPortalSSO, bool, error) {
	if emailDomain == "" || model.ValidatePortalEmailDomain(emailDomain) != nil {
		return uuid.Nil, nil, false, nil
	}
	companyID, err := s.SSORepository.GetCompanyByEmailDomain(ctx, emailDomain)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return uuid.Nil, nil, false, nil
	}
	if err != nil {
		return uuid.Nil, nil, false, errs.Wrap(err)
	}
	cfg, err := s.getOrNil(ctx, companyID)
	if err != nil {
		return uuid.Nil, nil, false, err
	}
	if cfg == nil || !cfg.Enabled {
		return uuid.Nil, nil, false, nil
	}
	policy, active, err := s.Auth.companyPortalActive(ctx, companyID)
	if err != nil {
		return uuid.Nil, nil, false, err
	}
	if !active || !policy.UseSharedHost {
		return uuid.Nil, nil, false, nil
	}
	if !s.PolicyService.networkAllows(ctx, policy) {
		return uuid.Nil, nil, false, nil
	}
	return companyID, cfg, true, nil
}

// Discover tells, on the shared host, whether the domain of an email signs
// in with SSO and the URL that starts it. It answers the same for an
// unknown domain and a malformed email. On any other host it is not found.
func (s *PortalSSO) Discover(ctx context.Context, host PortalHost, email string) (*model.PortalSSODiscovery, error) {
	if !host.valid() || !host.Shared {
		return nil, gorm.ErrRecordNotFound
	}
	out := &model.PortalSSODiscovery{}
	if len(email) > 320 {
		return out, nil
	}
	domain := model.EmailDomainOf(email)
	_, cfg, ok, err := s.sharedSSOCompany(ctx, domain)
	if err != nil {
		return nil, err
	}
	if !ok {
		return out, nil
	}
	out.Available = true
	out.Label = cfg.LabelOrDefault()
	out.SSOOnly = cfg.SSOOnly
	out.LoginURL = model.PortalSSODiscoverLoginURL(domain)
	return out, nil
}

// portalSSOState is the content of the SSO cookie. On the shared host
// Shared is set and EmailDomain is the domain that picked the company.
type portalSSOState struct {
	State       string `json:"s"`
	Nonce       string `json:"n"`
	Verifier    string `json:"v"`
	Host        string `json:"h"`
	CompanyID   string `json:"c"`
	Shared      bool   `json:"x,omitempty"`
	EmailDomain string `json:"d,omitempty"`
	Issued      int64  `json:"t"`
}

// portalSSOStateKey signs the SSO cookie, so the company in it can not be
// changed by the browser. It is made once a run: a restart ends the SSO
// logins in progress.
var portalSSOStateKey = sync.OnceValue(func() []byte {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return b
})

func ssoStateMAC(payload string) []byte {
	m := hmac.New(sha256.New, portalSSOStateKey())
	m.Write([]byte(payload))
	return m.Sum(nil)
}

func encodeSSOState(st *portalSSOState) (string, error) {
	b, err := json.Marshal(st)
	if err != nil {
		return "", errs.Wrap(err)
	}
	payload := base64.RawURLEncoding.EncodeToString(b)
	return payload + "." + base64.RawURLEncoding.EncodeToString(ssoStateMAC(payload)), nil
}

func decodeSSOState(raw string) (*portalSSOState, bool) {
	if raw == "" || len(raw) > 2048 {
		return nil, false
	}
	payload, sig, found := strings.Cut(raw, ".")
	if !found {
		return nil, false
	}
	mac, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(mac, ssoStateMAC(payload)) {
		return nil, false
	}
	b, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return nil, false
	}
	st := &portalSSOState{}
	if err := json.Unmarshal(b, st); err != nil {
		return nil, false
	}
	if st.State == "" || st.Nonce == "" || st.Verifier == "" {
		return nil, false
	}
	return st, true
}

// enabledConfig returns the enabled SSO config of the company or an
// sso_disabled refusal
func (s *PortalSSO) enabledConfig(ctx context.Context, companyID uuid.UUID) (*model.CompanyPortalSSO, error) {
	row, err := s.getOrNil(ctx, companyID)
	if err != nil {
		return nil, err
	}
	if row == nil || !row.Enabled {
		return nil, ssoRefused(PortalSSOReasonDisabled, "ssoDisabled")
	}
	return row, nil
}

// StartLogin returns the URL of the provider and the value of the SSO
// cookie. The redirect URL is always the callback on the request host. On
// an own host the company is the one of the host; on the shared host the
// email domain picks it, see Discover, and the signed cookie carries it.
func (s *PortalSSO) StartLogin(ctx context.Context, host PortalHost, emailDomain string) (string, string, error) {
	if !host.valid() {
		return "", "", ssoRefused(PortalSSOReasonFailed, "noHost")
	}
	companyID := host.CompanyID
	var cfg *model.CompanyPortalSSO
	if host.Shared {
		emailDomain = model.NormalizePortalEmailDomain(emailDomain)
		id, found, ok, err := s.sharedSSOCompany(ctx, emailDomain)
		if err != nil {
			return "", "", err
		}
		if !ok {
			return "", "", ssoRefused(PortalSSOReasonDisabled, "noSSOForDomain")
		}
		companyID, cfg = id, found
	} else {
		emailDomain = ""
		found, err := s.enabledConfig(ctx, companyID)
		if err != nil {
			return "", "", err
		}
		cfg = found
	}
	c, err := s.client(ctx, companyID, cfg)
	if err != nil {
		s.Logger.Warnw("portal SSO provider unavailable", "companyId", companyID.String(), "error", err)
		return "", "", ssoRefused(PortalSSOReasonProviderError, "discovery")
	}
	state, err := random.GenerateRandomURLBase64Encoded(32)
	if err != nil {
		return "", "", errs.Wrap(err)
	}
	nonce, err := random.GenerateRandomURLBase64Encoded(32)
	if err != nil {
		return "", "", errs.Wrap(err)
	}
	verifier := sso.NewPKCEVerifier()
	cookie, err := encodeSSOState(&portalSSOState{
		State:       state,
		Nonce:       nonce,
		Verifier:    verifier,
		Host:        host.Host,
		CompanyID:   companyID.String(),
		Shared:      host.Shared,
		EmailDomain: emailDomain,
		Issued:      time.Now().Unix(),
	})
	if err != nil {
		return "", "", err
	}
	return withRedirect(c, host.Host, companyID).AuthCodeURL(state, nonce, verifier), cookie, nil
}

// PortalSSOCallback is what the provider sent back to the callback
type PortalSSOCallback struct {
	// CompanyID is the company in the callback path
	CompanyID     string
	Cookie        string
	State         string
	Code          string
	ProviderError string
	// Issuer is the iss parameter of the answer (RFC 9207), empty when the
	// provider sends none
	Issuer string
	// OldToken is the portal cookie the browser holds, ended on success
	OldToken string
}

// Callback finishes an SSO login: it checks the cookie and the state,
// verifies the ID token, finds the company admin and returns the token of
// a full session or, when the company wants TOTP after SSO, of a TOTP step,
// and the next step. The company is the one of the signed cookie, which on
// an own host must be the company of the host, and always the company in
// the callback path. On the shared host the verified email of the token
// must be of an email domain of the company. Every refusal is a
// *PortalSSOError and audited.
func (s *PortalSSO) Callback(ctx context.Context, client PortalClient, cb PortalSSOCallback) (_ string, _ string, err error) {
	ae := newPortalClientEvent("PortalAuth.LoginSSO", client, nil, client.Host.CompanyID)
	if client.Host.Shared {
		delete(ae.Details, "companyId")
	}
	defer func() {
		if err == nil {
			return
		}
		var e *PortalSSOError
		if errors.As(err, &e) {
			ae.Details["reason"] = e.Detail
			ae.Details["reasonCode"] = e.Reason
			s.AuditLogNotAuthorized(ae)
			return
		}
		s.auditDone(ae, &err)
	}()
	if !client.Host.valid() {
		return "", "", ssoRefused(PortalSSOReasonFailed, "noHost")
	}
	st, ok := decodeSSOState(cb.Cookie)
	if !ok {
		return "", "", ssoRefused(PortalSSOReasonExpired, "noCookie")
	}
	issued := time.Unix(st.Issued, 0)
	if time.Since(issued) > PortalSSOCookieLife || time.Until(issued) > time.Minute {
		return "", "", ssoRefused(PortalSSOReasonExpired, "cookieExpired")
	}
	if st.Host != client.Host.Host || st.Shared != client.Host.Shared {
		return "", "", ssoRefused(PortalSSOReasonFailed, "otherHost")
	}
	companyID, perr := uuid.Parse(st.CompanyID)
	if perr != nil || companyID == uuid.Nil ||
		(!client.Host.Shared && companyID != client.Host.CompanyID) {
		return "", "", ssoRefused(PortalSSOReasonFailed, "otherHost")
	}
	// the answer came to the callback of another company: a provider of one
	// company sent the browser on to the provider of another, refused
	// before any code is sent anywhere
	if pathID, err := uuid.Parse(cb.CompanyID); err != nil || pathID != companyID {
		return "", "", ssoRefused(PortalSSOReasonFailed, "otherCompanyCallback")
	}
	ae.Details["companyId"] = companyID.String()
	if policy, err := s.PolicyService.Resolve(ctx, &companyID); err != nil {
		return "", "", err
	} else if !s.PolicyService.networkAllows(ctx, policy) {
		return "", "", ssoRefused(PortalSSOReasonNoAccount, "network")
	}
	if cb.State == "" || subtle.ConstantTimeCompare([]byte(st.State), []byte(cb.State)) != 1 {
		return "", "", ssoRefused(PortalSSOReasonFailed, "stateMismatch")
	}
	if cb.ProviderError != "" {
		return "", "", ssoRefused(PortalSSOReasonFailed, "providerRefused")
	}
	if cb.Code == "" {
		return "", "", ssoRefused(PortalSSOReasonFailed, "noCode")
	}
	cfg, err := s.enabledConfig(ctx, companyID)
	if err != nil {
		return "", "", err
	}
	ae.Details["preset"] = cfg.Preset
	c, err := s.client(ctx, companyID, cfg)
	if err != nil {
		s.Logger.Warnw("portal SSO provider unavailable", "companyId", companyID.String(), "error", err)
		return "", "", ssoRefused(PortalSSOReasonProviderError, "discovery")
	}
	if cb.Issuer != "" && cb.Issuer != c.Issuer() {
		return "", "", ssoRefused(PortalSSOReasonFailed, "issuerMismatch")
	}
	claims, err := withRedirect(c, client.Host.Host, companyID).ExchangeClaims(ctx, cb.Code, st.Nonce, st.Verifier)
	if err != nil {
		s.Logger.Warnw("portal SSO token refused", "companyId", companyID.String(), "error", err)
		switch {
		case errors.Is(err, errs.ErrSSOMFARequired):
			return "", "", ssoRefused(PortalSSOReasonMFARequired, "mfaRequired")
		case errors.Is(err, sso.ErrOIDCTokenRequest), isOAuthRetrieveError(err):
			return "", "", ssoRefused(PortalSSOReasonProviderError, "tokenRequest")
		default:
			return "", "", ssoRefused(PortalSSOReasonFailed, "idTokenRefused")
		}
	}
	// the exchange may take long; a config changed meanwhile has already
	// ended what it no longer allows and must not get a new session
	if err := s.unchangedConfig(ctx, companyID, cfg); err != nil {
		return "", "", err
	}
	if client.Host.Shared {
		if err := s.checkSharedEmailDomain(ctx, ae, companyID, cfg, claims); err != nil {
			return "", "", err
		}
	}
	lu, linked, err := s.match(ctx, ae, companyID, cfg, claims)
	if err != nil {
		return "", "", err
	}
	userID := lu.User.ID.MustGet()
	// a change between the check above and the new session is caught by a
	// second check after the session is stored, which then removes it and
	// the new link
	recheck := func(sessionID uuid.UUID) error {
		err := s.unchangedConfig(ctx, companyID, cfg)
		if err == nil {
			return nil
		}
		if dErr := s.SessionRepository.DeleteByID(ctx, sessionID); dErr != nil {
			s.Logger.Errorw("failed to remove a portal SSO session after a config change", "error", dErr)
		}
		if linked {
			if _, uErr := s.UserRepository.UnlinkPortalSSO(ctx, companyID, userID, claims.Subject); uErr != nil {
				s.Logger.Errorw("failed to remove a portal SSO link after a config change", "error", uErr)
			}
		}
		return err
	}
	ae.UserID = userID.String()
	if !portalUserAllowed(lu, companyID) {
		return "", "", ssoRefused(PortalSSOReasonNoAccount, "notCompanyAdmin")
	}
	if lu.LockedUntil != nil && lu.LockedUntil.After(time.Now().UTC()) {
		return "", "", ssoRefused(PortalSSOReasonNoAccount, "locked")
	}
	if policy, active, err := s.Auth.companyPortalActive(ctx, companyID); err != nil {
		return "", "", err
	} else if !active || !client.Host.allows(policy) {
		return "", "", ssoRefused(PortalSSOReasonNoAccount, "portalOff")
	}
	if linked {
		link := newPortalClientEvent("PortalAuth.SSOLink", client, &userID, companyID)
		s.AuditLogAuthorized(link)
	}
	// a session or login step the browser already holds ends here
	if cb.OldToken != "" {
		if err := s.SessionRepository.DeleteByTokenHash(ctx, HashPortalToken(cb.OldToken)); err != nil {
			s.Logger.Errorw("failed to remove the old portal session at SSO login", "error", err)
		}
	}
	if cfg.SSORequireTOTP {
		next, err := s.Auth.nextAfterPassword(ctx, lu, client.Host.Host, false)
		if err != nil {
			return "", "", err
		}
		token, row, err := s.Auth.newSession(ctx, userID, companyID, next, model.PortalAuthSSO, client)
		if err != nil {
			return "", "", err
		}
		if err := recheck(row.ID); err != nil {
			return "", "", err
		}
		ae.Details["next"] = next
		s.AuditLogAuthorized(ae)
		return token, next, nil
	}
	token, row, err := s.Auth.newSession(ctx, userID, companyID, model.PortalStageFull, model.PortalAuthSSO, client)
	if err != nil {
		return "", "", err
	}
	if err := recheck(row.ID); err != nil {
		return "", "", err
	}
	if err := s.UserRepository.RecordPortalLogin(ctx, &userID, time.Now().UTC()); err != nil {
		s.Logger.Errorw("failed to set the last portal login", "error", err)
	}
	ae.Details["next"] = model.PortalLoginDone
	ae.Details["sessionIdPrefix"] = sessionIDPrefix(&row.ID)
	s.AuditLogAuthorized(ae)
	return token, model.PortalLoginDone, nil
}

// checkSharedEmailDomain refuses, on the shared host, a token whose email
// is missing, not verified or not of an email domain of the company. The
// email domain picked the company before sign in, so a token of another
// domain must not sign in there, even for a user linked by subject.
func (s *PortalSSO) checkSharedEmailDomain(
	ctx context.Context,
	ae *AuditEvent,
	companyID uuid.UUID,
	cfg *model.CompanyPortalSSO,
	claims *sso.OIDCClaims,
) error {
	if claims.Email == "" {
		return ssoRefused(PortalSSOReasonNoEmail, "noEmail")
	}
	if !ssoEmailVerified(cfg, claims) {
		return ssoRefused(PortalSSOReasonEmailNotVerified, "emailNotVerified")
	}
	domain := model.EmailDomainOf(claims.Email)
	domains, err := s.SSORepository.GetEmailDomains(ctx, companyID)
	if err != nil {
		return err
	}
	if domain == "" || !slices.Contains(domains, domain) {
		ae.Details["emailDomain"] = domain
		return ssoRefused(PortalSSOReasonEmailDomain, "emailDomainMismatch")
	}
	return nil
}

// ssoEmailVerified reports whether the provider vouches for the email of
// the token: email_verified for a generic provider, xms_edov for Entra ID,
// where email_verified is not sent and the email of a guest may be set by
// anyone
func ssoEmailVerified(cfg *model.CompanyPortalSSO, claims *sso.OIDCClaims) bool {
	if cfg.Preset == model.PortalSSOPresetEntra {
		return claims.EmailDomainOwnerVerified
	}
	return claims.EmailVerified
}

// unchangedConfig refuses unless the company SSO is still enabled with the
// provider, client and TOTP rule of cfg
func (s *PortalSSO) unchangedConfig(ctx context.Context, companyID uuid.UUID, cfg *model.CompanyPortalSSO) error {
	now, err := s.enabledConfig(ctx, companyID)
	if err != nil {
		return err
	}
	if linkKey(now) != linkKey(cfg) || clientKey(now) != clientKey(cfg) || now.SSORequireTOTP != cfg.SSORequireTOTP {
		return ssoRefused(PortalSSOReasonDisabled, "configChanged")
	}
	return nil
}

// isOAuthRetrieveError reports an error answer of the token endpoint
func isOAuthRetrieveError(err error) bool {
	var re *oauth2.RetrieveError
	return errors.As(err, &re)
}

// match finds the company admin of the claims inside the company: the one
// linked to the subject, else the one without a link whose email is the
// verified email of the token, which then gets linked. linked is true for
// a new link.
func (s *PortalSSO) match(
	ctx context.Context,
	ae *AuditEvent,
	companyID uuid.UUID,
	cfg *model.CompanyPortalSSO,
	claims *sso.OIDCClaims,
) (*repository.PortalLoginUser, bool, error) {
	bySub, err := s.UserRepository.GetPortalLoginsBySSOID(ctx, companyID, claims.Subject)
	if err != nil {
		return nil, false, errs.Wrap(err)
	}
	switch len(bySub) {
	case 1:
		return bySub[0], false, nil
	case 0:
	default:
		return nil, false, ssoRefused(PortalSSOReasonNoAccount, "subjectNotUnique")
	}
	if claims.Email == "" {
		return nil, false, ssoRefused(PortalSSOReasonNoEmail, "noEmail")
	}
	// the email only links when the provider vouches for it
	if !ssoEmailVerified(cfg, claims) {
		return nil, false, ssoRefused(PortalSSOReasonEmailNotVerified, "emailNotVerified")
	}
	ae.Details["email"] = claims.Email
	byEmail, err := s.UserRepository.GetUnlinkedPortalLoginsByEmail(ctx, companyID, claims.Email)
	if err != nil {
		return nil, false, errs.Wrap(err)
	}
	if len(byEmail) != 1 {
		return nil, false, ssoRefused(PortalSSOReasonNoAccount, "noAccount")
	}
	lu := byEmail[0]
	ok, err := s.UserRepository.LinkPortalSSO(ctx, companyID, lu.User.ID.MustGet(), claims.Subject)
	if err != nil {
		return nil, false, errs.Wrap(err)
	}
	if !ok {
		return nil, false, ssoRefused(PortalSSOReasonNoAccount, "linkRace")
	}
	return lu, true, nil
}
