package service

import (
	"context"
	"encoding/json"
	"net"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/vo"
)

// AdminPasskeys is the passkey state of the signed in admin user. Supported
// is false when the admin is opened on an address that can not hold
// passkeys, such as an IP address.
type AdminPasskeys struct {
	Passkeys  []model.PasskeyView `json:"passkeys"`
	Host      string              `json:"host"`
	Supported bool                `json:"supported"`
}

// LoginMFA is what an admin login with MFA on may use for the second step
type LoginMFA struct {
	TOTP    bool
	Passkey *model.PasskeyCeremony
	// Hosts are the hosts the passkeys are bound to, set only when the user
	// has passkeys but none for the host of the request
	Hosts []string
}

// sessionUserID returns the id of the user of an authorized session
func (u *User) sessionUserID(session *model.Session, ae *AuditEvent) (uuid.UUID, error) {
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		u.LogAuthError(err)
		return uuid.Nil, errs.Wrap(err)
	}
	if !isAuthorized {
		u.AuditLogNotAuthorized(ae)
		return uuid.Nil, errs.ErrAuthorizationFailed
	}
	if session.User == nil {
		return uuid.Nil, errors.New("user is not loaded in session")
	}
	return session.User.ID.MustGet(), nil
}

// checkUserPassword checks the password of a user. A wrong one is
// errs.ErrAuthenticationFailed.
func (u *User) checkUserPassword(ctx context.Context, userID uuid.UUID, passwd *vo.ReasonableLengthPassword) error {
	hash, err := u.UserRepository.GetPasswordHashByID(ctx, &userID)
	if err != nil || hash == "" {
		return errs.ErrAuthenticationFailed
	}
	ok, err := u.PasswordVerifier.Verify(passwd.String(), hash)
	if isHashBusy(err) {
		return err
	}
	if err != nil || !ok {
		return errs.ErrAuthenticationFailed
	}
	return nil
}

// sessionUserName is the name a new passkey shows in the authenticator
func sessionUserName(session *model.Session) string {
	if v, err := session.User.Username.Get(); err == nil {
		return v.String()
	}
	return ""
}

// ListPasskeys returns the passkeys of the signed in user
func (u *User) ListPasskeys(ctx context.Context, session *model.Session, host string) (*AdminPasskeys, error) {
	ae := NewAuditEvent("User.ListPasskeys", session)
	userID, err := u.sessionUserID(session, ae)
	if err != nil {
		return nil, err
	}
	rows, err := u.PasskeyService.List(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := &AdminPasskeys{Passkeys: []model.PasskeyView{}}
	out.Host = host
	if h, _, err := net.SplitHostPort(host); err == nil {
		out.Host = h
	}
	if rp, err := PasskeyRPFromHost(host); err == nil {
		out.Host = rp.ID
		out.Supported = true
	}
	for _, row := range rows {
		out.Passkeys = append(out.Passkeys, row.View())
	}
	// no audit on read
	return out, nil
}

// BeginPasskeyRegister checks the password of the signed in user and starts
// adding a passkey bound to the host of the request
func (u *User) BeginPasskeyRegister(ctx context.Context, session *model.Session, passwd *vo.ReasonableLengthPassword, host string) (_ *model.PasskeyCeremony, err error) {
	ae := NewAuditEvent("User.BeginPasskeyRegister", session)
	defer u.auditDone(ae, &err)
	userID, err := u.sessionUserID(session, ae)
	if err != nil {
		return nil, err
	}
	rp, err := PasskeyRPFromHost(host)
	if err != nil {
		return nil, err
	}
	if err := u.checkUserPassword(ctx, userID, passwd); err != nil {
		if errors.Is(err, errs.ErrAuthenticationFailed) {
			ae.Details["reason"] = "wrongPassword"
			u.AuditLogNotAuthorized(ae)
		}
		return nil, err
	}
	out, err := u.PasskeyService.BeginRegister(ctx, userID, sessionUserName(session), rp, "")
	if err != nil {
		return nil, err
	}
	// the passkey is audited when it is stored
	return out, nil
}

// FinishPasskeyRegister stores the passkey of a registration the signed in
// user started on the same host
func (u *User) FinishPasskeyRegister(ctx context.Context, session *model.Session, host string, ceremony string, name string, credential json.RawMessage) (_ *model.PasskeyView, err error) {
	ae := NewAuditEvent("User.AddPasskey", session)
	defer u.auditDone(ae, &err)
	userID, err := u.sessionUserID(session, ae)
	if err != nil {
		return nil, err
	}
	rp, err := PasskeyRPFromHost(host)
	if err != nil {
		return nil, err
	}
	p, err := u.PasskeyService.FinishRegister(ctx, ceremony, userID, sessionUserName(session), rp, "", name, credential)
	if errors.Is(err, ErrPasskeyInvalid) {
		ae.Details["reason"] = "invalidPasskey"
		u.AuditLogNotAuthorized(ae)
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	ae.Details["passkeyId"] = p.ID.String()
	ae.Details["rpId"] = p.RPID
	u.AuditLogAuthorized(ae)
	view := p.View()
	return &view, nil
}

// RemovePasskey checks the password of the signed in user and removes one
// of their passkeys
func (u *User) RemovePasskey(ctx context.Context, session *model.Session, passwd *vo.ReasonableLengthPassword, id uuid.UUID) (err error) {
	ae := NewAuditEvent("User.RemovePasskey", session)
	defer u.auditDone(ae, &err)
	ae.Details["passkeyId"] = id.String()
	userID, err := u.sessionUserID(session, ae)
	if err != nil {
		return err
	}
	if err := u.checkUserPassword(ctx, userID, passwd); err != nil {
		if errors.Is(err, errs.ErrAuthenticationFailed) {
			ae.Details["reason"] = "wrongPassword"
			u.AuditLogNotAuthorized(ae)
		}
		return err
	}
	if err := u.PasskeyService.Remove(ctx, userID, id); err != nil {
		return err
	}
	u.AuditLogAuthorized(ae)
	return nil
}

// IsMFAEnabledByUserID reports whether a user has TOTP or a passkey.
// It has no access check, use it only after the password is checked.
func (u *User) IsMFAEnabledByUserID(ctx context.Context, userID *uuid.UUID) (bool, error) {
	totp, err := u.UserRepository.IsTOTPEnabled(ctx, userID)
	if err != nil {
		return false, errs.Wrap(err)
	}
	if totp {
		return true, nil
	}
	n, err := u.PasskeyService.Count(ctx, *userID)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// LoginMFAOptions returns what a user whose password was checked may use for
// the second step on the host: TOTP, and a passkey ceremony when the user
// has passkeys bound to the host. It has no access check.
func (u *User) LoginMFAOptions(ctx context.Context, userID *uuid.UUID, userName string, host string) (*LoginMFA, error) {
	totp, err := u.UserRepository.IsTOTPEnabled(ctx, userID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	out := &LoginMFA{TOTP: totp}
	hosts, err := u.PasskeyService.Hosts(ctx, *userID)
	if err != nil {
		return nil, err
	}
	if len(hosts) == 0 {
		return out, nil
	}
	rp, rpErr := PasskeyRPFromHost(host)
	if rpErr == nil {
		out.Passkey, err = u.PasskeyService.BeginLogin(ctx, *userID, userName, rp, "")
		if err != nil {
			return nil, err
		}
	}
	if out.Passkey == nil {
		out.Hosts = hosts
	}
	return out, nil
}

// CheckLoginPasskey checks the passkey answer of a login whose password was
// checked and audits the result. It has no access check.
func (u *User) CheckLoginPasskey(ctx context.Context, userID *uuid.UUID, host string, ceremony string, credential json.RawMessage, ip string) error {
	rp, err := PasskeyRPFromHost(host)
	if err == nil {
		_, err = u.PasskeyService.FinishLogin(ctx, ceremony, *userID, rp, "", credential)
	}
	if errors.Is(err, ErrPasskeyHost) {
		err = ErrPasskeyInvalid
	}
	u.auditLoginMFA(userID, ip, "passkey", err, ErrPasskeyInvalid)
	return err
}
