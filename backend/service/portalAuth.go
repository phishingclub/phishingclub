package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"image/png"
	"slices"
	"strings"
	"time"

	"github.com/boombuler/barcode"
	"github.com/boombuler/barcode/qr"
	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/password"
	"github.com/phishingclub/phishingclub/random"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/vo"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"gorm.io/gorm"
)

// portal login lockout: this many failed passwords within the window lock
// the user for the lock time
const (
	portalLockoutLimit  = 10
	portalLockoutWindow = 15 * time.Minute
	portalLockoutFor    = 15 * time.Minute
	// a longer password is never compared, the dummy hash is used instead
	portalMaxPasswordInput = 1024
)

// PortalCookieName is the cookie of every portal session and login step.
// The __Host- prefix makes the browser refuse it without Secure, with a
// Domain or with a path other than /.
const PortalCookieName = "__Host-portal"

var (
	// ErrPortalInvalidCredentials is the one answer of a refused password
	// login, whatever the reason
	ErrPortalInvalidCredentials = errors.New("Invalid credentials")
	// ErrPortalSessionRefused is a missing, expired or refused session or
	// login step
	ErrPortalSessionRefused = errors.New("portal session refused")
	// ErrPortalWrongCode is a wrong TOTP code
	ErrPortalWrongCode = errors.New("Invalid code")
	// ErrPortalWrongPassword is a wrong current password on a password change
	ErrPortalWrongPassword = errors.New("Wrong password")
	// ErrPortalPasswordRule is a new password that breaks the rules
	ErrPortalPasswordRule = errors.New("The password must be 15 to 65 characters")
	// ErrPortalBadRequest is a login step request that is not well formed
	ErrPortalBadRequest = errors.New("Invalid request")
)

// PortalHost is the portal login host of a request and the company it
// belongs to, as the host dispatch found it. On the shared login host
// Shared is true and CompanyID is uuid.Nil: the company is the one of the
// signed in user.
type PortalHost struct {
	Host      string
	CompanyID uuid.UUID
	Shared    bool
}

// valid reports whether the host is a portal login host: the own host of
// one company, or the shared host without a company
func (h PortalHost) valid() bool {
	if h.Host == "" {
		return false
	}
	if h.Shared {
		return h.CompanyID == uuid.Nil
	}
	return h.CompanyID != uuid.Nil
}

// allows reports whether a company with the policy signs in on the host:
// on the shared host only a company that picks it, on an own host only a
// company that does not
func (h PortalHost) allows(policy *model.ResolvedPortalPolicy) bool {
	return policy != nil && policy.UseSharedHost == h.Shared
}

type portalHostKey struct{}

// WithPortalHost returns a context that carries the portal host
func WithPortalHost(ctx context.Context, host PortalHost) context.Context {
	return context.WithValue(ctx, portalHostKey{}, host)
}

// PortalHostFromContext returns the portal host the dispatch put in the
// context, false when there is none
func PortalHostFromContext(ctx context.Context) (PortalHost, bool) {
	h, ok := ctx.Value(portalHostKey{}).(PortalHost)
	if !ok || !h.valid() {
		return PortalHost{}, false
	}
	return h, true
}

// PortalClient is who sent a portal request. RequestHost is the host the
// request was sent to, with its port, which a passkey origin needs.
type PortalClient struct {
	IP          string
	UserAgent   string
	Host        PortalHost
	RequestHost string
}

// PortalAuth is the company portal login and session service
type PortalAuth struct {
	Common
	SessionRepository      *repository.PortalSession
	UserRepository         *repository.User
	CompanyRepository      *repository.Company
	DomainRepository       *repository.Domain
	PortalPolicyRepository *repository.CompanyPortalPolicy
	PolicyService          *PortalPolicy
	// UserService checks TOTP codes with the attempt limit and the replay
	// cache the admin login uses
	UserService      *User
	PasswordVerifier PasswordVerifier
	PasswordHasher   *password.Argon2Hasher
	// SSORepository tells whether the company allows only SSO login
	SSORepository *repository.CompanyPortalSSO
	// ProgramService tells whether PDF reports are on for the install
	ProgramService *Program
	// PasskeyService holds the passkeys of company admins
	PasskeyService *Passkey
}

// PasswordVerifier checks a password against a stored hash.
// password.ErrBusy means it was not checked.
type PasswordVerifier interface {
	VerifyContext(ctx context.Context, password string, encodedHash string) (bool, error)
}

// ssoOnly reports whether the company refuses password login. A read
// error counts as SSO only, so it fails closed.
func (s *PortalAuth) ssoOnly(ctx context.Context, companyID uuid.UUID) bool {
	if s.SSORepository == nil {
		return false
	}
	row, err := s.SSORepository.GetByCompanyID(ctx, companyID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false
	}
	if err != nil {
		s.Logger.Errorw("failed to read the portal SSO config", "error", err)
		return true
	}
	return row.Enabled && row.SSOOnly
}

// authMethodAllowed reports whether a session made with the auth method may
// still be used: an SSO session needs the company SSO enabled now, a
// password session needs SSO only off now. A read error refuses.
func (s *PortalAuth) authMethodAllowed(ctx context.Context, companyID uuid.UUID, authMethod string) (bool, error) {
	if s.SSORepository == nil {
		return authMethod != model.PortalAuthSSO, nil
	}
	row, err := s.SSORepository.GetByCompanyID(ctx, companyID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		row, err = &model.CompanyPortalSSO{}, nil
	}
	if err != nil {
		return false, errs.Wrap(err)
	}
	switch authMethod {
	case model.PortalAuthSSO:
		return row.Enabled, nil
	case model.PortalAuthPassword:
		return !(row.Enabled && row.SSOOnly), nil
	}
	return false, nil
}

// newPortalToken returns a random cookie token and its stored hash
func newPortalToken() (string, string, error) {
	b, err := random.GenerateRandomBytes(32)
	if err != nil {
		return "", "", errs.Wrap(err)
	}
	token := base64.RawURLEncoding.EncodeToString(b)
	return token, HashPortalToken(token), nil
}

// HashPortalToken is the stored form of a cookie token
func HashPortalToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// newPortalEvent is an audit event of an action on the portal
func newPortalEvent(name string, ip string, userID *uuid.UUID, companyID uuid.UUID) *AuditEvent {
	ae := NewAuditEvent(name, nil)
	ae.IP = ip
	if userID != nil {
		ae.UserID = userID.String()
	}
	ae.Details["actor"] = "portal"
	ae.Details["companyId"] = companyID.String()
	return ae
}

// newPortalClientEvent is a portal event that also holds the login host and
// the browser of the request, cut to the length a session row keeps
func newPortalClientEvent(name string, client PortalClient, userID *uuid.UUID, companyID uuid.UUID) *AuditEvent {
	ae := newPortalEvent(name, client.IP, userID, companyID)
	ae.Details["host"] = client.Host.Host
	ae.Details["sharedHost"] = client.Host.Shared
	ae.Details["userAgent"] = truncate(client.UserAgent, 255)
	return ae
}

// LoadHosts returns the portal login hosts, lowercased, and what each
// serves. An own host is in the set only when its domain is of the portal
// type, global or of the company, the company policy resolves enabled with
// that domain as login host, and the company exists and is not being
// deleted. The shared host is in the set while it is set and its domain is
// a global portal domain. A name that would be both is left out.
func (s *PortalAuth) LoadHosts(ctx context.Context) (map[string]PortalHost, error) {
	out := map[string]PortalHost{}
	var global *model.CompanyPortalPolicy
	g, err := s.PortalPolicyRepository.GetByCompanyID(ctx, nil)
	if err == nil {
		global = g
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errs.Wrap(err)
	}
	rows, err := s.PortalPolicyRepository.GetAllCompanyRows(ctx)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if len(rows) == 0 && (global == nil || global.SharedDomainID == nil) {
		return out, nil
	}
	domains, err := s.DomainRepository.GetPortalDomains(ctx)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	byID := map[uuid.UUID]repository.DomainNameTypeCompany{}
	for _, d := range domains {
		byID[d.ID] = d
	}
	sharedName := ""
	if global != nil && global.SharedDomainID != nil {
		domain, ok := byID[*global.SharedDomainID]
		if ok && domain.Type == model.DomainTypePortal && domain.CompanyID == nil {
			sharedName = strings.ToLower(strings.TrimSpace(domain.Name))
		}
	}
	for _, row := range rows {
		if row.CompanyID == nil {
			continue
		}
		resolved := model.ResolvePortalPolicy(row, global)
		// a company on the shared host is served by the shared host
		if !resolved.IsActive() || resolved.UseSharedHost {
			continue
		}
		domain, ok := byID[*resolved.LoginDomainID]
		if !ok || domain.Type != model.DomainTypePortal {
			continue
		}
		if domain.CompanyID != nil && *domain.CompanyID != *row.CompanyID {
			continue
		}
		companyID := *row.CompanyID
		if _, err := s.CompanyRepository.GetByID(ctx, &companyID); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			return nil, errs.Wrap(err)
		}
		deleting, err := s.CompanyRepository.IsDeleting(ctx, &companyID)
		if err != nil {
			return nil, errs.Wrap(err)
		}
		if deleting {
			continue
		}
		name := strings.ToLower(strings.TrimSpace(domain.Name))
		if name == "" {
			continue
		}
		out[name] = PortalHost{Host: name, CompanyID: companyID}
	}
	if sharedName != "" {
		if _, taken := out[sharedName]; taken {
			// the admin API refuses this, a host that is both serves neither
			s.Logger.Errorw("the shared portal login host is also the login host of a company, neither is served", "host", sharedName)
			delete(out, sharedName)
		} else {
			out[sharedName] = PortalHost{Host: sharedName, Shared: true}
		}
	}
	return out, nil
}

// companyPortalActive reports whether the company exists, is not being
// deleted and its policy resolves enabled with a login host. It returns the
// policy.
func (s *PortalAuth) companyPortalActive(ctx context.Context, companyID uuid.UUID) (*model.ResolvedPortalPolicy, bool, error) {
	deleting, err := s.CompanyRepository.IsDeleting(ctx, &companyID)
	if err != nil {
		return nil, false, errs.Wrap(err)
	}
	if deleting {
		return nil, false, nil
	}
	policy, err := s.PolicyService.Resolve(ctx, &companyID)
	if err != nil {
		return nil, false, errs.Wrap(err)
	}
	if !policy.IsActive() {
		return nil, false, nil
	}
	return policy, true, nil
}

// portalUserAllowed reports whether a user may use the portal of the company
func portalUserAllowed(lu *repository.PortalLoginUser, companyID uuid.UUID) bool {
	return lu != nil &&
		lu.RoleName == data.RoleCompanyUser &&
		lu.CompanyID != nil &&
		*lu.CompanyID == companyID
}

// checkedSession is a stored session that passed every check
type checkedSession struct {
	row    *model.PortalSessionRow
	user   *repository.PortalLoginUser
	policy *model.ResolvedPortalPolicy
}

// check loads the session of the token and refuses it unless, in order: it
// is live and of the stage; its IP is the client IP; its host is the
// request host and, on an own host, its company the company of the host;
// its user exists, is a company admin and belongs to the company; the
// company is not being deleted, its portal is enabled and it signs in on
// this kind of host (the shared host only for a company that picks it); the
// visitor passes the network filters of the company. A session refused on
// IP, host, company or network is removed.
func (s *PortalAuth) check(ctx context.Context, token string, client PortalClient, stages ...string) (*checkedSession, error) {
	if token == "" || !client.Host.valid() {
		return nil, ErrPortalSessionRefused
	}
	row, err := s.SessionRepository.GetActiveByTokenHash(ctx, HashPortalToken(token))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrPortalSessionRefused
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if !slices.Contains(stages, row.Stage) {
		return nil, ErrPortalSessionRefused
	}
	if row.IP != client.IP || row.Host != client.Host.Host ||
		(!client.Host.Shared && row.CompanyID != client.Host.CompanyID) {
		if err := s.SessionRepository.DeleteByID(ctx, row.ID); err != nil {
			s.Logger.Errorw("failed to remove a refused portal session", "error", err)
		}
		ae := newPortalClientEvent("PortalAuth.Session", client, &row.UserID, row.CompanyID)
		ae.Details["reason"] = "clientChanged"
		s.AuditLogNotAuthorized(ae)
		return nil, ErrPortalSessionRefused
	}
	lu, err := s.UserRepository.GetPortalLoginByID(ctx, &row.UserID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrPortalSessionRefused
	}
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if !portalUserAllowed(lu, row.CompanyID) {
		return nil, ErrPortalSessionRefused
	}
	// the sessions a SSO change ends are refused here too, so one made
	// while the change was saved can not outlive it
	if allowed, err := s.authMethodAllowed(ctx, row.CompanyID, row.AuthMethod); err != nil {
		return nil, err
	} else if !allowed {
		return nil, ErrPortalSessionRefused
	}
	policy, ok, err := s.companyPortalActive(ctx, row.CompanyID)
	if err != nil {
		return nil, err
	}
	if !ok || !client.Host.allows(policy) {
		return nil, ErrPortalSessionRefused
	}
	if !s.PolicyService.networkAllows(ctx, policy) {
		s.endNetworkRefused(ctx, row, client.IP)
		return nil, ErrPortalSessionRefused
	}
	return &checkedSession{row: row, user: lu, policy: policy}, nil
}

// Authenticate returns the full session of the token after every check,
// see check. It extends the idle end at most once a minute.
func (s *PortalAuth) Authenticate(ctx context.Context, token string, client PortalClient) (*model.PortalSession, error) {
	cs, err := s.check(ctx, token, client, model.PortalStageFull)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if now.Sub(cs.row.LastSeenAt) >= model.PortalSessionExtendEvery {
		expires := now.Add(model.PortalSessionIdle)
		if expires.After(cs.row.MaxAgeAt) {
			expires = cs.row.MaxAgeAt
		}
		if err := s.SessionRepository.Touch(ctx, cs.row.ID, now, expires); err != nil {
			return nil, errs.Wrap(err)
		}
	}
	return &model.PortalSession{
		ID:         cs.row.ID,
		User:       cs.user.User,
		CompanyID:  cs.row.CompanyID,
		Policy:     cs.policy,
		AuthMethod: cs.row.AuthMethod,
		Host:       cs.row.Host,
		IP:         client.IP,
	}, nil
}

// SessionCompany returns the company of the session of the token when it
// passes every check, see check: a full session or a login step after the
// password or SSO (TOTP, TOTP setup, password renew). It does not extend
// the session. The shared host uses it to show the branding of the company
// of the user signing in; a request without such a session gets none.
func (s *PortalAuth) SessionCompany(ctx context.Context, token string, client PortalClient) (uuid.UUID, bool, error) {
	cs, err := s.check(ctx, token, client,
		model.PortalStageFull,
		model.PortalStageTOTP,
		model.PortalStageTOTPSetup,
		model.PortalStagePasswordRenew,
		model.PortalStageRenewAfterTOTP,
	)
	if errors.Is(err, ErrPortalSessionRefused) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, err
	}
	return cs.row.CompanyID, true, nil
}

// CancelLogin removes the login step of the token, so the next sign in
// starts with no company: on the shared host the branding of the company of
// the user signing in is shown only during its login steps. A token that
// holds no login step, a full session included, is left as it is.
func (s *PortalAuth) CancelLogin(ctx context.Context, token string, client PortalClient) error {
	cs, err := s.check(ctx, token, client,
		model.PortalStageTOTP,
		model.PortalStageTOTPSetup,
		model.PortalStagePasswordRenew,
		model.PortalStageRenewAfterTOTP,
	)
	if errors.Is(err, ErrPortalSessionRefused) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.SessionRepository.DeleteByID(ctx, cs.row.ID); err != nil {
		return errs.Wrap(err)
	}
	ae := newPortalClientEvent("PortalAuth.CancelLogin", client, &cs.row.UserID, cs.row.CompanyID)
	ae.Details["sessionIdPrefix"] = sessionIDPrefix(&cs.row.ID)
	s.AuditLogAuthorized(ae)
	return nil
}

// SignedIn reports whether the token holds a full session that passes every
// check, see check. It never extends the session and never makes one.
func (s *PortalAuth) SignedIn(ctx context.Context, token string, client PortalClient) (bool, error) {
	_, err := s.check(ctx, token, client, model.PortalStageFull)
	if errors.Is(err, ErrPortalSessionRefused) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// newSession stores a session of the stage for a user of the company and
// returns its token. On an own host the company is the one of the host.
func (s *PortalAuth) newSession(ctx context.Context, userID uuid.UUID, companyID uuid.UUID, stage string, authMethod string, client PortalClient) (string, *model.PortalSessionRow, error) {
	if companyID == uuid.Nil || (!client.Host.Shared && companyID != client.Host.CompanyID) {
		return "", nil, ErrPortalSessionRefused
	}
	token, hash, err := newPortalToken()
	if err != nil {
		return "", nil, err
	}
	now := time.Now().UTC()
	row := &model.PortalSessionRow{
		ID:         uuid.New(),
		Stage:      stage,
		AuthMethod: authMethod,
		Host:       client.Host.Host,
		CompanyID:  companyID,
		UserID:     userID,
		IP:         client.IP,
		UserAgent:  truncate(client.UserAgent, 255),
		CreatedAt:  now,
		LastSeenAt: now,
	}
	if stage == model.PortalStageFull {
		row.ExpiresAt = now.Add(model.PortalSessionIdle)
		row.MaxAgeAt = now.Add(model.PortalSessionMaxAge)
	} else {
		row.ExpiresAt = now.Add(model.PortalPendingLife)
		row.MaxAgeAt = row.ExpiresAt
	}
	if err := s.SessionRepository.Insert(ctx, row, hash); err != nil {
		return "", nil, errs.Wrap(err)
	}
	return token, row, nil
}

// prepareTOTPSetup gives a user without TOTP a secret, shown by the setup
// step until it is verified. A portal user has no recovery code, a lost
// authenticator is reset by an administrator. A secret that is still
// pending is kept, so one the user already scanned stays valid on the next
// login, unless fresh asks for a new one.
func (s *PortalAuth) prepareTOTPSetup(ctx context.Context, lu *repository.PortalLoginUser, issuer string, fresh bool) error {
	userID := lu.User.ID.MustGet()
	if !fresh {
		secret, url, err := s.UserRepository.GetTOTP(ctx, &userID)
		if err != nil {
			return errs.Wrap(err)
		}
		if secret != "" && url != "" {
			return nil
		}
	}
	account := ""
	if email, err := lu.User.Email.Get(); err == nil {
		account = email.String()
	}
	if account == "" {
		if name, err := lu.User.Username.Get(); err == nil {
			account = name.String()
		}
	}
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      issuer,
		AccountName: account,
		Algorithm:   otp.AlgorithmSHA1,
	})
	if err != nil {
		return errs.Wrap(err)
	}
	return errs.Wrap(s.UserRepository.SetupTOTP(ctx, &userID, key.Secret(), "", key.URL(), false))
}

// nextAfterPassword is the step after a password: the second factor when
// TOTP or a passkey is set up, else its setup, with a new TOTP secret when
// fresh
func (s *PortalAuth) nextAfterPassword(ctx context.Context, lu *repository.PortalLoginUser, host string, fresh bool) (string, error) {
	hasMFA, err := s.hasMFA(ctx, lu)
	if err != nil {
		return "", err
	}
	if hasMFA {
		return model.PortalStageTOTP, nil
	}
	if err := s.prepareTOTPSetup(ctx, lu, host, fresh); err != nil {
		return "", err
	}
	return model.PortalStageTOTPSetup, nil
}

// loginCompanyAccess reports whether the company picks the shared login
// host and whether the visitor passes its network filters. It always reads
// the policy and runs the filters, also for uuid.Nil, whose policy is the
// global one, so a login runs the same queries for a known and an unknown
// user. A read error refuses both.
func (s *PortalAuth) loginCompanyAccess(ctx context.Context, companyID uuid.UUID) (sharedHost bool, network bool) {
	policy, err := s.PolicyService.Resolve(ctx, &companyID)
	if err != nil {
		s.Logger.Errorw("failed to read the portal policy at login", "error", err)
		return false, false
	}
	return policy.UseSharedHost, s.PolicyService.networkAllows(ctx, policy)
}

// Login checks a username and password on the portal host. On an own host
// the user must be a company admin of the company of the host; on the
// shared host the username picks the user, whose company must pick the
// shared host. Every refusal is ErrPortalInvalidCredentials after a
// password hash compare. On success it returns the token of a login step
// and the step.
func (s *PortalAuth) Login(ctx context.Context, client PortalClient, username string, passwd string, oldToken string) (_ string, _ string, err error) {
	ae := newPortalClientEvent("PortalAuth.LoginPassword", client, nil, client.Host.CompanyID)
	defer s.auditDone(ae, &err)
	if !client.Host.valid() {
		return "", "", ErrPortalSessionRefused
	}
	if client.Host.Shared {
		// the company is known once the user is
		delete(ae.Details, "companyId")
	}
	// a session or login step the browser already holds ends here
	if oldToken != "" {
		if err := s.SessionRepository.DeleteByTokenHash(ctx, HashPortalToken(oldToken)); err != nil {
			s.Logger.Errorw("failed to remove the old portal session at login", "error", err)
		}
	}
	var lu *repository.PortalLoginUser
	if name, verr := vo.NewUsername(username); verr == nil {
		ae.Details["username"] = name.String()
		lu, err = s.UserRepository.GetPortalLoginByUsername(ctx, name.String())
		if errors.Is(err, gorm.ErrRecordNotFound) {
			lu, err = nil, nil
		}
		if err != nil {
			return "", "", errs.Wrap(err)
		}
	} else {
		ae.Details["username"] = "invalid"
	}
	now := time.Now().UTC()
	var userID uuid.UUID
	if lu != nil {
		userID = lu.User.ID.MustGet()
	}
	// the company of the login: the one of the host, or on the shared host
	// the one of the user when it picks the shared host. A visitor the
	// network filters of the company refuse gets no company, so the
	// password is not compared and the attempt is not counted, and the
	// answer is the one of a wrong password.
	companyID := client.Host.CompanyID
	networkRefused := false
	if client.Host.Shared {
		var userCompany uuid.UUID
		if lu != nil && lu.CompanyID != nil {
			userCompany = *lu.CompanyID
		}
		sharedHost, network := s.loginCompanyAccess(ctx, userCompany)
		if sharedHost && userCompany != uuid.Nil {
			if network {
				companyID = userCompany
			} else {
				networkRefused = true
			}
			ae.Details["companyId"] = userCompany.String()
		}
	} else if _, network := s.loginCompanyAccess(ctx, companyID); !network {
		companyID = uuid.Nil
		networkRefused = true
	}
	// an attempt that is compared to the stored hash is counted before the
	// compare, so attempts that run at the same time cannot pass the limit
	reserved := false
	if lu != nil && lu.PasswordHash != "" && lu.RoleName == data.RoleCompanyUser &&
		lu.CompanyID != nil && companyID != uuid.Nil && *lu.CompanyID == companyID {
		reserved, err = s.UserRepository.ReservePortalLoginAttempt(ctx, &userID, now, portalLockoutWindow, portalLockoutLimit)
		if err != nil {
			return "", "", errs.Wrap(err)
		}
	}
	// the attempt is given back unless it ends as a wrong password
	keepAttempt := false
	defer func() {
		if reserved && !keepAttempt {
			if rerr := s.UserRepository.ReleasePortalLoginAttempt(context.WithoutCancel(ctx), &userID); rerr != nil {
				s.Logger.Errorw("failed to give back a portal login attempt", "error", rerr)
			}
		}
	}()
	// a hash is always compared, so every refusal takes the same time
	hash := password.DummyHash
	if reserved {
		hash = lu.PasswordHash
	}
	compared := passwd
	if len(compared) > portalMaxPasswordInput {
		compared = ""
		hash = password.DummyHash
	}
	verified, verr := s.PasswordVerifier.VerifyContext(ctx, compared, hash)
	if errors.Is(verr, password.ErrBusy) {
		ae.Details["reason"] = "busy"
		return "", "", password.ErrBusy
	}
	if verr != nil {
		verified = false
	}
	refuse := func(reason string) (string, string, error) {
		ae.Details["reason"] = reason
		s.AuditLogNotAuthorized(ae)
		return "", "", ErrPortalInvalidCredentials
	}
	if lu == nil {
		return refuse("unknownUser")
	}
	ae.UserID = userID.String()
	if lu.RoleName != data.RoleCompanyUser {
		return refuse("notCompanyAdmin")
	}
	if networkRefused && lu.CompanyID != nil && (client.Host.Shared || *lu.CompanyID == client.Host.CompanyID) {
		return refuse("network")
	}
	if lu.CompanyID == nil || companyID == uuid.Nil || *lu.CompanyID != companyID {
		return refuse("wrongCompany")
	}
	if s.ssoOnly(ctx, companyID) {
		return refuse("ssoOnly")
	}
	if lu.PasswordHash == "" {
		return refuse("noPassword")
	}
	if !reserved {
		return refuse("locked")
	}
	if !verified || hash == password.DummyHash {
		keepAttempt = true
		locked, err := s.UserRepository.LockPortalLoginAtLimit(ctx, &userID, now, portalLockoutLimit, portalLockoutFor)
		if err != nil {
			s.Logger.Errorw("failed to lock a portal login", "error", err)
		}
		if locked {
			lock := newPortalClientEvent("PortalAuth.Lockout", client, &userID, companyID)
			lock.Details["minutes"] = int(portalLockoutFor.Minutes())
			s.AuditLogNotAuthorized(lock)
		}
		return refuse("wrongPassword")
	}
	// wrong attempts that ran at the same time may have locked the user
	// while this one was compared
	fresh, err := s.UserRepository.GetPortalLoginByID(ctx, &userID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return refuse("unknownUser")
	}
	if err != nil {
		return "", "", errs.Wrap(err)
	}
	if fresh.LockedUntil != nil && fresh.LockedUntil.After(time.Now().UTC()) {
		return refuse("locked")
	}
	if policy, ok, err := s.companyPortalActive(ctx, companyID); err != nil {
		return "", "", err
	} else if !ok || !client.Host.allows(policy) {
		return refuse("portalOff")
	}
	// with a second factor set up, it comes before a password renew, so a
	// temporary password alone can not set a new one
	hasMFA, err := s.hasMFA(ctx, lu)
	if err != nil {
		return "", "", err
	}
	next := model.PortalStagePasswordRenew
	if renew, rerr := lu.User.RequirePasswordRenew.Get(); hasMFA || rerr != nil || !renew {
		next, err = s.nextAfterPassword(ctx, lu, client.Host.Host, false)
		if err != nil {
			return "", "", err
		}
	}
	token, _, err := s.newSession(ctx, userID, companyID, next, model.PortalAuthPassword, client)
	if err != nil {
		return "", "", err
	}
	ae.Details["next"] = next
	s.AuditLogAuthorized(ae)
	return token, next, nil
}

// renewDue reports whether a password login must still renew the password
func renewDue(cs *checkedSession) bool {
	renew, err := cs.user.User.RequirePasswordRenew.Get()
	return cs.row.AuthMethod == model.PortalAuthPassword && err == nil && renew
}

// toStage moves a login in progress to the next step, which gets the life
// of a new step
func (s *PortalAuth) toStage(ctx context.Context, cs *checkedSession, stage string) error {
	return errs.Wrap(s.SessionRepository.SetStage(ctx, cs.row.ID, stage, time.Now().UTC().Add(model.PortalPendingLife)))
}

// finish turns a login step into a full session with a new token
func (s *PortalAuth) finish(ctx context.Context, cs *checkedSession, client PortalClient) (string, error) {
	token, row, err := s.newSession(ctx, cs.row.UserID, cs.row.CompanyID, model.PortalStageFull, cs.row.AuthMethod, client)
	if err != nil {
		return "", err
	}
	if err := s.SessionRepository.DeleteByID(ctx, cs.row.ID); err != nil {
		return "", errs.Wrap(err)
	}
	if err := s.UserRepository.RecordPortalLogin(ctx, &cs.row.UserID, time.Now().UTC()); err != nil {
		s.Logger.Errorw("failed to set the last portal login", "error", err)
	}
	ae := newPortalClientEvent("PortalAuth.Login", client, &cs.row.UserID, cs.row.CompanyID)
	ae.Details["authMethod"] = cs.row.AuthMethod
	ae.Details["sessionIdPrefix"] = sessionIDPrefix(&row.ID)
	s.AuditLogAuthorized(ae)
	return token, nil
}

// LoginTOTP checks the TOTP code of the totp step. A code gives a full
// session and its token, or the password renew step when it is due.
func (s *PortalAuth) LoginTOTP(ctx context.Context, client PortalClient, token string, code string) (_ string, _ string, err error) {
	cs, err := s.check(ctx, token, client, model.PortalStageTOTP)
	if err != nil {
		return "", "", err
	}
	ae := newPortalClientEvent("PortalAuth.LoginMFA", client, &cs.row.UserID, cs.row.CompanyID)
	defer s.auditDone(ae, &err)
	ae.Details["method"] = "totp"
	userID := cs.row.UserID
	token64, verr := vo.NewString64(strings.TrimSpace(code))
	if verr != nil {
		// a missing or malformed code uses up an attempt like a wrong one
		if _, ok := takeMFAAttempt(userID.String()); !ok {
			ae.Details["reason"] = "tooManyAttempts"
			s.AuditLogNotAuthorized(ae)
			return "", "", errs.ErrUserMFATooManyAttempts
		}
		ae.Details["reason"] = "wrongCode"
		s.AuditLogNotAuthorized(ae)
		return "", "", ErrPortalWrongCode
	}
	if err := s.UserService.CheckTOTP(ctx, &userID, token64); err != nil {
		if errors.Is(err, errs.ErrUserWrongTOTP) {
			ae.Details["reason"] = "wrongCode"
			s.AuditLogNotAuthorized(ae)
			return "", "", ErrPortalWrongCode
		}
		if errors.Is(err, errs.ErrUserMFATooManyAttempts) {
			ae.Details["reason"] = "tooManyAttempts"
			s.AuditLogNotAuthorized(ae)
		}
		return "", "", err
	}
	if renewDue(cs) {
		if err := s.toStage(ctx, cs, model.PortalStageRenewAfterTOTP); err != nil {
			return "", "", err
		}
		ae.Details["next"] = model.PortalStagePasswordRenew
		s.AuditLogAuthorized(ae)
		return token, model.PortalStagePasswordRenew, nil
	}
	s.AuditLogAuthorized(ae)
	newToken, err := s.finish(ctx, cs, client)
	if err != nil {
		return "", "", err
	}
	return newToken, model.PortalLoginDone, nil
}

// GetTOTPSetup returns the secret and its QR code of the totp_setup step
func (s *PortalAuth) GetTOTPSetup(ctx context.Context, client PortalClient, token string) (*model.PortalTOTPSetup, error) {
	cs, err := s.check(ctx, token, client, model.PortalStageTOTPSetup)
	if err != nil {
		return nil, err
	}
	// a user who set up a second factor meanwhile signs in with it instead
	if hasMFA, err := s.hasMFA(ctx, cs.user); err != nil {
		return nil, err
	} else if hasMFA {
		return nil, ErrPortalSessionRefused
	}
	userID := cs.row.UserID
	secret, url, err := s.UserRepository.GetTOTP(ctx, &userID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	if secret == "" || url == "" {
		if err := s.prepareTOTPSetup(ctx, cs.user, client.Host.Host, true); err != nil {
			return nil, err
		}
		if secret, url, err = s.UserRepository.GetTOTP(ctx, &userID); err != nil {
			return nil, errs.Wrap(err)
		}
	}
	qrURL, err := totpQRDataURL(url)
	if err != nil {
		return nil, err
	}
	return &model.PortalTOTPSetup{Secret: secret, URL: url, QR: qrURL}, nil
}

// totpQRDataURL draws the otpauth URL as a PNG data URL
func totpQRDataURL(url string) (string, error) {
	code, err := qr.Encode(url, qr.M, qr.Auto)
	if err != nil {
		return "", errs.Wrap(err)
	}
	code, err = barcode.Scale(code, 200, 200)
	if err != nil {
		return "", errs.Wrap(err)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, code); err != nil {
		return "", errs.Wrap(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

// VerifyTOTPSetup checks a code against the new secret, turns TOTP on and
// returns the token of the full session, or the same token and the
// password renew step when a password login still has to renew
func (s *PortalAuth) VerifyTOTPSetup(ctx context.Context, client PortalClient, token string, code string) (_ string, _ string, err error) {
	cs, err := s.check(ctx, token, client, model.PortalStageTOTPSetup)
	if err != nil {
		return "", "", err
	}
	ae := newPortalClientEvent("PortalAuth.SetupTOTP", client, &cs.row.UserID, cs.row.CompanyID)
	defer s.auditDone(ae, &err)
	if hasMFA, err := s.hasMFA(ctx, cs.user); err != nil {
		return "", "", err
	} else if hasMFA {
		return "", "", ErrPortalSessionRefused
	}
	userID := cs.row.UserID
	token64, verr := vo.NewString64(strings.TrimSpace(code))
	if verr != nil || token64.String() == "" {
		ae.Details["reason"] = "wrongCode"
		s.AuditLogNotAuthorized(ae)
		return "", "", ErrPortalWrongCode
	}
	if err := s.UserService.CheckPendingTOTP(ctx, &userID, token64); err != nil {
		if errors.Is(err, errs.ErrUserWrongTOTP) {
			ae.Details["reason"] = "wrongCode"
			s.AuditLogNotAuthorized(ae)
			return "", "", ErrPortalWrongCode
		}
		if errors.Is(err, errs.ErrUserMFATooManyAttempts) {
			ae.Details["reason"] = "tooManyAttempts"
			s.AuditLogNotAuthorized(ae)
		}
		return "", "", err
	}
	if err := s.UserRepository.EnableTOTP(ctx, &userID); err != nil {
		return "", "", errs.Wrap(err)
	}
	// a password login that still has to renew the password
	if renewDue(cs) {
		if err := s.toStage(ctx, cs, model.PortalStageRenewAfterTOTP); err != nil {
			return "", "", err
		}
		ae.Details["next"] = model.PortalStagePasswordRenew
		s.AuditLogAuthorized(ae)
		return token, model.PortalStagePasswordRenew, nil
	}
	s.AuditLogAuthorized(ae)
	newToken, err := s.finish(ctx, cs, client)
	if err != nil {
		return "", "", err
	}
	return newToken, model.PortalLoginDone, nil
}

// RenewPassword sets the new password of the password renew step and ends
// every other session of the user. Only a user who must renew gets one.
// After TOTP it returns the token of the full session, else the same token
// and the TOTP step, its setup with a new secret.
func (s *PortalAuth) RenewPassword(ctx context.Context, client PortalClient, token string, newPassword string) (_ string, _ string, err error) {
	cs, err := s.check(ctx, token, client, model.PortalStagePasswordRenew, model.PortalStageRenewAfterTOTP)
	if err != nil {
		return "", "", err
	}
	ae := newPortalClientEvent("PortalAuth.PasswordRenew", client, &cs.row.UserID, cs.row.CompanyID)
	defer s.auditDone(ae, &err)
	pw, verr := vo.NewReasonableLengthPassword(newPassword)
	if verr != nil {
		return "", "", ErrPortalPasswordRule
	}
	hash, err := s.PasswordHasher.HashContext(ctx, pw.String())
	if err != nil {
		return "", "", errs.Wrap(err)
	}
	userID := cs.row.UserID
	// of two logins with the temporary password only the first renews
	changed, err := s.UserRepository.RenewPasswordHashByID(ctx, &userID, hash)
	if err != nil {
		return "", "", errs.Wrap(err)
	}
	if !changed {
		return "", "", ErrPortalSessionRefused
	}
	ended, err := s.SessionRepository.DeleteByUserID(ctx, userID, &cs.row.ID)
	if err != nil {
		return "", "", errs.Wrap(err)
	}
	ae.Details["expiredSessions"] = ended
	if cs.row.Stage == model.PortalStageRenewAfterTOTP {
		ae.Details["next"] = model.PortalLoginDone
		s.AuditLogAuthorized(ae)
		newToken, err := s.finish(ctx, cs, client)
		if err != nil {
			return "", "", err
		}
		return newToken, model.PortalLoginDone, nil
	}
	// a secret shown before the renew may have been seen by someone who
	// held the temporary password, so the setup gets a new one
	next, err := s.nextAfterPassword(ctx, cs.user, client.Host.Host, true)
	if err != nil {
		return "", "", err
	}
	if err := s.toStage(ctx, cs, next); err != nil {
		return "", "", err
	}
	ae.Details["next"] = next
	s.AuditLogAuthorized(ae)
	return token, next, nil
}

// Logout ends the session
func (s *PortalAuth) Logout(ctx context.Context, ps *model.PortalSession) (err error) {
	userID := ps.User.ID.MustGet()
	ae := newPortalEvent("PortalAuth.Logout", ps.IP, &userID, ps.CompanyID)
	defer s.auditDone(ae, &err)
	ae.Details["sessionIdPrefix"] = sessionIDPrefix(&ps.ID)
	if err := s.SessionRepository.DeleteByID(ctx, ps.ID); err != nil {
		return errs.Wrap(err)
	}
	s.AuditLogAuthorized(ae)
	return nil
}

// SessionInfo returns the signed in user, the company name and the policy
// flags
func (s *PortalAuth) SessionInfo(ctx context.Context, ps *model.PortalSession) (*model.PortalSessionInfo, error) {
	companyID := ps.CompanyID
	company, err := s.CompanyRepository.GetByID(ctx, &companyID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	out := &model.PortalSessionInfo{
		Policy: model.ToPortalPolicyFlags(ps.Policy),
	}
	// no report can be made while PDF reports are off for the install
	if out.Policy.DownloadReports && (s.ProgramService == nil || !s.ProgramService.programReportEnabled(ctx)) {
		out.Policy.DownloadReports = false
	}
	if name, err := company.Name.Get(); err == nil {
		out.Company.Name = name.String()
	}
	u := ps.User
	if v, err := u.Name.Get(); err == nil {
		out.User.Name = v.String()
	}
	if v, err := u.Username.Get(); err == nil {
		out.User.Username = v.String()
	}
	if v, err := u.Email.Get(); err == nil {
		out.User.Email = v.String()
	}
	out.User.AuthMethod = ps.AuthMethod
	out.User.HasPassword = u.HasPassword
	return out, nil
}

// ChangePassword changes the password of the signed in user after checking
// the current one, and ends every other session of the user
func (s *PortalAuth) ChangePassword(ctx context.Context, ps *model.PortalSession, current string, newPassword string) (err error) {
	userID := ps.User.ID.MustGet()
	ae := newPortalEvent("PortalAuth.ChangePassword", ps.IP, &userID, ps.CompanyID)
	defer s.auditDone(ae, &err)
	if err := s.checkCurrentPassword(ctx, userID, current); err != nil {
		if errors.Is(err, ErrPortalWrongPassword) {
			ae.Details["reason"] = "wrongPassword"
			s.AuditLogNotAuthorized(ae)
		}
		return err
	}
	pw, verr := vo.NewReasonableLengthPassword(newPassword)
	if verr != nil {
		return ErrPortalPasswordRule
	}
	newHash, err := s.PasswordHasher.HashContext(ctx, pw.String())
	if err != nil {
		return errs.Wrap(err)
	}
	changed, err := s.UserRepository.ChangePasswordHashByID(ctx, &userID, newHash)
	if err != nil {
		return errs.Wrap(err)
	}
	if !changed {
		return errs.Wrap(gorm.ErrRecordNotFound)
	}
	ended, err := s.SessionRepository.DeleteByUserID(ctx, userID, &ps.ID)
	if err != nil {
		return errs.Wrap(err)
	}
	ae.Details["expiredSessions"] = ended
	s.AuditLogAuthorized(ae)
	return nil
}

// summaries maps stored sessions to list rows, current marks the session
// of the request
func portalSessionSummaries(rows *model.Result[model.PortalSessionRow], current *uuid.UUID) *model.Result[model.PortalSessionSummary] {
	out := model.NewEmptyResult[model.PortalSessionSummary]()
	out.HasNextPage = rows.HasNextPage
	for _, r := range rows.Rows {
		created, lastSeen, expires := r.CreatedAt, r.LastSeenAt, r.ExpiresAt
		out.Rows = append(out.Rows, &model.PortalSessionSummary{
			ID:         r.ID,
			CreatedAt:  &created,
			LastSeenAt: &lastSeen,
			ExpiresAt:  &expires,
			IP:         r.IP,
			UserAgent:  r.UserAgent,
			AuthMethod: r.AuthMethod,
			Current:    current != nil && *current == r.ID,
		})
	}
	return out
}

// checkSessionSort refuses a sort column outside the session allowlist
func checkSessionSort(queryArgs *vo.QueryArgs) error {
	if queryArgs != nil && queryArgs.OrderBy != "" && !repository.IsPortalSessionSortColumn(queryArgs.OrderBy) {
		return errs.NewValidationError(errors.New("unknown sort column"))
	}
	return nil
}

// ListSessions lists the live full sessions of the signed in user
func (s *PortalAuth) ListSessions(ctx context.Context, ps *model.PortalSession, queryArgs *vo.QueryArgs) (*model.Result[model.PortalSessionSummary], error) {
	if err := checkSessionSort(queryArgs); err != nil {
		return nil, err
	}
	rows, err := s.SessionRepository.ListActiveFullByUserID(ctx, ps.User.ID.MustGet(), queryArgs)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return portalSessionSummaries(rows, &ps.ID), nil
}

// RevokeSession ends a full session of the signed in user. Any other id is
// gorm.ErrRecordNotFound.
func (s *PortalAuth) RevokeSession(ctx context.Context, ps *model.PortalSession, id uuid.UUID) (err error) {
	userID := ps.User.ID.MustGet()
	ae := newPortalEvent("PortalAuth.RevokeSession", ps.IP, &userID, ps.CompanyID)
	defer s.auditDone(ae, &err)
	ae.Details["sessionIdPrefix"] = sessionIDPrefix(&id)
	n, err := s.SessionRepository.DeleteFullByIDAndUserID(ctx, id, userID)
	if err != nil {
		return errs.Wrap(err)
	}
	if n == 0 {
		ae.Details["reason"] = "notFound"
		s.AuditLogNotAuthorized(ae)
		return gorm.ErrRecordNotFound
	}
	s.AuditLogAuthorized(ae)
	return nil
}

// ExpireByUserID ends every portal session of a user, see PortalSessionStore
func (s *PortalAuth) ExpireByUserID(ctx context.Context, userID *uuid.UUID, except *uuid.UUID) (int64, error) {
	if userID == nil {
		return 0, nil
	}
	return s.SessionRepository.DeleteByUserID(ctx, *userID, except)
}

// ExpireByCompanyID ends every portal session of a company, see
// PortalSessionStore
func (s *PortalAuth) ExpireByCompanyID(ctx context.Context, companyID *uuid.UUID) (int64, error) {
	if companyID == nil {
		return 0, nil
	}
	return s.SessionRepository.DeleteByCompanyID(ctx, *companyID)
}

// ListByUserID lists the live full sessions of a user for the operator, see
// PortalSessionStore
func (s *PortalAuth) ListByUserID(ctx context.Context, userID *uuid.UUID, queryArgs *vo.QueryArgs) (*model.Result[model.PortalUserSession], error) {
	out := model.NewEmptyResult[model.PortalUserSession]()
	if userID == nil {
		return out, nil
	}
	if err := checkSessionSort(queryArgs); err != nil {
		return nil, err
	}
	rows, err := s.SessionRepository.ListActiveFullByUserID(ctx, *userID, queryArgs)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	out.HasNextPage = rows.HasNextPage
	for _, r := range rows.Rows {
		created, lastSeen, expires := r.CreatedAt, r.LastSeenAt, r.ExpiresAt
		out.Rows = append(out.Rows, &model.PortalUserSession{
			IDPrefix:   sessionIDPrefix(&r.ID),
			CreatedAt:  &created,
			LastSeenAt: &lastSeen,
			ExpiresAt:  &expires,
			IP:         r.IP,
			UserAgent:  r.UserAgent,
			AuthMethod: r.AuthMethod,
			Host:       r.Host,
		})
	}
	return out, nil
}

// CleanupExpired removes the portal sessions that ran out
func (s *PortalAuth) CleanupExpired(ctx context.Context) (int64, error) {
	return s.SessionRepository.DeleteExpired(ctx)
}
