package service

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"strings"
	"time"

	"github.com/go-errors/errors"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/password"
	"github.com/phishingclub/phishingclub/random"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/validate"
	"github.com/phishingclub/phishingclub/vo"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"gorm.io/gorm"
)

// TOTPValues is TOTP related values
type TOTPValues struct {
	Secret       string
	URL          string
	RecoveryCode string
}

// User is a service for User
type User struct {
	Common
	UserRepository    *repository.User
	RoleRepository    *repository.Role
	CompanyRepository *repository.Company
	PasswordVerifier  *password.Argon2Verifier
	PasswordHasher    *password.Argon2Hasher
	TOTPReplayCache   *TOTPReplayCache
	// SessionRepository ends the other sessions of a user whose password
	// changed
	SessionRepository *repository.Session
	// PasskeyService holds the passkeys of the user
	PasskeyService *Passkey
}

// Create creates a new user
func (u *User) Create(
	ctx context.Context,
	session *model.Session,
	newUser *model.UserUpsertRequest,
) (_ *uuid.UUID, err error) {
	ae := NewAuditEvent("User.Create", session)
	defer u.auditDone(ae, &err)
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		u.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		u.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	// check if the username is already taken
	_, err = u.UserRepository.GetByUsername(
		ctx,
		&newUser.Username,
		&repository.UserOption{},
	)
	// if there is not record not found error, then thw username is already user
	if err == nil {
		u.Logger.Debugw("username is already taken", "username", newUser.Username.String())
		return nil, validate.WrapErrorWithField(errors.New("not unique"), "username")
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		u.Logger.Errorw("failed to create user - failed to get user by username", "error", err)
		return nil, errs.Wrap(err)
	}
	// check if the email is already taken
	_, err = u.UserRepository.GetByEmail(
		ctx,
		&newUser.Email,
		&repository.UserOption{},
	)
	if err == nil {
		u.Logger.Debugw("email is already taken", "email", newUser.Email.String())

		return nil, validate.WrapErrorWithField(errors.New("not unique"), "email")
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		u.Logger.Errorw("failed to create user - failed to get user by email", "error", err)
		return nil, errs.Wrap(err)
	}
	adminRole, err := u.RoleRepository.GetByName(
		ctx,
		data.RoleSuperAdministrator,
	)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	// create
	user := model.User{
		Username: nullable.NewNullableWithValue(newUser.Username),
		Email:    nullable.NewNullableWithValue(newUser.Email),
		Name:     nullable.NewNullableWithValue(newUser.Fullname),
		RoleID:   nullable.NewNullableWithValue(adminRole.ID),
		Role:     adminRole,
	}
	passwdHash, err := u.PasswordHasher.Hash(newUser.Password.String())
	if isHashBusy(err) {
		return nil, password.ErrBusy
	}
	if err != nil {
		u.Logger.Errorw("failed to create user - failed to hash password", "error", err)
		return nil, errs.Wrap(err)
	}
	// validate
	if err := user.Validate(); err != nil {
		u.Logger.Debugw("failed to create user - failed to validate user", "error", err)
		return nil, errs.Wrap(err)
	}
	// save the user
	id, err := u.UserRepository.Insert(
		ctx,
		&user,
		passwdHash,
		"",
	)
	if err != nil {
		u.Logger.Errorw("failed to create user - failed to save user", "error", err)
		return nil, errs.Wrap(err)
	}
	ae.Details["id"] = id.String()
	u.AuditLogAuthorized(ae)

	return id, nil
}

// getOperatorUser loads a user of the administration server by id. A company
// admin is gorm.ErrRecordNotFound, so the operator user API never reads,
// changes or deletes one; company admins have their own service.
func (u *User) getOperatorUser(ctx context.Context, userID *uuid.UUID, options *repository.UserOption) (*model.User, error) {
	withRole := *options
	withRole.WithRole = true
	user, err := u.UserRepository.GetByID(ctx, userID, &withRole)
	if err != nil {
		return nil, err
	}
	if !model.IsAdminServerUser(user) {
		return nil, gorm.ErrRecordNotFound
	}
	return user, nil
}

// ssoBinding builds the value stored as the SSO link: the scope of the
// provider, a bar, then the subject. The scope holds no bar, the subject may.
func ssoBinding(scope, subject string) string {
	if subject == "" {
		return ""
	}
	return scope + "|" + subject
}

// splitSSOBinding splits a stored link at the first bar. A value without a
// bar has no scope.
func splitSSOBinding(v string) (scope, subject string) {
	scope, subject, found := strings.Cut(v, "|")
	if !found {
		return "", v
	}
	return scope, subject
}

// CreateFromSSO resolves an existing user for an SSO login.
// Users are never auto provisioned, an administrator must create the user
// first, so an unknown identity is rejected. Matching is done on the email
// reported by the identity provider, which in a managed directory is an admin
// controlled attribute the user cannot change to impersonate someone else.
// Email is also portable across providers, so switching SSO method does not
// lock accounts out.
func (u *User) CreateFromSSO(
	ctx context.Context,
	name string,
	email string,
	externalID string,
	ip string,
) (_ *uuid.UUID, err error) {
	ae := NewAuditEvent("User.SSOLogin", nil)
	defer u.auditDone(ae, &err)
	ae.IP = ip
	ae.Details["email"] = email
	emailVO, err := vo.NewEmail(email)
	if err != nil {
		u.Logger.Debugw("failed SSO login: invalid email", "error", err)
		// the value is not a valid email, so it is not logged
		delete(ae.Details, "email")
		ae.Details["reason"] = "invalidEmail"
		u.AuditLogNotAuthorized(ae)
		return nil, errs.Wrap(err)
	}
	existingUser, err := u.UserRepository.GetByEmail(
		ctx,
		emailVO,
		&repository.UserOption{WithRole: true},
	)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		u.Logger.Debugw("failed SSO login: DB error", "error", err)
		return nil, errs.Wrap(err)
	}
	// users are not auto provisioned, an admin must create the user first
	if existingUser == nil {
		u.Logger.Infow("rejected SSO login for unprovisioned user", "email", email)
		ae.Details["reason"] = "notProvisioned"
		u.AuditLogNotAuthorized(ae)
		return nil, errs.Wrap(errs.ErrSSOUserNotProvisioned)
	}
	// a company admin never logs in to the administration server. The answer
	// is the same as for an unknown user and its SSO link is left untouched
	if !model.IsAdminServerUser(existingUser) {
		u.Logger.Infow("rejected SSO login for a user without an administration role")
		ae.Details["reason"] = "notAdminRole"
		u.AuditLogNotAuthorized(ae)
		return nil, errs.Wrap(errs.ErrSSOUserNotProvisioned)
	}
	uid := existingUser.ID.MustGet()
	ae.UserID = uid.String()
	// the email only finds the user. The account is bound to the provider
	// subject: once linked, a login from the same provider scope must carry
	// the same subject, so a changed mail or UPN cannot take over the admin.
	// A different scope (another provider, tenant or issuer) or a value from
	// before scopes existed is linked again, so changing the SSO setup does
	// not lock an admin out.
	inScope, inSubject := splitSSOBinding(externalID)
	if inSubject == "" {
		ae.Details["reason"] = "noSubject"
		u.AuditLogNotAuthorized(ae)
		return nil, errs.Wrap(errs.ErrSSOUserNotProvisioned)
	}
	if stored, err := existingUser.SSOID.Get(); err == nil && stored != "" {
		storedScope, storedSubject := splitSSOBinding(stored)
		if storedScope == inScope && storedSubject != inSubject {
			u.Logger.Warnw("rejected SSO login, the subject differs from the linked one")
			ae.Details["reason"] = "subjectMismatch"
			u.AuditLogNotAuthorized(ae)
			return nil, errs.Wrap(errs.ErrSSOUserNotProvisioned)
		}
	}
	// the password is left intact, whether password login is allowed is
	// governed by the exclusive SSO mode, not by destroying the password here
	if err := u.UserRepository.SetSSOID(ctx, &uid, externalID); err != nil {
		u.Logger.Errorw("failed to set SSO id on user", "error", err)
		return nil, errs.Wrap(err)
	}
	u.AuditLogAuthorized(ae)
	return &uid, nil
}

// GetMaskedAPIKey gets a masked API user key
func (u *User) GetMaskedAPIKey(
	ctx context.Context,
	session *model.Session,
	userID *uuid.UUID,
) (string, error) {
	ae := NewAuditEvent("User.GetMaskedAPIKey", session)
	ae.Details["userId"] = userID.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		u.LogAuthError(err)
		return "", errs.Wrap(err)
	}
	if !isAuthorized {
		u.AuditLogNotAuthorized(ae)
		return "", errs.ErrAuthorizationFailed
	}
	// get api key
	apiKey, err := u.UserRepository.GetAPIKey(ctx, userID)
	if err != nil {
		u.Logger.Errorw("failed to get api key", "error", err)
		return "", errs.Wrap(err)
	}
	masked := ""
	if len(apiKey) > 4 {
		masked = apiKey[0:4] + strings.Repeat("*", 28)
	}
	// no audit on read

	return masked, nil
}

// GetAllAPIKeys gets all api keys as SHA256
// THIS METHOD DOES NOT HAVE AUTH, USE WITH DISCRETION
func (s *User) GetAllAPIKeysSHA256(
	ctx context.Context,
) ([]*model.APIUser, error) {
	apiUsers := []*model.APIUser{}
	// get api key
	apiKeyAndIDMap, err := s.UserRepository.GetAllAPIKeys(ctx)
	for apiKey, userID := range apiKeyAndIDMap {
		hash := sha256.Sum256([]byte(apiKey))
		apiUsers = append(
			apiUsers,
			&model.APIUser{
				ID:         userID,
				APIKeyHash: hash,
			},
		)
	}
	if err != nil {
		s.Logger.Errorw("failed to get all api keys", "error", err)
		return apiUsers, errs.Wrap(err)
	}
	return apiUsers, nil
}

// UpsertAPIKey creates/updates a user API key
func (s *User) UpsertAPIKey(
	ctx context.Context,
	session *model.Session,
	userID *uuid.UUID,
) (_ string, err error) {
	ae := NewAuditEvent("User.UpsertAPIKey", session)
	defer s.auditDone(ae, &err)
	ae.Details["userId"] = userID.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		s.LogAuthError(err)
		return "", errs.Wrap(err)
	}
	if !isAuthorized {
		s.AuditLogNotAuthorized(ae)
		return "", errs.ErrAuthorizationFailed
	}
	key, err := random.GenerateRandomURLBase64Encoded(64)
	if err != nil {
		s.Logger.Errorw("failed to create api key - bad crypto", "error", err)
		return "", errs.Wrap(err)
	}
	// upsert api key
	err = s.UserRepository.UpsertAPIKey(
		ctx,
		userID,
		key,
	)
	if err != nil {
		s.Logger.Errorw("failed set api key", "error", err)
		return "", errs.Wrap(err)
	}
	s.AuditLogAuthorized(ae)

	return key, nil
}

// RemoveAPIKey removes a users api key
func (u *User) RemoveAPIKey(
	ctx context.Context,
	session *model.Session,
	userID *uuid.UUID,
) (err error) {
	ae := NewAuditEvent("User.RemoveAPIKey", session)
	defer u.auditDone(ae, &err)
	ae.Details["userId"] = userID.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		u.LogAuthError(err)
		return err
	}
	if !isAuthorized {
		u.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	err = u.UserRepository.RemoveAPIKey(ctx, userID)
	if err != nil {
		u.Logger.Errorw("failed to remove api key", "error", err)
		return err
	}
	u.AuditLogAuthorized(ae)

	return nil
}

// UpdateByID updates a user by ID
// values to update are email, username and fullname
func (u *User) Update(
	ctx context.Context,
	session *model.Session,
	userID *uuid.UUID,
	incoming *model.User,
) (err error) {
	ae := NewAuditEvent("User.Update", session)
	defer u.auditDone(ae, &err)
	ae.Details["id"] = userID.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		u.LogAuthError(err)
		return err
	}
	if !isAuthorized {
		u.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	// get user to be updated
	current, err := u.getOperatorUser(ctx, userID, &repository.UserOption{})
	if err != nil {
		u.Logger.Errorw("failed to update user - failed to get user by id", "error", err)
		return err
	}
	// check if the username is already taken
	if username, err := incoming.Username.Get(); err == nil {
		_, err = u.UserRepository.GetByUsername(
			ctx,
			&username,
			&repository.UserOption{},
		)
		if err == nil && current.Username.MustGet().String() != username.String() {
			u.Logger.Debugw("username is already taken", "username", username.String())
			return validate.WrapErrorWithField(errors.New("not unique"), "username")
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			u.Logger.Errorw("failed to update user - failed to get user by username", "error", err)
			return err
		}
	}
	// check if the is already taken
	if email, err := incoming.Email.Get(); err == nil {
		// check if the email is already taken
		_, err = u.UserRepository.GetByEmail(
			ctx,
			&email,
			&repository.UserOption{},
		)
		if err == nil && current.Email.MustGet().String() != incoming.Email.MustGet().String() {
			u.Logger.Debugw("email is already taken", "email", email.String())
			return validate.WrapErrorWithField(errors.New("not unique"), "email")
		}

		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			u.Logger.Errorw("failed to update user - failed to get user by email", "error", err)
			return err
		}
	}
	if v, err := incoming.Email.Get(); err == nil {
		current.Email.Set(v)
	}
	if v, err := incoming.Username.Get(); err == nil {
		current.Username.Set(v)
	}
	if v, err := incoming.Name.Get(); err == nil {
		current.Name.Set(v)
	}
	// validate
	if err := current.Validate(); err != nil {
		u.Logger.Debugw("failed to update user - failed to validate user", "error", err)
		return err
	}
	// update the user
	err = u.UserRepository.UpdateByID(
		ctx,
		userID,
		current,
	)
	if err != nil {
		u.Logger.Errorw("failed to update user - failed to update user", "error", err)
		return err
	}
	u.AuditLogAuthorized(ae)

	return nil
}

// GetAll gets all users
func (u *User) GetAll(
	ctx context.Context,
	session *model.Session,
	options *repository.UserOption,
) (*model.Result[model.User], error) {
	result := model.NewEmptyResult[model.User]()
	ae := NewAuditEvent("User.GetAll", session)
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		u.LogAuthError(err)
		return result, errs.Wrap(err)
	}
	if !isAuthorized {
		u.AuditLogNotAuthorized(ae)
		return result, errs.ErrAuthorizationFailed
	}
	result, err = u.UserRepository.GetAll(ctx, options)
	if err != nil {
		u.Logger.Errorw("failed to get all users - failed to get all users", "error", err)
		return result, errs.Wrap(err)
	}
	// no audit on read
	return result, nil
}

// GetByID gets a user by ID
func (s *User) GetByID(
	ctx context.Context,
	session *model.Session,
	userID *uuid.UUID,
) (*model.User, error) {
	ae := NewAuditEvent("User.GetByID", session)
	ae.Details["id"] = userID.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		s.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		s.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	user, err := s.getOperatorUser(
		ctx,
		userID,
		&repository.UserOption{
			WithRole:    true,
			WithCompany: true,
		},
	)
	if err != nil {
		s.Logger.Debugw("failed to get user by id - failed to get user by id", "error", err)
		return nil, errs.Wrap(err)
	}
	// no audit on read

	return user, nil
}

// GetByIDWithoutAuth gets a user by ID without requiring auth
func (s *User) GetByIDWithoutAuth(
	ctx context.Context,
	userID *uuid.UUID,
) (*model.User, error) {
	user, err := s.UserRepository.GetByID(
		ctx,
		userID,
		&repository.UserOption{
			WithRole:    true,
			WithCompany: true,
		},
	)
	if err != nil {
		s.Logger.Errorw("failed to get user by id - failed to get user by id", "error", err)
		return nil, errs.Wrap(err)
	}
	// no audit on read

	return user, nil
}

// Delete deletes a user
func (u *User) Delete(
	ctx context.Context,
	session *model.Session,
	userID *uuid.UUID,
) (err error) {
	ae := NewAuditEvent("User.Delete", session)
	defer u.auditDone(ae, &err)
	ae.Details["id"] = userID.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		u.LogAuthError(err)
		return err
	}
	if !isAuthorized {
		u.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	if session.User.ID.MustGet().String() == userID.String() {
		u.Logger.Debugw("Attempted to delete own user", "userID", userID.String())
		return errs.NewValidationError(
			errors.New("Can not delete own user"),
		)
	}
	if _, err := u.getOperatorUser(ctx, userID, &repository.UserOption{}); err != nil {
		return errs.Wrap(err)
	}
	// delete the user
	err = u.UserRepository.DeleteByID(
		ctx,
		userID,
	)
	if err != nil {
		u.Logger.Errorw("failed to delete user - failed to delete user", "error", err)
		return err
	}
	u.AuditLogAuthorized(ae)

	return nil
}

// SetupTOTP sets up TOTP for a user
// returns secret, url and error
//
// When MFA is already enabled the current code from the authenticator app
// is needed, currentCode, else errs.ErrMFAEnabled: the setup turns MFA off
// until the new secret is verified, which the password alone must not do.
func (u *User) SetupTOTP(
	ctx context.Context,
	session *model.Session,
	password *vo.ReasonableLengthPassword,
	currentCode *vo.String64,
) (_ *TOTPValues, err error) {
	ae := NewAuditEvent("User.SetupTOTP", session)
	defer u.auditDone(ae, &err)
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		u.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		u.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	// check if the user is loaded in the session
	user := session.User
	if user == nil {
		u.Logger.Error("user is not loaded in session")
		return nil, errors.New("user is not loaded in session")
	}
	// check password, read by the id of the session user
	userID := user.ID.MustGet()
	passwordHash, err := u.UserRepository.GetPasswordHashByID(ctx, &userID)
	if err != nil {
		return nil, errs.ErrAuthenticationFailed
	}
	hasValidPassword, err := u.PasswordVerifier.Verify(password.String(), passwordHash)
	if isHashBusy(err) {
		return nil, err
	}
	if err != nil || !hasValidPassword {
		return nil, errs.ErrAuthenticationFailed
	}
	// an enabled MFA is replaced only with a valid current code
	enabled, err := u.UserRepository.IsTOTPEnabled(ctx, &userID)
	if err != nil {
		u.Logger.Errorw("failed to setup TOTP - failed to read MFA state", "error", err)
		return nil, errs.Wrap(err)
	}
	if enabled {
		if currentCode == nil || currentCode.String() == "" {
			ae.Details["reason"] = "mfaEnabled"
			u.AuditLogNotAuthorized(ae)
			return nil, errs.ErrMFAEnabled
		}
		if err := u.CheckTOTP(ctx, &userID, currentCode); err != nil {
			if errors.Is(err, errs.ErrUserWrongTOTP) {
				ae.Details["reason"] = "wrongCode"
				u.AuditLogNotAuthorized(ae)
			}
			if errors.Is(err, errs.ErrUserMFATooManyAttempts) {
				ae.Details["reason"] = "tooManyAttempts"
				u.AuditLogNotAuthorized(ae)
			}
			return nil, err
		}
	}
	// generate OTP
	email := user.Email.MustGet()
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      "Phishing Club",
		AccountName: email.String(),
		Algorithm:   otp.AlgorithmSHA1,
	})
	if err != nil {
		u.Logger.Errorw("failed to setup TOTP - failed to generate key", "error", err)
		return nil, errs.Wrap(err)
	}
	rc, err := random.GenerateRandomURLBase64Encoded(24)
	if err != nil {
		u.Logger.Errorw("failed to setup TOTP - failed to generate recovery code", "error", err)
		return nil, errs.Wrap(err)
	}
	// update user. Without a checked current code only a user whose MFA is
	// still off is written, an enable that came after the check is kept
	err = u.UserRepository.SetupTOTP(
		ctx,
		&userID,
		key.Secret(),
		rc,
		key.URL(),
		enabled,
	)
	if errors.Is(err, errs.ErrMFAEnabled) {
		ae.Details["reason"] = "mfaEnabled"
		u.AuditLogNotAuthorized(ae)
		return nil, err
	}
	if err != nil {
		u.Logger.Errorw("failed to setup TOTP - failed to update user", "error", err)
		return nil, errs.Wrap(err)
	}
	u.AuditLogAuthorized(ae)

	// audit log
	return &TOTPValues{
		Secret:       key.Secret(),
		URL:          key.URL(),
		RecoveryCode: rc,
	}, nil
}

// SetupCheckTOTP verifies a TOTP setup
func (u *User) SetupCheckTOTP(
	ctx context.Context,
	session *model.Session,
	token *vo.String64,
) (err error) {
	ae := NewAuditEvent("User.SetupCheckTOTP", session)
	defer u.auditDone(ae, &err)
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		u.LogAuthError(err)
		return err
	}
	if !isAuthorized {
		u.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	// get user from session
	user := session.User
	if user == nil {
		u.Logger.Error("user is not loaded in session")
		return errors.New("user is not loaded in session")
	}
	// check if the token is valid
	// get the secret
	userID := user.ID.MustGet()
	secret, _, err := u.UserRepository.GetTOTP(
		ctx,
		&userID,
	)
	if err != nil {
		u.Logger.Errorw("failed to verify TOTP - failed to get TOTP", "error", err)
		return err
	}
	// verify the token
	u.Logger.Debug("verifying TOTP")
	valid := totp.Validate(token.String(), secret)
	if !valid {
		u.Logger.Debug("failed to verify TOTP - invalid token")
		return errs.ErrUserWrongTOTP
	}
	if !u.TOTPReplayCache.tryUse(userID.String(), token.String()) {
		u.Logger.Debug("failed to verify TOTP - token already used")
		return errs.ErrUserWrongTOTP
	}
	u.Logger.Debugw("Enabling MFA TOTP for user", "userID", userID)
	// enable TOTP
	err = u.UserRepository.EnableTOTP(
		ctx,
		&userID,
	)
	if err != nil {
		u.Logger.Errorw("failed to verify TOTP - failed to enable TOTP", "error", err)
		return err
	}
	u.AuditLogAuthorized(ae)

	return nil
}

// IsTOTPEnabled checks if TOTP is enabled
func (u *User) IsTOTPEnabled(
	ctx context.Context,
	session *model.Session,
) (bool, error) {
	ae := NewAuditEvent("User.IsTOTPEnabled", session)
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		u.LogAuthError(err)
		return false, errs.Wrap(err)
	}
	if !isAuthorized {
		u.AuditLogNotAuthorized(ae)
		return false, errs.ErrAuthorizationFailed
	}
	// get user from session
	user := session.User
	if user == nil {
		u.Logger.Error("user is not loaded in session")
		return false, errors.New("user is not loaded in session")
	}
	// check if TOTP is enabled
	userID := user.ID.MustGet()
	enabled, err := u.UserRepository.IsTOTPEnabled(
		ctx,
		&userID,
	)
	if err != nil {
		u.Logger.Errorw("failed to check if TOTP is enabled", "error", err)
		return false, errs.Wrap(err)
	}
	// no audit on read

	return enabled, nil
}

// IsTOTPEnabledByUserID checks if TOTP is enabled by user ID
// this method had no auth check, use with consideration
func (u *User) IsTOTPEnabledByUserID(
	ctx context.Context,
	userID *uuid.UUID,
) (bool, error) {
	// check if TOTP is enabled
	enabled, err := u.UserRepository.IsTOTPEnabled(
		ctx,
		userID,
	)
	if err != nil {
		u.Logger.Errorw("failed to check if TOTP is enabled", "error", err)
		return false, errs.Wrap(err)
	}
	return enabled, nil
}

// DisableTOTP disables TOTP
// without checking if the user privilige, use with consideration
// session may be nil when called during a pre session flow such as
// login with a recovery code
func (u *User) DisableTOTP(
	ctx context.Context,
	session *model.Session,
	userID *uuid.UUID,
	ip string,
) (err error) {
	ae := NewAuditEvent("User.DisableTOTP", session)
	defer u.auditDone(ae, &err)
	ae.Details["userId"] = userID.String()
	if session == nil {
		// a recovery code was used at login, there is no session yet
		ae.UserID = userID.String()
		ae.IP = ip
		ae.Details["reason"] = "recoveryCodeUsed"
	}
	err = u.UserRepository.RemoveTOTP(
		ctx,
		userID,
	)
	if err != nil {
		u.Logger.Errorw("failed to disable TOTP", "error", err)
		return err
	}
	u.AuditLogAuthorized(ae)
	return nil
}

// DisableTOTPWithRecoveryCode turns off TOTP at login with a recovery code
// that CheckLoginMFARecoveryCode accepted. The code is used up in one
// conditional write, so when two logins send the same code only one turns
// MFA off and goes on; the other gets errs.ErrUserWrongRecoveryCode, as does
// a login whose code changed since the check.
func (u *User) DisableTOTPWithRecoveryCode(
	ctx context.Context,
	userID *uuid.UUID,
	recoveryCode *vo.String64,
	ip string,
) (err error) {
	ae := NewAuditEvent("User.DisableTOTP", nil)
	defer u.auditDone(ae, &err)
	ae.Details["userId"] = userID.String()
	// a recovery code was used at login, there is no session yet
	ae.UserID = userID.String()
	ae.IP = ip
	ae.Details["reason"] = "recoveryCodeUsed"
	removed, err := u.UserRepository.RemoveTOTPWithRecoveryCode(ctx, userID, recoveryCode.String())
	if err != nil {
		u.Logger.Errorw("failed to disable TOTP", "error", err)
		return err
	}
	if !removed {
		ae.Details["reason"] = "recoveryCodeTaken"
		u.AuditLogNotAuthorized(ae)
		return errs.ErrUserWrongRecoveryCode
	}
	// the recovery code is for a user who lost every second factor, so the
	// passkeys go too, else the next login asks for one again
	passkeys, err := u.PasskeyService.RemoveAll(ctx, *userID)
	if err != nil {
		u.Logger.Errorw("failed to remove passkeys after a recovery code", "error", err)
		return err
	}
	ae.Details["passkeysRemoved"] = passkeys
	u.AuditLogAuthorized(ae)
	return nil
}

// CheckTOTPToDisable checks the code a user gives to turn off their own MFA.
// A wrong code is audited as a denied User.DisableTOTP.
func (u *User) CheckTOTPToDisable(
	ctx context.Context,
	session *model.Session,
	userID *uuid.UUID,
	token *vo.String64,
) error {
	err := u.CheckTOTP(ctx, userID, token)
	if errors.Is(err, errs.ErrUserWrongTOTP) || errors.Is(err, errs.ErrUserMFATooManyAttempts) {
		ae := NewAuditEvent("User.DisableTOTP", session)
		ae.Details["userId"] = userID.String()
		ae.Details["reason"] = "wrongCode"
		if errors.Is(err, errs.ErrUserMFATooManyAttempts) {
			ae.Details["reason"] = "tooManyAttempts"
		}
		u.AuditLogNotAuthorized(ae)
	}
	return err
}

// CheckTOTP verifies a TOTP token against the TOTP of a user who has TOTP
// enabled. A user without enabled TOTP never passes, also when a setup left a
// secret behind: the second factor of such a user is a passkey.
func (u *User) CheckTOTP(
	ctx context.Context,
	userID *uuid.UUID,
	token *vo.String64,
) error {
	return u.checkTOTP(ctx, userID, token, true)
}

// CheckPendingTOTP verifies a TOTP token against the secret of a setup that
// is not finished yet. A user who has TOTP enabled never passes.
func (u *User) CheckPendingTOTP(
	ctx context.Context,
	userID *uuid.UUID,
	token *vo.String64,
) error {
	return u.checkTOTP(ctx, userID, token, false)
}

func (u *User) checkTOTP(
	ctx context.Context,
	userID *uuid.UUID,
	token *vo.String64,
	enabled bool,
) error {
	giveBack, ok := takeMFAAttempt(userID.String())
	if !ok {
		u.Logger.Debug("failed to verify TOTP - too many wrong codes")
		return errs.ErrUserMFATooManyAttempts
	}
	// get the secret
	secret, isEnabled, err := u.UserRepository.GetTOTPState(
		ctx,
		userID,
	)
	if err != nil {
		giveBack()
		u.Logger.Errorw("failed to verify TOTP - failed to get TOTP", "error", err)
		return err
	}
	// an empty secret gives codes anyone can work out, so it never passes
	if isEnabled != enabled || secret == "" {
		u.Logger.Debug("failed to verify TOTP - no TOTP of this kind")
		return errs.ErrUserWrongTOTP
	}
	// verify the token, then use it up: of two requests with the same valid
	// token only one passes
	valid := totp.Validate(token.String(), secret)
	if !valid {
		u.Logger.Debug("failed to verify TOTP - invalid token")
		return errs.ErrUserWrongTOTP
	}
	// the code was right, so it was not a guess, also when it was used before
	giveBack()
	if !u.TOTPReplayCache.tryUse(userID.String(), token.String()) {
		u.Logger.Debug("failed to verify TOTP - token already used")
		return errs.ErrUserWrongTOTP
	}
	return nil
}

// isHashBusy reports a hash or verify that was not done because every hash
// slot was taken
func isHashBusy(err error) bool {
	return errors.Is(err, password.ErrBusy)
}

// AuthenticateUsernameWithPassword tests a username and password is correct
func (u *User) AuthenticateUsernameWithPassword(
	ctx context.Context,
	username string,
	passwd string,
	ip string,
) (_ *model.User, err error) {
	// this event covers the password step only. A completed login, after MFA,
	// is the User.Login event written when the session is created
	ae := NewAuditEvent("User.LoginPassword", nil)
	defer u.auditDone(ae, &err)
	ae.IP = ip
	// check the entities are valid before doing anything
	usernameEntity, err := vo.NewUsername(username)
	if err != nil {
		u.Logger.Debugw("failed to authenticate - invalid username", "error", err)
		// an invalid username is not logged, it can be any length and content
		ae.Details["reason"] = "invalidUsername"
		u.AuditLogNotAuthorized(ae)
		return nil, errs.Wrap(err)
	}
	ae.Details["username"] = usernameEntity.String()
	passwordEntity, err := vo.NewReasonableLengthPassword(passwd)
	if err != nil {
		u.Logger.Debugw("failed to authenticate - invalid password", "error", err)
		ae.Details["reason"] = "invalidPassword"
		u.AuditLogNotAuthorized(ae)
		return nil, errs.Wrap(err)
	}
	// retrieve only the password hash to minimize the timing attack window compared to
	// pulling the user with all relations
	passwordHash, err := u.UserRepository.GetPasswordHashByUsername(
		ctx,
		usernameEntity,
	)
	errIsRecordNotFound := errors.Is(err, gorm.ErrRecordNotFound)
	if err != nil && !errIsRecordNotFound {
		u.Logger.Errorw("failed to authenticate - failed to get password hash", "error", err)
		return nil, errs.Wrap(err)
	}
	// if user not found - we compare with a fake fakePass hash to mitigate risk of timing attacks
	// or if the user is a SSO user
	if errIsRecordNotFound || len(passwordHash) == 0 {
		_, err = u.PasswordVerifier.Verify(passwd, password.DummyHash)
		// busy gives the same answer as for a known user, so a busy server
		// does not tell which usernames exist
		if isHashBusy(err) {
			return nil, password.ErrBusy
		}
		if err != nil {
			u.Logger.Debugw("failed to verify dummy hash", "error", err)
		}
		if errIsRecordNotFound {
			ae.Details["reason"] = "unknownUser"
		} else {
			ae.Details["reason"] = "noPassword"
		}
		u.AuditLogNotAuthorized(ae)
		return nil, gorm.ErrRecordNotFound
	}
	// veriy the hash in a constant time manner
	verified, err := u.PasswordVerifier.Verify(passwordEntity.String(), passwordHash)
	if isHashBusy(err) {
		return nil, password.ErrBusy
	}
	if err != nil {
		u.Logger.Errorw("failed to verify password hash", "error", err)
		return nil, errs.Wrap(err)
	}
	// if the password is not verifed, log it and return the error
	if !verified {
		ae.Details["reason"] = "wrongPassword"
		u.AuditLogNotAuthorized(ae)
		return nil, errs.ErrUserWrongPasword
	}
	// on successful login, retrieve the user with relations and send it back
	user, err := u.UserRepository.GetByUsername(
		ctx,
		usernameEntity,
		&repository.UserOption{
			WithRole:    true,
			WithCompany: true,
		},
	)
	if err != nil {
		u.Logger.Errorw("failed to get user by username after verifying login", "error", err)
		return nil, errs.Wrap(err)
	}
	if id, err := user.ID.Get(); err == nil {
		ae.UserID = id.String()
	}
	// only administrators log in here. A company admin gets the same answer
	// as a wrong password, after the same password check
	if !model.IsAdminServerUser(user) {
		ae.Details["reason"] = "notAdminRole"
		u.AuditLogNotAuthorized(ae)
		return nil, errs.ErrUserWrongPasword
	}
	u.AuditLogAuthorized(ae)

	return user, nil
}

// ChangePassword changes a user's password
func (u *User) ChangePassword(
	ctx context.Context,
	session *model.Session,
	currentPassword *vo.ReasonableLengthPassword,
	newPassword *vo.ReasonableLengthPassword,
) (err error) {
	ae := NewAuditEvent("User.ChangePassword", session)
	defer u.auditDone(ae, &err)
	// check if the current password is correct
	user := session.User
	if user == nil {
		u.Logger.Error("user is not loaded in session")
		return errors.New("user is not loaded in session")
	}
	username := user.Username.MustGet()
	userID := user.ID.MustGet()
	ae.Details["id"] = userID.String()
	ae.Details["username"] = username.String()
	// read and written by the id of the session user, a rename at the same
	// time can not make the change land on another user or on none
	passwordHash, err := u.UserRepository.GetPasswordHashByID(
		ctx,
		&userID,
	)
	if err != nil {
		u.Logger.Errorw("failed to change password - failed to get password hash", "error", err)
		return err
	}
	verified, err := u.PasswordVerifier.Verify(currentPassword.String(), passwordHash)
	if isHashBusy(err) {
		return password.ErrBusy
	}
	if err != nil {
		u.Logger.Errorw("failed to change password - failed to verify hash", "error", err)
		return err
	}
	if !verified {
		u.AuditLogNotAuthorized(ae)
		return errs.ErrUserWrongPasword
	}
	// change the password
	passwordHash, err = u.PasswordHasher.Hash(newPassword.String())
	if isHashBusy(err) {
		return password.ErrBusy
	}
	if err != nil {
		u.Logger.Errorw("failed to change password - failed to hash new password", "error", err)
		return err
	}
	changed, err := u.UserRepository.ChangePasswordHashByID(
		ctx,
		&userID,
		passwordHash,
	)
	if err != nil {
		u.Logger.Errorw("failed to change password - failed to update password hash", "error", err)
		return err
	}
	if !changed {
		// the user was deleted while the new hash was made
		return errs.Wrap(gorm.ErrRecordNotFound)
	}
	// every other session of the user ends, so a session taken with the old
	// password does not stay. The session of this request is kept here, the
	// controller ends it after the change.
	if u.SessionRepository != nil {
		expired, err := u.SessionRepository.ExpireAllByUserID(ctx, &userID, session.ID)
		if err != nil {
			u.Logger.Errorw("failed to change password - failed to end the other sessions", "error", err)
			return err
		}
		ae.Details["expiredSessions"] = expired
	}
	u.AuditLogAuthorized(ae)

	return nil
}

// ChangeFullname changes a users fullname
func (u *User) ChangeFullname(
	ctx context.Context,
	session *model.Session,
	userID *uuid.UUID,
	newFullname *vo.UserFullname,
) (_ *vo.UserFullname, err error) {
	ae := NewAuditEvent("User.ChangeFullname", session)
	defer u.auditDone(ae, &err)
	ae.Details["id"] = userID.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		u.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		u.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	// change full name
	_, err = u.getOperatorUser(ctx, userID, &repository.UserOption{})
	if err != nil {
		u.Logger.Debugw("failed to change fullname - user not found", "error", err)
		return nil, errs.Wrap(err)
	}
	err = u.UserRepository.UpdateFullNameByID(
		ctx,
		userID,
		newFullname,
	)
	if err != nil {
		u.Logger.Errorw("failed to change fullname - failed to update fullname", "error", err)
		return nil, errs.Wrap(err)
	}
	u.AuditLogAuthorized(ae)

	return newFullname, nil
}

// ChangeEmailAsAdministrator changes a user's email
// changes a users email without validating their email
func (u *User) ChangeEmailAsAdministrator(
	ctx context.Context,
	session *model.Session,
	userID *uuid.UUID,
	newEmail *vo.Email,
) (_ *vo.Email, err error) {
	ae := NewAuditEvent("User.ChangeEmailAsAdministrator", session)
	defer u.auditDone(ae, &err)
	ae.Details["id"] = userID.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		u.LogAuthError(err)
		return nil, errs.Wrap(err)
	}
	if !isAuthorized {
		u.AuditLogNotAuthorized(ae)
		return nil, errs.ErrAuthorizationFailed
	}
	current, err := u.getOperatorUser(ctx, userID, &repository.UserOption{})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		u.Logger.Debug("failed to change email - user not found")
		return nil, errs.Wrap(err)
	}
	if err != nil {
		u.Logger.Debugw("failed to change email - failed to get user by id", "error", err)
		return nil, errs.Wrap(err)
	}
	// update
	current.Email.Set(*newEmail)
	err = u.UserRepository.UpdateByID(
		ctx,
		userID,
		current,
	)
	if err != nil {
		u.Logger.Errorw("failed to change email - failed to update email", "error", err)
		return nil, errs.Wrap(err)
	}
	u.AuditLogAuthorized(ae)

	return newEmail, nil
}

// ChangeUsername changes a user's username
func (u *User) ChangeUsername(
	ctx context.Context,
	session *model.Session,
	userID *uuid.UUID,
	newUsername *vo.Username,
) (err error) {
	ae := NewAuditEvent("User.ChangeUsername", session)
	defer u.auditDone(ae, &err)
	ae.Details["id"] = userID.String()
	// check permissions
	isAuthorized, err := IsAuthorized(session, data.PERMISSION_ALLOW_GLOBAL)
	if err != nil && !errors.Is(err, errs.ErrAuthorizationFailed) {
		u.LogAuthError(err)
		return err
	}
	if !isAuthorized {
		u.AuditLogNotAuthorized(ae)
		return errs.ErrAuthorizationFailed
	}
	current, err := u.getOperatorUser(ctx, userID, &repository.UserOption{})
	if err != nil {
		u.Logger.Debugw("failed to change username - failed to get user by id", "error", err)
		return err
	}
	current.Username.Set(*newUsername)
	err = u.UserRepository.UpdateByID(
		ctx,
		userID,
		current,
	)
	if err != nil {
		u.Logger.Errorw("failed to change username - failed to update username", "error", err)
		return err
	}
	u.AuditLogAuthorized(ae)

	return nil
}

// CheckLoginTOTP checks the TOTP given during login and audits the result.
func (u *User) CheckLoginTOTP(
	ctx context.Context,
	userID *uuid.UUID,
	token *vo.String64,
	ip string,
) error {
	err := u.CheckTOTP(ctx, userID, token)
	u.auditLoginMFA(userID, ip, "totp", err, errs.ErrUserWrongTOTP)
	return err
}

// CheckLoginMFARecoveryCode checks the recovery code given during login and
// audits the result.
func (u *User) CheckLoginMFARecoveryCode(
	ctx context.Context,
	userID *uuid.UUID,
	recoveryCode *vo.String64,
	ip string,
) (bool, error) {
	ok, err := u.CheckMFARecoveryCode(ctx, userID, recoveryCode)
	if err == nil && !ok {
		err = errs.ErrUserWrongRecoveryCode
	}
	u.auditLoginMFA(userID, ip, "recoveryCode", err, errs.ErrUserWrongRecoveryCode)
	return ok, err
}

// RejectLoginMFA audits an MFA step at login that was refused before any code
// was checked, such as both a TOTP and a recovery code, or a malformed code.
func (u *User) RejectLoginMFA(userID *uuid.UUID, ip string, reason string) {
	ae := NewAuditEvent("User.LoginMFA", nil)
	ae.UserID = userID.String()
	ae.IP = ip
	ae.Details["reason"] = reason
	u.AuditLogNotAuthorized(ae)
}

// auditLoginMFA writes the User.LoginMFA event. A wrong code is denied,
// any other error is a failed check.
func (u *User) auditLoginMFA(userID *uuid.UUID, ip string, method string, err error, wrongCode error) {
	ae := NewAuditEvent("User.LoginMFA", nil)
	ae.UserID = userID.String()
	ae.IP = ip
	ae.Details["method"] = method
	switch {
	case err == nil:
		u.AuditLogAuthorized(ae)
	case errors.Is(err, wrongCode):
		ae.Details["reason"] = "wrongCode"
		u.AuditLogNotAuthorized(ae)
	case errors.Is(err, errs.ErrUserMFATooManyAttempts):
		ae.Details["reason"] = "tooManyAttempts"
		u.AuditLogNotAuthorized(ae)
	default:
		u.AuditLogFailed(ae, err)
	}
}

// CheckMFARecoveryCode checks if a recovery code is valid
// returns true if the recovery code is valid
func (u *User) CheckMFARecoveryCode(
	ctx context.Context,
	userID *uuid.UUID,
	recoveryCode *vo.String64,
) (bool, error) {
	giveBack, ok := takeMFAAttempt(userID.String())
	if !ok {
		u.Logger.Debug("failed to check recovery code - too many wrong codes")
		return false, errs.ErrUserMFATooManyAttempts
	}
	dbRecoveryCode, err := u.UserRepository.GetMFARecoveryCode(
		ctx,
		userID,
	)
	if err != nil {
		giveBack()
		u.Logger.Errorw("failed to get recovery code", "error", err)
		return false, errs.Wrap(err)
	}
	if subtle.ConstantTimeCompare([]byte(recoveryCode.String()), []byte(dbRecoveryCode)) != 1 {
		u.Logger.Info("invalid recovery code")
		return false, errs.ErrUserWrongRecoveryCode
	}
	giveBack()
	return true, nil
}

// apiKeyFailedThrottle limits User.APIKeyFailed events to one per interval,
// anyone who can reach the admin server can send a wrong key
var apiKeyFailedThrottle = newAuditThrottle(time.Minute)

// AuditAPIKeyFailed writes a denied User.APIKeyFailed event for a request with
// an API key that matches no user. The key is never written.
func (u *User) AuditAPIKeyFailed(ip string) {
	write, suppressed, lastSuppressedIP := apiKeyFailedThrottle.allow("apiKey", ip)
	if !write {
		return
	}
	ae := NewAuditEvent("User.APIKeyFailed", nil)
	ae.IP = ip
	ae.Details["actor"] = "api"
	addThrottleDetails(ae, suppressed, lastSuppressedIP)
	u.AuditLogNotAuthorized(ae)
}
