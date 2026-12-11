package service

import (
	"context"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/password"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/validate"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
)

// CompanyAdmin is the service the operator manages company admins with.
// Every method takes the company from the request path and only acts on a
// user that has the company admin role and belongs to that company; any
// other user is not found.
type CompanyAdmin struct {
	Common
	UserRepository    *repository.User
	RoleRepository    *repository.Role
	CompanyRepository *repository.Company
	PasswordHasher    *password.Argon2Hasher
	// PortalHooks ends the portal sessions of a changed company admin
	PortalHooks *PortalHooks
	// PasskeyService counts the passkeys of company admins
	PasskeyService *Passkey
}

// CompanyAdminCreateRequest creates a company admin. Without a password and
// not SSO only, a temporary password is made and returned once. An SSO only
// admin has no password and can not log in with one.
type CompanyAdminCreateRequest struct {
	Name     vo.UserFullname `json:"name"`
	Username vo.Username     `json:"username"`
	Email    vo.Email        `json:"email"`
	// Password is optional, a temporary password that must be renewed
	Password *vo.ReasonableLengthPassword `json:"password"`
	SSOOnly  bool                         `json:"ssoOnly"`
}

// CompanyAdminUpdateRequest changes the fields that are set
type CompanyAdminUpdateRequest struct {
	Name     *vo.UserFullname `json:"name"`
	Username *vo.Username     `json:"username"`
	Email    *vo.Email        `json:"email"`
}

// CompanyAdminPasswordRequest sets a temporary password; without one a
// password is made and returned once
type CompanyAdminPasswordRequest struct {
	Password *vo.ReasonableLengthPassword `json:"password"`
}

// validate checks the required fields were given
func (r *CompanyAdminCreateRequest) validate() error {
	if r.Name.String() == "" {
		return validate.WrapErrorWithField(errors.New("is required"), "name")
	}
	if r.Username.String() == "" {
		return validate.WrapErrorWithField(errors.New("is required"), "username")
	}
	if r.Email.String() == "" {
		return validate.WrapErrorWithField(errors.New("is required"), "email")
	}
	if r.SSOOnly && r.Password != nil {
		return validate.WrapErrorWithField(errors.New("an SSO only admin has no password"), "password")
	}
	return nil
}

// errNotUnique is the answer for a taken username or email. It never names
// the company or user that holds the name.
var errNotUnique = errors.New("not unique")

func (s *CompanyAdmin) authorize(session *model.Session, ae *AuditEvent) error {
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

func newCompanyAdminEvent(name string, session *model.Session, companyID *uuid.UUID, userID *uuid.UUID) *AuditEvent {
	ae := NewAuditEvent(name, session)
	if companyID != nil {
		ae.Details["companyId"] = companyID.String()
	}
	if userID != nil {
		ae.Details["userId"] = userID.String()
	}
	return ae
}

// requireCompany returns gorm.ErrRecordNotFound for an unknown company
func (s *CompanyAdmin) requireCompany(ctx context.Context, companyID *uuid.UUID) error {
	if companyID == nil {
		return errs.Wrap(gorm.ErrRecordNotFound)
	}
	if _, err := s.CompanyRepository.GetByID(ctx, companyID); err != nil {
		return errs.Wrap(err)
	}
	return nil
}

// target loads the company admin of the company, gorm.ErrRecordNotFound for
// any other user
func (s *CompanyAdmin) target(ctx context.Context, companyID *uuid.UUID, userID *uuid.UUID) (*model.User, error) {
	if err := s.requireCompany(ctx, companyID); err != nil {
		return nil, err
	}
	user, err := s.UserRepository.GetCompanyAdminByID(ctx, companyID, userID)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return user, nil
}

// checkUnique refuses a username or email another user holds. except is the
// user being changed.
func (s *CompanyAdmin) checkUnique(ctx context.Context, username *vo.Username, email *vo.Email, except *uuid.UUID) error {
	isOther := func(u *model.User) bool {
		id, err := u.ID.Get()
		return err != nil || except == nil || id != *except
	}
	if username != nil {
		u, err := s.UserRepository.GetByUsername(ctx, username, &repository.UserOption{})
		if err == nil && isOther(u) {
			return validate.WrapErrorWithField(errNotUnique, "username")
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return errs.Wrap(err)
		}
	}
	if email != nil {
		u, err := s.UserRepository.GetByEmail(ctx, email, &repository.UserOption{})
		if err == nil && isOther(u) {
			return validate.WrapErrorWithField(errNotUnique, "email")
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return errs.Wrap(err)
		}
	}
	return nil
}

// expireSessions ends the portal sessions of a company admin and notes how
// many in the event
func (s *CompanyAdmin) expireSessions(ctx context.Context, ae *AuditEvent, userID *uuid.UUID) error {
	n, err := s.PortalHooks.ExpireUserSessions(ctx, userID, nil)
	if err != nil {
		s.Logger.Errorw("failed to end portal sessions of a company admin", "error", err)
		return errs.Wrap(err)
	}
	ae.Details["expiredSessions"] = n
	return nil
}

// newTemporaryPassword returns the given password, or makes one
func newTemporaryPassword(given *vo.ReasonableLengthPassword) (*vo.ReasonableLengthPassword, bool, error) {
	if given != nil {
		return given, false, nil
	}
	p, err := vo.NewReasonableLengthPasswordGenerated()
	if err != nil {
		return nil, false, errs.Wrap(err)
	}
	return p, true, nil
}

// List returns the company admins of a company, paged
func (s *CompanyAdmin) List(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	queryArgs *vo.QueryArgs,
) (*model.Result[model.CompanyAdmin], error) {
	ae := newCompanyAdminEvent("CompanyAdmin.List", session, companyID, nil)
	if err := s.authorize(session, ae); err != nil {
		return nil, err
	}
	if err := s.requireCompany(ctx, companyID); err != nil {
		return nil, err
	}
	users, err := s.UserRepository.GetCompanyAdmins(ctx, companyID, queryArgs)
	if err != nil {
		s.Logger.Errorw("failed to list company admins", "error", err)
		return nil, errs.Wrap(err)
	}
	ids := make([]uuid.UUID, 0, len(users.Rows))
	for _, u := range users.Rows {
		if id, err := u.ID.Get(); err == nil {
			ids = append(ids, id)
		}
	}
	passkeys, err := s.PasskeyService.Repository.CountByUserIDs(ctx, ids)
	if err != nil {
		s.Logger.Errorw("failed to count company admin passkeys", "error", err)
		return nil, errs.Wrap(err)
	}
	out := model.NewEmptyResult[model.CompanyAdmin]()
	out.HasNextPage = users.HasNextPage
	for _, u := range users.Rows {
		admin := model.ToCompanyAdmin(u)
		admin.Passkeys = passkeys[admin.ID]
		out.Rows = append(out.Rows, admin)
	}
	// no audit on read
	return out, nil
}

// Get returns one company admin of the company
func (s *CompanyAdmin) Get(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	userID *uuid.UUID,
) (*model.CompanyAdmin, error) {
	ae := newCompanyAdminEvent("CompanyAdmin.Get", session, companyID, userID)
	if err := s.authorize(session, ae); err != nil {
		return nil, err
	}
	user, err := s.target(ctx, companyID, userID)
	if err != nil {
		return nil, err
	}
	admin := model.ToCompanyAdmin(user)
	n, err := s.PasskeyService.Count(ctx, admin.ID)
	if err != nil {
		s.Logger.Errorw("failed to count company admin passkeys", "error", err)
		return nil, errs.Wrap(err)
	}
	admin.Passkeys = int(n)
	// no audit on read
	return admin, nil
}

// Create makes a company admin of the company. It returns the id and the
// temporary password when one was made, which is shown only this once.
func (s *CompanyAdmin) Create(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	req *CompanyAdminCreateRequest,
) (_ *uuid.UUID, _ string, err error) {
	ae := newCompanyAdminEvent("CompanyAdmin.Create", session, companyID, nil)
	defer s.auditDone(ae, &err)
	if err := s.authorize(session, ae); err != nil {
		return nil, "", err
	}
	unlockCompany, err := refuseDeletingCompany(ctx, s.CompanyRepository, companyID)
	if err != nil {
		return nil, "", err
	}
	defer unlockCompany()
	if err := s.requireCompany(ctx, companyID); err != nil {
		return nil, "", err
	}
	if err := req.validate(); err != nil {
		return nil, "", err
	}
	if err := s.checkUnique(ctx, &req.Username, &req.Email, nil); err != nil {
		return nil, "", err
	}
	role, err := s.RoleRepository.GetByName(ctx, data.RoleCompanyUser)
	if err != nil {
		return nil, "", errs.Wrap(err)
	}
	user := &model.User{
		Name:                 nullable.NewNullableWithValue(req.Name),
		Username:             nullable.NewNullableWithValue(req.Username),
		Email:                nullable.NewNullableWithValue(req.Email),
		CompanyID:            nullable.NewNullableWithValue(*companyID),
		RoleID:               nullable.NewNullableWithValue(role.ID),
		Role:                 role,
		RequirePasswordRenew: nullable.NewNullableWithValue(!req.SSOOnly),
	}
	if err := user.Validate(); err != nil {
		return nil, "", err
	}
	// an SSO only admin keeps an empty hash, which password login always
	// refuses after a compare against a dummy hash
	hash := ""
	shown := ""
	if !req.SSOOnly {
		pw, made, err := newTemporaryPassword(req.Password)
		if err != nil {
			return nil, "", err
		}
		hash, err = s.PasswordHasher.Hash(pw.String())
		if isHashBusy(err) {
			return nil, "", err
		}
		if err != nil {
			s.Logger.Errorw("failed to hash company admin password", "error", err)
			return nil, "", errs.Wrap(err)
		}
		if made {
			shown = pw.String()
		}
	}
	id, err := s.UserRepository.Insert(ctx, user, hash, "")
	if err != nil {
		s.Logger.Errorw("failed to create company admin", "error", err)
		return nil, "", errs.Wrap(err)
	}
	ae.Details["userId"] = id.String()
	ae.Details["ssoOnly"] = req.SSOOnly
	s.AuditLogAuthorized(ae)
	return id, shown, nil
}

// Update changes the name, username and email that are set
func (s *CompanyAdmin) Update(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	userID *uuid.UUID,
	req *CompanyAdminUpdateRequest,
) (err error) {
	ae := newCompanyAdminEvent("CompanyAdmin.Update", session, companyID, userID)
	defer s.auditDone(ae, &err)
	if err := s.authorize(session, ae); err != nil {
		return err
	}
	current, err := s.target(ctx, companyID, userID)
	if err != nil {
		return err
	}
	if err := s.checkUnique(ctx, req.Username, req.Email, userID); err != nil {
		return err
	}
	changes := &model.User{}
	if req.Name != nil {
		changes.Name.Set(*req.Name)
		current.Name.Set(*req.Name)
	}
	if req.Username != nil {
		changes.Username.Set(*req.Username)
		current.Username.Set(*req.Username)
	}
	if req.Email != nil {
		changes.Email.Set(*req.Email)
		current.Email.Set(*req.Email)
	}
	if err := current.Validate(); err != nil {
		return err
	}
	if err := s.UserRepository.UpdateByID(ctx, userID, changes); err != nil {
		s.Logger.Errorw("failed to update company admin", "error", err)
		return errs.Wrap(err)
	}
	s.AuditLogAuthorized(ae)
	return nil
}

// Delete removes a company admin and ends its portal sessions
func (s *CompanyAdmin) Delete(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	userID *uuid.UUID,
) (err error) {
	ae := newCompanyAdminEvent("CompanyAdmin.Delete", session, companyID, userID)
	defer s.auditDone(ae, &err)
	if err := s.authorize(session, ae); err != nil {
		return err
	}
	if _, err := s.target(ctx, companyID, userID); err != nil {
		return err
	}
	if err := s.UserRepository.DeleteCompanyUserByID(ctx, userID); err != nil {
		s.Logger.Errorw("failed to delete company admin", "error", err)
		return errs.Wrap(err)
	}
	if err := s.expireSessions(ctx, ae, userID); err != nil {
		return err
	}
	s.AuditLogAuthorized(ae)
	return nil
}

// ResetPassword sets a temporary password that must be renewed at the next
// login, clears the lockout and ends the portal sessions. It returns the
// password when one was made, shown only this once.
func (s *CompanyAdmin) ResetPassword(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	userID *uuid.UUID,
	req *CompanyAdminPasswordRequest,
) (_ string, err error) {
	ae := newCompanyAdminEvent("CompanyAdmin.ResetPassword", session, companyID, userID)
	defer s.auditDone(ae, &err)
	if err := s.authorize(session, ae); err != nil {
		return "", err
	}
	if _, err := s.target(ctx, companyID, userID); err != nil {
		return "", err
	}
	var given *vo.ReasonableLengthPassword
	if req != nil {
		given = req.Password
	}
	pw, made, err := newTemporaryPassword(given)
	if err != nil {
		return "", err
	}
	hash, err := s.PasswordHasher.Hash(pw.String())
	if isHashBusy(err) {
		return "", err
	}
	if err != nil {
		s.Logger.Errorw("failed to hash company admin password", "error", err)
		return "", errs.Wrap(err)
	}
	if err := s.UserRepository.ResetPasswordByID(ctx, userID, hash); err != nil {
		s.Logger.Errorw("failed to reset company admin password", "error", err)
		return "", errs.Wrap(err)
	}
	if err := s.expireSessions(ctx, ae, userID); err != nil {
		return "", err
	}
	s.AuditLogAuthorized(ae)
	if made {
		return pw.String(), nil
	}
	return "", nil
}

// ResetTOTP removes the TOTP and the passkeys of a company admin, who sets
// up a second factor again at the next login, and ends the portal sessions
func (s *CompanyAdmin) ResetTOTP(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	userID *uuid.UUID,
) (err error) {
	ae := newCompanyAdminEvent("CompanyAdmin.ResetTOTP", session, companyID, userID)
	defer s.auditDone(ae, &err)
	if err := s.authorize(session, ae); err != nil {
		return err
	}
	if _, err := s.target(ctx, companyID, userID); err != nil {
		return err
	}
	if err := s.UserRepository.RemoveAllMFA(ctx, userID); err != nil {
		s.Logger.Errorw("failed to reset company admin MFA", "error", err)
		return errs.Wrap(err)
	}
	if err := s.expireSessions(ctx, ae, userID); err != nil {
		return err
	}
	s.AuditLogAuthorized(ae)
	return nil
}

// Unlock clears the failed logins and the lockout of a company admin
func (s *CompanyAdmin) Unlock(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	userID *uuid.UUID,
) (err error) {
	ae := newCompanyAdminEvent("CompanyAdmin.Unlock", session, companyID, userID)
	defer s.auditDone(ae, &err)
	if err := s.authorize(session, ae); err != nil {
		return err
	}
	if _, err := s.target(ctx, companyID, userID); err != nil {
		return err
	}
	if err := s.UserRepository.UnlockByID(ctx, userID); err != nil {
		s.Logger.Errorw("failed to unlock company admin", "error", err)
		return errs.Wrap(err)
	}
	s.AuditLogAuthorized(ae)
	return nil
}

// ExpireSessions ends every portal session of a company admin
func (s *CompanyAdmin) ExpireSessions(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	userID *uuid.UUID,
) (err error) {
	ae := newCompanyAdminEvent("CompanyAdmin.ExpireSessions", session, companyID, userID)
	defer s.auditDone(ae, &err)
	if err := s.authorize(session, ae); err != nil {
		return err
	}
	if _, err := s.target(ctx, companyID, userID); err != nil {
		return err
	}
	if err := s.expireSessions(ctx, ae, userID); err != nil {
		return err
	}
	s.AuditLogAuthorized(ae)
	return nil
}

// ListSessions lists the live portal sessions of a company admin, paged. A
// user of another company is gorm.ErrRecordNotFound.
func (s *CompanyAdmin) ListSessions(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	userID *uuid.UUID,
	queryArgs *vo.QueryArgs,
) (_ *model.Result[model.PortalUserSession], err error) {
	ae := newCompanyAdminEvent("CompanyAdmin.ListSessions", session, companyID, userID)
	defer s.auditDone(ae, &err)
	if err := s.authorize(session, ae); err != nil {
		return nil, err
	}
	if _, err := s.target(ctx, companyID, userID); err != nil {
		return nil, err
	}
	out, err := s.PortalHooks.ListUserSessions(ctx, userID, queryArgs)
	if err != nil {
		s.Logger.Errorw("failed to list portal sessions", "error", err)
		return nil, errs.Wrap(err)
	}
	ae.Details["rows"] = len(out.Rows)
	s.AuditLogAuthorized(ae)
	return out, nil
}

// UnlinkSSO clears the SSO link of a company admin, the next SSO login links
// again by verified email, and ends the portal sessions
func (s *CompanyAdmin) UnlinkSSO(
	ctx context.Context,
	session *model.Session,
	companyID *uuid.UUID,
	userID *uuid.UUID,
) (err error) {
	ae := newCompanyAdminEvent("CompanyAdmin.UnlinkSSO", session, companyID, userID)
	defer s.auditDone(ae, &err)
	if err := s.authorize(session, ae); err != nil {
		return err
	}
	if _, err := s.target(ctx, companyID, userID); err != nil {
		return err
	}
	if err := s.UserRepository.UpdateUserToNoSSO(ctx, userID); err != nil {
		s.Logger.Errorw("failed to unlink company admin SSO", "error", err)
		return errs.Wrap(err)
	}
	if err := s.expireSessions(ctx, ae, userID); err != nil {
		return err
	}
	s.AuditLogAuthorized(ae)
	return nil
}
