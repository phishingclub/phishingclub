package service

import (
	"context"
	"encoding/json"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/password"
	"github.com/phishingclub/phishingclub/repository"
)

// ErrPortalLastFactor is a removal of the only second factor of a user
var ErrPortalLastFactor = errors.New("This is your only sign in method")

// PortalMFAMethods is what the second factor step of a login can use: TOTP,
// and a passkey when the user has one for the host of the request
type PortalMFAMethods struct {
	TOTP    bool `json:"totp"`
	Passkey bool `json:"passkey"`
}

// PortalPasskeys is the passkey state of the signed in user. CanManage is
// false for a session that did not sign in with a password, as a change is
// confirmed with the password.
type PortalPasskeys struct {
	Passkeys  []model.PasskeyView `json:"passkeys"`
	CanManage bool                `json:"canManage"`
	TOTP      bool                `json:"totp"`
}

// hasMFA reports whether the user has TOTP or a passkey on any host
func (s *PortalAuth) hasMFA(ctx context.Context, lu *repository.PortalLoginUser) (bool, error) {
	if lu.User.TOTPEnabled {
		return true, nil
	}
	n, err := s.PasskeyService.Count(ctx, lu.User.ID.MustGet())
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// portalPasskeyRP returns the relying party of a portal request. The host
// the request was sent to must be the portal host of the dispatch.
func portalPasskeyRP(requestHost string, host PortalHost) (PasskeyRP, error) {
	rp, err := PasskeyRPFromHost(requestHost)
	if err != nil {
		return PasskeyRP{}, err
	}
	if rp.ID != host.Host {
		return PasskeyRP{}, ErrPasskeyHost
	}
	return rp, nil
}

// portalUserName is the name a new passkey shows in the authenticator
func portalUserName(u *model.User) string {
	if v, err := u.Username.Get(); err == nil && v.String() != "" {
		return v.String()
	}
	if v, err := u.Email.Get(); err == nil {
		return v.String()
	}
	return ""
}

// checkCurrentPassword checks the password of a signed in user. Every
// refusal compares a hash, so it takes the same time, and is
// ErrPortalWrongPassword.
func (s *PortalAuth) checkCurrentPassword(ctx context.Context, userID uuid.UUID, current string) error {
	stored, err := s.UserRepository.GetPasswordHashByID(ctx, &userID)
	if err != nil {
		return errs.Wrap(err)
	}
	hash := stored
	if hash == "" || len(current) > portalMaxPasswordInput {
		hash = password.DummyHash
		current = ""
	}
	verified, verr := s.PasswordVerifier.VerifyContext(ctx, current, hash)
	if errors.Is(verr, password.ErrBusy) {
		return password.ErrBusy
	}
	if verr != nil || !verified || stored == "" {
		return ErrPortalWrongPassword
	}
	return nil
}

// afterSecondFactor ends a login step whose second factor passed: the
// password renew step when it is still due, else a full session
func (s *PortalAuth) afterSecondFactor(ctx context.Context, cs *checkedSession, client PortalClient, token string, ae *AuditEvent) (string, string, error) {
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

// LoginMFAMethods returns what the second factor step of the token can use
func (s *PortalAuth) LoginMFAMethods(ctx context.Context, client PortalClient, token string) (*PortalMFAMethods, error) {
	cs, err := s.check(ctx, token, client, model.PortalStageTOTP)
	if err != nil {
		return nil, err
	}
	out := &PortalMFAMethods{TOTP: cs.user.User.TOTPEnabled}
	if rp, err := portalPasskeyRP(client.RequestHost, client.Host); err == nil {
		out.Passkey, err = s.PasskeyService.HasOnRP(ctx, cs.row.UserID, rp)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// BeginLoginPasskey starts the passkey ceremony of the second factor step.
// The ceremony is bound to the login step.
func (s *PortalAuth) BeginLoginPasskey(ctx context.Context, client PortalClient, token string) (*model.PasskeyCeremony, error) {
	cs, err := s.check(ctx, token, client, model.PortalStageTOTP)
	if err != nil {
		return nil, err
	}
	rp, err := portalPasskeyRP(client.RequestHost, client.Host)
	if err != nil {
		return nil, ErrPortalBadRequest
	}
	out, err := s.PasskeyService.BeginLogin(ctx, cs.row.UserID, portalUserName(cs.user.User), rp, cs.row.ID.String())
	if err != nil {
		return nil, err
	}
	if out == nil {
		return nil, ErrPortalBadRequest
	}
	return out, nil
}

// LoginPasskey checks the passkey answer of the second factor step. It
// gives a full session and its token, or the password renew step when it
// is due.
func (s *PortalAuth) LoginPasskey(ctx context.Context, client PortalClient, token string, ceremony string, credential json.RawMessage) (_ string, _ string, err error) {
	cs, err := s.check(ctx, token, client, model.PortalStageTOTP)
	if err != nil {
		return "", "", err
	}
	ae := newPortalClientEvent("PortalAuth.LoginMFA", client, &cs.row.UserID, cs.row.CompanyID)
	defer s.auditDone(ae, &err)
	ae.Details["method"] = "passkey"
	rp, err := portalPasskeyRP(client.RequestHost, client.Host)
	if err == nil {
		_, err = s.PasskeyService.FinishLogin(ctx, ceremony, cs.row.UserID, rp, cs.row.ID.String(), credential)
	}
	if errors.Is(err, ErrPasskeyInvalid) || errors.Is(err, ErrPasskeyHost) {
		ae.Details["reason"] = "invalidPasskey"
		s.AuditLogNotAuthorized(ae)
		return "", "", ErrPasskeyInvalid
	}
	if err != nil {
		return "", "", err
	}
	return s.afterSecondFactor(ctx, cs, client, token, ae)
}

// BeginSetupPasskey starts adding the first passkey in the setup step of a
// user with no second factor
func (s *PortalAuth) BeginSetupPasskey(ctx context.Context, client PortalClient, token string) (*model.PasskeyCeremony, error) {
	cs, err := s.check(ctx, token, client, model.PortalStageTOTPSetup)
	if err != nil {
		return nil, err
	}
	if hasMFA, err := s.hasMFA(ctx, cs.user); err != nil {
		return nil, err
	} else if hasMFA {
		return nil, ErrPortalSessionRefused
	}
	rp, err := portalPasskeyRP(client.RequestHost, client.Host)
	if err != nil {
		return nil, ErrPortalBadRequest
	}
	return s.PasskeyService.BeginRegister(ctx, cs.row.UserID, portalUserName(cs.user.User), rp, cs.row.ID.String())
}

// FinishSetupPasskey stores the first passkey of the setup step and returns
// the token of the full session, or the same token and the password renew
// step when a password login still has to renew
func (s *PortalAuth) FinishSetupPasskey(ctx context.Context, client PortalClient, token string, ceremony string, name string, credential json.RawMessage) (_ string, _ string, err error) {
	cs, err := s.check(ctx, token, client, model.PortalStageTOTPSetup)
	if err != nil {
		return "", "", err
	}
	ae := newPortalClientEvent("PortalAuth.SetupPasskey", client, &cs.row.UserID, cs.row.CompanyID)
	defer s.auditDone(ae, &err)
	if hasMFA, err := s.hasMFA(ctx, cs.user); err != nil {
		return "", "", err
	} else if hasMFA {
		return "", "", ErrPortalSessionRefused
	}
	rp, err := portalPasskeyRP(client.RequestHost, client.Host)
	if err != nil {
		return "", "", ErrPortalBadRequest
	}
	p, err := s.PasskeyService.FinishRegister(ctx, ceremony, cs.row.UserID, portalUserName(cs.user.User), rp, cs.row.ID.String(), name, credential)
	if errors.Is(err, ErrPasskeyInvalid) {
		ae.Details["reason"] = "invalidPasskey"
		s.AuditLogNotAuthorized(ae)
		return "", "", err
	}
	if err != nil {
		return "", "", err
	}
	ae.Details["passkeyId"] = p.ID.String()
	ae.Details["rpId"] = p.RPID
	// the setup step showed a TOTP secret, which is not used now
	if err := s.UserRepository.ClearPendingTOTP(ctx, &cs.row.UserID); err != nil {
		return "", "", err
	}
	return s.afterSecondFactor(ctx, cs, client, token, ae)
}

// canManagePasskeys reports whether a session may change passkeys: only one
// that signed in with a password, as each change is confirmed with it
func canManagePasskeys(ps *model.PortalSession) bool {
	return ps.AuthMethod == model.PortalAuthPassword
}

// ListPasskeys returns the passkeys of the signed in user
func (s *PortalAuth) ListPasskeys(ctx context.Context, ps *model.PortalSession) (*PortalPasskeys, error) {
	userID := ps.User.ID.MustGet()
	out := &PortalPasskeys{
		Passkeys:  []model.PasskeyView{},
		CanManage: canManagePasskeys(ps),
		TOTP:      ps.User.TOTPEnabled,
	}
	if !out.CanManage {
		return out, nil
	}
	rows, err := s.PasskeyService.List(ctx, userID)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out.Passkeys = append(out.Passkeys, row.View())
	}
	return out, nil
}

// BeginAddPasskey checks the password of the signed in user and starts
// adding a passkey bound to the portal host. The ceremony is bound to the
// session.
func (s *PortalAuth) BeginAddPasskey(ctx context.Context, ps *model.PortalSession, requestHost string, current string) (_ *model.PasskeyCeremony, err error) {
	userID := ps.User.ID.MustGet()
	ae := newPortalEvent("PortalAuth.BeginAddPasskey", ps.IP, &userID, ps.CompanyID)
	defer s.auditDone(ae, &err)
	if !canManagePasskeys(ps) {
		return nil, ErrPortalBadRequest
	}
	rp, err := portalPasskeyRP(requestHost, PortalHost{Host: ps.Host})
	if err != nil {
		return nil, ErrPortalBadRequest
	}
	if err := s.checkCurrentPassword(ctx, userID, current); err != nil {
		if errors.Is(err, ErrPortalWrongPassword) {
			ae.Details["reason"] = "wrongPassword"
			s.AuditLogNotAuthorized(ae)
		}
		return nil, err
	}
	// the passkey is audited when it is stored
	return s.PasskeyService.BeginRegister(ctx, userID, portalUserName(ps.User), rp, ps.ID.String())
}

// FinishAddPasskey stores the passkey of a registration the session started
func (s *PortalAuth) FinishAddPasskey(ctx context.Context, ps *model.PortalSession, requestHost string, ceremony string, name string, credential json.RawMessage) (_ *model.PasskeyView, err error) {
	userID := ps.User.ID.MustGet()
	ae := newPortalEvent("PortalAuth.AddPasskey", ps.IP, &userID, ps.CompanyID)
	defer s.auditDone(ae, &err)
	if !canManagePasskeys(ps) {
		return nil, ErrPortalBadRequest
	}
	rp, err := portalPasskeyRP(requestHost, PortalHost{Host: ps.Host})
	if err != nil {
		return nil, ErrPortalBadRequest
	}
	p, err := s.PasskeyService.FinishRegister(ctx, ceremony, userID, portalUserName(ps.User), rp, ps.ID.String(), name, credential)
	if errors.Is(err, ErrPasskeyInvalid) {
		ae.Details["reason"] = "invalidPasskey"
		s.AuditLogNotAuthorized(ae)
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	ae.Details["passkeyId"] = p.ID.String()
	ae.Details["rpId"] = p.RPID
	s.AuditLogAuthorized(ae)
	view := p.View()
	return &view, nil
}

// RemovePasskey checks the password of the signed in user and removes one
// of their passkeys. The last second factor of a user is kept, as the
// portal always asks for one.
func (s *PortalAuth) RemovePasskey(ctx context.Context, ps *model.PortalSession, current string, id uuid.UUID) (err error) {
	userID := ps.User.ID.MustGet()
	ae := newPortalEvent("PortalAuth.RemovePasskey", ps.IP, &userID, ps.CompanyID)
	defer s.auditDone(ae, &err)
	ae.Details["passkeyId"] = id.String()
	if !canManagePasskeys(ps) {
		return ErrPortalBadRequest
	}
	// a passkey of another user is not found, whatever the password
	rows, err := s.PasskeyService.List(ctx, userID)
	if err != nil {
		return err
	}
	owned := false
	for _, row := range rows {
		owned = owned || row.ID == id
	}
	if !owned {
		return ErrPasskeyNotFound
	}
	if err := s.checkCurrentPassword(ctx, userID, current); err != nil {
		if errors.Is(err, ErrPortalWrongPassword) {
			ae.Details["reason"] = "wrongPassword"
			s.AuditLogNotAuthorized(ae)
		}
		return err
	}
	totp, err := s.UserRepository.IsTOTPEnabled(ctx, &userID)
	if err != nil {
		return errs.Wrap(err)
	}
	// without TOTP the user signs in with a passkey of this portal host, so
	// one of those must stay: a passkey of another host can not sign in here
	if !totp {
		left := 0
		for _, row := range rows {
			if row.ID != id && row.RPID == ps.Host {
				left++
			}
		}
		if left == 0 {
			ae.Details["reason"] = "lastFactor"
			s.AuditLogNotAuthorized(ae)
			return ErrPortalLastFactor
		}
	}
	if err := s.PasskeyService.Remove(ctx, userID, id); err != nil {
		return err
	}
	s.AuditLogAuthorized(ae)
	return nil
}
