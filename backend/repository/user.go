package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/utils"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var userAllowedColumns = assignTableToColumns(database.USER_TABLE, []string{
	"created_at",
	"updated_at",
	"name",
	"username",
	"email",
})

// UserOption is a user option
type UserOption struct {
	*vo.QueryArgs

	WithRole    bool
	WithCompany bool
}

// User is a repository for User
type User struct {
	DB *gorm.DB
}

// / with preloads the role and company to a user
func (r *User) with(options *UserOption, db *gorm.DB) *gorm.DB {
	if options.WithRole {
		db = db.Preload("Role")
	}
	if options.WithCompany {
		db = db.Preload("Company")
	}
	return db
}

// SetupTOTP adds TOTP to a user
// adds the url and secret, but does not enable TOTP. Unless replaceEnabled
// is set, only a user whose TOTP is not enabled is written: it returns
// errs.ErrMFAEnabled when no row changed, so a setup that raced an enable
// does not turn MFA off.
func (r *User) SetupTOTP(
	ctx context.Context,
	userID *uuid.UUID,
	secret string,
	recoveryCodes string,
	url string,
	replaceEnabled bool,
) error {
	row :=
		map[string]any{
			"totp_enabled":       false,
			"totp_secret":        secret,
			"totp_recovery_code": recoveryCodes,
			"totp_auth_url":      url,
		}
	AddUpdatedAt(row)
	q := r.DB.WithContext(ctx).
		Model(&database.User{}).
		Where("id = ?", userID.String())
	if !replaceEnabled {
		q = q.Where(clause.Eq{Column: clause.Column{Name: "totp_enabled"}, Value: false})
	}
	result := q.Updates(row)
	if result.Error != nil {
		return errs.Wrap(result.Error)
	}
	if result.RowsAffected == 0 {
		return errs.ErrMFAEnabled
	}
	return nil
}

// EnableTOTP enables TOTP for a user
func (r *User) EnableTOTP(
	ctx context.Context,
	userID *uuid.UUID,
) error {
	row := map[string]any{
		"totp_enabled": true,
	}
	AddUpdatedAt(row)
	result := r.DB.
		Model(&database.User{}).
		Where("id = ?", userID.String()).
		Updates(row)

	if result.Error != nil {
		return errs.Wrap(result.Error)
	}
	return nil
}

// RemoveTOTP removes TOTP from a user
func (r *User) RemoveTOTP(
	ctx context.Context,
	userID *uuid.UUID,
) error {
	row := map[string]any{
		"totp_enabled":       false,
		"totp_secret":        "",
		"totp_auth_url":      "",
		"totp_recovery_code": "",
	}
	AddUpdatedAt(row)
	result := r.DB.
		Model(&database.User{}).
		Where("id = ?", userID.String()).
		Updates(row)

	if result.Error != nil {
		return errs.Wrap(result.Error)
	}
	return nil
}

// RemoveTOTPWithRecoveryCode removes TOTP from a user only while TOTP is
// enabled and the stored recovery code is the given one, and reports whether
// it did. Of two logins with the same recovery code only one changes the row
// and gets true, also on postgres, which checks the WHERE again on the newest
// row after a lock wait. A code set up again meanwhile no longer matches.
func (r *User) RemoveTOTPWithRecoveryCode(
	ctx context.Context,
	userID *uuid.UUID,
	recoveryCode string,
) (bool, error) {
	if recoveryCode == "" {
		return false, nil
	}
	row := map[string]any{
		"totp_enabled":       false,
		"totp_secret":        "",
		"totp_auth_url":      "",
		"totp_recovery_code": "",
	}
	AddUpdatedAt(row)
	result := r.DB.WithContext(ctx).
		Model(&database.User{}).
		Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: userID.String()}).
		Where(clause.Eq{Column: clause.Column{Name: "totp_enabled"}, Value: true}).
		Where(clause.Eq{Column: clause.Column{Name: "totp_recovery_code"}, Value: recoveryCode}).
		Updates(row)
	if result.Error != nil {
		return false, errs.Wrap(result.Error)
	}
	return result.RowsAffected == 1, nil
}

// GetTOTP gets TOTP from a user
func (r *User) GetTOTP(
	ctx context.Context,
	userID *uuid.UUID,
) (string, string, error) {
	dbUser := &database.User{}
	result := r.DB.
		Select("totp_secret", "totp_auth_url").
		Where("id = ?", userID.String()).
		First(&dbUser)

	if result.Error != nil {
		return "", "", result.Error
	}
	return dbUser.TOTPSecret, dbUser.TOTPAuthURL, nil
}

// GetMFARecoveryCode gets the TOTP secret for a user
func (r *User) GetMFARecoveryCode(
	ctx context.Context,
	userID *uuid.UUID,
) (string, error) {
	dbUser := &database.User{}
	result := r.DB.
		Select("totp_recovery_code").
		Where("id = ?", userID.String()).
		First(&dbUser)

	if result.Error != nil {
		return "", result.Error
	}
	return dbUser.TOTPRecoveryCode, nil
}

// GetTOTPState gets the TOTP secret of a user and whether TOTP is enabled.
// A secret with TOTP not enabled is one from a setup that was not finished.
func (r *User) GetTOTPState(
	ctx context.Context,
	userID *uuid.UUID,
) (string, bool, error) {
	dbUser := &database.User{}
	result := r.DB.WithContext(ctx).
		Select("totp_secret", "totp_enabled").
		Where("id = ?", userID.String()).
		First(&dbUser)
	if result.Error != nil {
		return "", false, result.Error
	}
	return dbUser.TOTPSecret, dbUser.TOTPEnabled, nil
}

// ClearPendingTOTP removes the TOTP secret of a setup that was not finished.
// A user whose TOTP is enabled is not changed.
func (r *User) ClearPendingTOTP(
	ctx context.Context,
	userID *uuid.UUID,
) error {
	row := map[string]any{
		"totp_secret":        "",
		"totp_auth_url":      "",
		"totp_recovery_code": "",
	}
	AddUpdatedAt(row)
	result := r.DB.WithContext(ctx).
		Model(&database.User{}).
		Where("id = ?", userID.String()).
		Where(clause.Eq{Column: clause.Column{Name: "totp_enabled"}, Value: false}).
		Updates(row)
	if result.Error != nil {
		return errs.Wrap(result.Error)
	}
	return nil
}

// IsTOTPEnabled checks if TOTP is enabled for a user
func (r *User) IsTOTPEnabled(
	ctx context.Context,
	userID *uuid.UUID,
) (bool, error) {
	dbUser := &database.User{}
	result := r.DB.
		Select("totp_enabled").
		Where("id = ?", userID.String()).
		First(&dbUser)

	if result.Error != nil {
		return false, result.Error
	}
	return dbUser.TOTPEnabled, nil
}

// Insert creates a new user
func (r *User) Insert(
	ctx context.Context,
	user *model.User,
	passwordHash string,
	ssoID string,
) (*uuid.UUID, error) {
	id := uuid.New()
	row := user.ToDBMap()
	row["id"] = id
	AddTimestamps(row)
	row["password_hash"] = passwordHash
	row["sso_id"] = ssoID

	res := r.DB.
		Model(&database.User{}).
		Create(row)

	if res.Error != nil {
		return nil, res.Error
	}
	return &id, nil
}

// UpdateByID updates a user by id
func (r *User) UpdateByID(
	ctx context.Context,
	id *uuid.UUID,
	user *model.User,
) error {
	row := user.ToDBMap()
	AddUpdatedAt(row)
	res := r.DB.
		Model(&database.User{}).
		Where("id = ?", id.String()).
		Updates(row)

	if res.Error != nil {
		return res.Error
	}
	return nil
}

// UpsertAPIKey upserts api key
func (r *User) UpsertAPIKey(
	ctx context.Context,
	id *uuid.UUID,
	key string,
) error {
	row := map[string]any{}
	AddUpdatedAt(row)
	row["api_key"] = key
	res := r.DB.
		Model(&database.User{}).
		Where("id = ?", id.String()).
		Updates(row)

	if res.Error != nil {
		return res.Error
	}
	return nil
}

// RemoveAPIKey deletes a api key
func (r *User) RemoveAPIKey(
	ctx context.Context,
	id *uuid.UUID,
) error {
	row := map[string]any{}
	AddUpdatedAt(row)
	row["api_key"] = ""
	res := r.DB.
		Model(&database.User{}).
		Where("id = ?", id.String()).
		Updates(row)

	if res.Error != nil {
		return res.Error
	}
	return nil
}

// GetAPIKey gets the users api key
func (r *User) GetAPIKey(
	ctx context.Context,
	id *uuid.UUID,
) (string, error) {
	dbUser := &database.User{}
	result := r.DB.
		Select("api_key").
		Where("id = ?", id.String()).
		First(&dbUser)

	if result.Error != nil {
		return "", result.Error
	}
	return dbUser.APIKey, nil
}

// GetAllAPIKeys gets alll the users api keys
// return map[apiKey]userID
func (r *User) GetAllAPIKeys(
	ctx context.Context,
) (map[string]*uuid.UUID, error) {
	apiKeys := map[string]*uuid.UUID{}
	dbUsers := []database.User{}
	result := r.DB.
		Select("id, api_key").
		Find(&dbUsers)

	if result.Error != nil {
		return apiKeys, result.Error
	}
	for _, dbUser := range dbUsers {
		apiKeys[dbUser.APIKey] = dbUser.ID
	}
	return apiKeys, nil
}

// DeleteByID deletes a user by id
func (r *User) DeleteByID(
	ctx context.Context,
	id *uuid.UUID,
) error {
	// anonymize user
	// 	anon := uuid.New()
	newName := fmt.Sprintf(
		"deleted-%s",
		uuid.New().String(),
	)
	res := r.DB.
		Table(database.USER_TABLE).
		Where("id = ?", id.String()).
		Updates(map[string]any{
			"name":               newName,
			"username":           newName,
			"email":              fmt.Sprintf("%s@deleted.deleteduser", newName),
			"password_hash":      "",
			"totp_enabled":       false,
			"totp_secret":        nil,
			"totp_auth_url":      nil,
			"totp_recovery_code": nil,
			"sso_id":             "",
		})

	if res.Error != nil {
		return res.Error
	}

	res = r.DB.
		Where("id = ?", id.String()).
		Delete(&database.User{})

	if res.Error != nil {
		return res.Error
	}
	return r.deletePasskeys(ctx, r.DB, id)
}

// deletePasskeys removes every passkey of a user
func (r *User) deletePasskeys(ctx context.Context, db *gorm.DB, id *uuid.UUID) error {
	res := db.WithContext(ctx).
		Where(clause.Eq{Column: col(database.PASSKEY_TABLE, "user_id"), Value: id.String()}).
		Delete(&database.Passkey{})
	return errs.Wrap(res.Error)
}

// RemoveAllMFA removes the TOTP and every passkey of a user, so the user
// sets up a second factor again at the next login
func (r *User) RemoveAllMFA(ctx context.Context, id *uuid.UUID) error {
	return r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row := map[string]any{
			"totp_enabled":       false,
			"totp_secret":        "",
			"totp_auth_url":      "",
			"totp_recovery_code": "",
		}
		AddUpdatedAt(row)
		res := tx.Model(&database.User{}).
			Where(clause.Eq{Column: idCol(database.USER_TABLE), Value: id.String()}).
			Updates(row)
		if res.Error != nil {
			return errs.Wrap(res.Error)
		}
		return r.deletePasskeys(ctx, tx, id)
	})
}

// whereRoleIn keeps the users whose role has one of the names
func (r *User) whereRoleIn(db *gorm.DB, names ...string) *gorm.DB {
	roleIDs := r.DB.
		Model(&database.Role{}).
		Select("?", col(database.ROLE_TABLE, "id")).
		Where(clause.IN{Column: col(database.ROLE_TABLE, "name"), Values: toAnySlice(names)})
	return db.Where(clause.Expr{SQL: "? IN (?)", Vars: []any{col(database.USER_TABLE, "role_id"), roleIDs}})
}

func toAnySlice(names []string) []any {
	out := make([]any, 0, len(names))
	for _, n := range names {
		out = append(out, n)
	}
	return out
}

// GetAll gets the users of the administration server. Company admins are
// never in this list, they have their own methods below.
func (r *User) GetAll(
	ctx context.Context,
	options *UserOption,
) (*model.Result[model.User], error) {
	result := model.NewEmptyResult[model.User]()
	dbUsers := []database.User{}

	db, err := useQuery(
		r.whereRoleIn(r.DB.WithContext(ctx), data.RoleSuperAdministrator, data.RoleSystem),
		database.USER_TABLE,
		options.QueryArgs,
		userAllowedColumns...,
	)
	if err != nil {
		return result, errs.Wrap(err)
	}
	dbRes := withPeek(r.with(options, db), options.QueryArgs).
		Find(&dbUsers)

	if dbRes.Error != nil {
		return result, dbRes.Error
	}

	hasNextPage := trimPeek(&dbUsers, options.QueryArgs)
	result.HasNextPage = hasNextPage

	for _, dbUsers := range dbUsers {
		usr, err := ToUser(&dbUsers)
		if err != nil {
			return result, errs.Wrap(err)
		}
		result.Rows = append(result.Rows, usr)
	}
	return result, nil
}

// GetByID gets a user by id, includding the role and company
func (r *User) GetByID(
	ctx context.Context,
	id *uuid.UUID,
	options *UserOption,
) (*model.User, error) {
	if id == nil {
		return nil, errs.Wrap(errors.New("ID is nil"))
	}
	dbUser := &database.User{}
	result := r.with(options, r.DB).
		Where(
			"? = ?", idCol(database.USER_TABLE),
			id.String(),
		).
		First(&dbUser)

	if result.Error != nil {
		return nil, result.Error
	}
	return ToUser(dbUser)
}

// GetByUsername gets a user by username
func (r *User) GetByUsername(
	ctx context.Context,
	username *vo.Username,
	options *UserOption,
) (*model.User, error) {
	dbUser := &database.User{}
	result := r.with(options, r.DB).
		Where(
			"? = ?", col(database.USER_TABLE, "username"),
			username.String(),
		).
		First(&dbUser)

	if result.Error != nil {
		return nil, result.Error
	}
	return ToUser(dbUser)
}

// GetByEmail gets a user by a case insensitive email match. the address is
// compared with the ASCII letters lowered on both sides (see lowerASCII) so
// differently cased addresses such as Alice@corp.com and alice@corp.com
// resolve to the same user, while other letters must match exactly, also on
// postgres. this keeps SSO
// login matching and the email uniqueness checks robust to casing.
func (r *User) GetByEmail(
	ctx context.Context,
	email *vo.Email,
	options *UserOption,
) (*model.User, error) {
	dbUser := &database.User{}
	result := r.with(options, r.DB).
		Where(equalIgnoringASCIICase(
			clause.Column{Table: database.USER_TABLE, Name: "email"},
			email.String(),
		)).
		First(&dbUser)

	if result.Error != nil {
		return nil, result.Error
	}
	return ToUser(dbUser)
}

func (r *User) GetPasswordHashByUsername(
	ctx context.Context,
	username *vo.Username,
) (string, error) {
	dbUser := &database.User{}
	result := r.DB.
		Select("password_hash").
		Where("username = ?", username.String()).
		First(&dbUser)

	if result.Error != nil {
		return "", result.Error
	}
	return dbUser.PasswordHash, nil
}

// GetPasswordHashByID gets the password hash of a user by id
func (r *User) GetPasswordHashByID(
	ctx context.Context,
	id *uuid.UUID,
) (string, error) {
	dbUser := &database.User{}
	result := r.DB.WithContext(ctx).
		Select("password_hash").
		Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id.String()}).
		First(&dbUser)
	if result.Error != nil {
		return "", result.Error
	}
	return dbUser.PasswordHash, nil
}

// ChangePasswordHashByID sets the password hash of the user with the id and
// clears the password renew flag, and reports whether a user was written. A
// user that was deleted meanwhile is not.
func (r *User) ChangePasswordHashByID(
	ctx context.Context,
	id *uuid.UUID,
	passwordHash string,
) (bool, error) {
	row := map[string]any{
		"password_hash":          passwordHash,
		"require_password_renew": false,
	}
	AddUpdatedAt(row)
	result := r.DB.WithContext(ctx).
		Model(&database.User{}).
		Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id.String()}).
		Updates(row)
	if result.Error != nil {
		return false, errs.Wrap(result.Error)
	}
	return result.RowsAffected == 1, nil
}

// RenewPasswordHashByID sets the password hash of a user who must renew
// the password and clears the renew flag. It reports false when the user
// does not need a renew (anymore), so of two renews only one wins.
func (r *User) RenewPasswordHashByID(
	ctx context.Context,
	id *uuid.UUID,
	passwordHash string,
) (bool, error) {
	row := map[string]any{
		"password_hash":          passwordHash,
		"require_password_renew": false,
	}
	AddUpdatedAt(row)
	result := r.DB.WithContext(ctx).
		Model(&database.User{}).
		Where(clause.Eq{Column: clause.Column{Name: "id"}, Value: id.String()}).
		Where(clause.Eq{Column: clause.Column{Name: "require_password_renew"}, Value: true}).
		Updates(row)
	if result.Error != nil {
		return false, errs.Wrap(result.Error)
	}
	return result.RowsAffected == 1, nil
}

// GetBySessionID gets a user by session id
// this does not validate the session
func (r *User) GetBySessionID(
	ctx context.Context,
	sessionID *uuid.UUID,
	options *UserOption,
) (*model.User, error) {
	dbUser := &database.User{}
	db, err := useQuery(r.DB, database.SESSION_TABLE, options.QueryArgs, allowedSessionColumns...)

	if err != nil {
		return nil, errs.Wrap(err)
	}
	result := r.with(options, db).
		Joins("JOIN sessions ON sessions.user_id = users.id").
		Where("sessions.id = ?", sessionID.String()).
		First(&dbUser)

	if result.Error != nil {
		return nil, result.Error
	}
	return ToUser(dbUser)

}

// updateUsernameByID updates the username by id
func (r *User) updateUsernameByID(
	tx *gorm.DB,
	id *uuid.UUID,
	username *vo.Username,
) error {
	row := map[string]any{
		"username": username.String(),
	}
	AddUpdatedAt(row)
	result := tx.
		Model(&database.User{}).
		Where("id = ?", id.String()).
		Updates(row)

	if result.Error != nil {
		return errs.Wrap(result.Error)
	}
	return nil
}

// SetSSOID stores the SSO subject id on the user. The password hash is left
// intact so whether password login is allowed is governed by the SSO mode and
// not destroyed as a side effect of an SSO login.
func (r *User) SetSSOID(
	ctx context.Context,
	id *uuid.UUID,
	ssoID string,
) error {
	result := r.DB.
		Table(database.USER_TABLE).
		Where("id = ?", id.String()).
		Updates(map[string]interface{}{
			"sso_id": ssoID,
		})

	if result.Error != nil {
		return errs.Wrap(result.Error)
	}

	return nil
}

// UpdateUserToNoSSO removes the SSO id
// f
func (r *User) UpdateUserToNoSSO(
	ctx context.Context,
	id *uuid.UUID,
) error {
	result := r.DB.
		Table(database.USER_TABLE).
		Where("id = ?", id.String()).
		Updates(map[string]interface{}{
			"sso_id": "",
		})

	if result.Error != nil {
		return errs.Wrap(result.Error)
	}

	return nil
}

// UpdateUsernameByID updates the username by id
func (r *User) UpdateUsernameByID(
	ctx context.Context,
	id *uuid.UUID,
	username *vo.Username,
) error {
	return r.updateUsernameByID(r.DB, id, username)
}

// UpdateUsernameByIDWithTransaction updates the username by id
func (r *User) UpdateUsernameByIDWithTransaction(
	ctx context.Context,
	tx *gorm.DB,
	id *uuid.UUID,
	username *vo.Username,
) error {
	return r.updateUsernameByID(tx, id, username)
}

// updateFullNameByID updates the full name by id
func (r *User) updateFullNameByID(
	tx *gorm.DB,
	id *uuid.UUID,
	name *vo.UserFullname,
) error {
	row := map[string]any{
		"name": name.String(),
	}
	AddUpdatedAt(row)
	result := tx.
		Model(&database.User{}).
		Where("id = ?", id.String()).
		Updates(row)

	if result.Error != nil {
		return errs.Wrap(result.Error)
	}
	return nil
}

// UpdateFullNameByID updates the full name by id
func (r *User) UpdateFullNameByID(
	ctx context.Context,
	id *uuid.UUID,
	name *vo.UserFullname,
) error {
	return r.updateFullNameByID(r.DB, id, name)
}

// UpdateFullNameByIDWithTransaction updates the full name by id
func (r *User) UpdateFullNameByIDWithTransaction(
	ctx context.Context,
	tx *gorm.DB,
	id *uuid.UUID,
	name *vo.UserFullname,
) error {
	return r.updateFullNameByID(tx, id, name)
}

// updateEmailByID updates the email by id
func (r *User) updateEmailByID(
	tx *gorm.DB,
	id *uuid.UUID,
	email *vo.Email,
) error {
	row := map[string]any{
		"email": email.String(),
	}
	AddUpdatedAt(row)
	result := tx.
		Model(&database.User{}).
		Where("id = ?", id.String()).
		Updates(row)

	if result.Error != nil {
		return errs.Wrap(result.Error)
	}
	return nil
}

// UpdateEmailByID updates the email by id
func (r *User) UpdateEmailByID(
	ctx context.Context,
	id *uuid.UUID,
	email *vo.Email,
) error {
	return r.updateEmailByID(r.DB, id, email)
}

// UpdateEmailByIDWithTransaction updates the email by id
func (r *User) UpdateEmailByIDWithTransaction(
	ctx context.Context,
	tx *gorm.DB,
	id *uuid.UUID,
	email *vo.Email,
) error {
	return r.updateEmailByID(tx, id, email)
}

// updatePasswordHashByID updates the password hash by id
func (r *User) updatePasswordHashByID(
	tx *gorm.DB,
	id *uuid.UUID,
	passwordHash string,
) error {
	row := map[string]interface{}{
		"password_hash": passwordHash,
	}
	AddUpdatedAt(row)
	result := tx.
		Model(&database.User{}).
		Where("id = ?", id.String()).
		Updates(row)

	if result.Error != nil {
		return errs.Wrap(result.Error)
	}
	return nil
}

// UpdatePasswordHashByID updates the password hash by id
func (r *User) UpdatePasswordHashByID(
	ctx context.Context,
	id *uuid.UUID,
	passwordHash string,
) error {
	return r.updatePasswordHashByID(r.DB, id, passwordHash)
}

// UpdatePasswordHashByIDWithTransaction updates the password hash by id
func (r *User) UpdatePasswordHashByIDWithTransaction(
	ctx context.Context,
	tx *gorm.DB,
	id *uuid.UUID,
	passwordHash string,
) error {
	return r.updatePasswordHashByID(tx, id, passwordHash)
}

// updatePasswordHashByID updates the password hash by id
func (r *User) updatePasswordHashByUsername(
	tx *gorm.DB,
	username *vo.Username,
	passwordHash string,
) error {
	row := map[string]interface{}{
		"password_hash":          passwordHash,
		"require_password_renew": false,
	}
	AddUpdatedAt(row)
	result := tx.
		Model(&database.User{}).
		Where("username = ?", username.String()).
		Updates(row)
	if result.Error != nil {
		return errs.Wrap(result.Error)
	}
	return nil
}

// UpdatePasswordHashByUsername updates the password hash by id
func (r *User) UpdatePasswordHashByUsername(
	ctx context.Context,
	username *vo.Username,
	passwordHash string,
) error {
	return r.updatePasswordHashByUsername(r.DB, username, passwordHash)
}

// UpdatePasswordHashByUsernameWithTransaction updates the password hash by id
func (r *User) UpdatePasswordHashByUsernameWithTransaction(
	ctx context.Context,
	tx *gorm.DB,
	username *vo.Username,
	passwordHash string,
) error {
	return r.updatePasswordHashByUsername(tx, username, passwordHash)
}

func ToUser(row *database.User) (*model.User, error) {
	id := nullable.NewNullableWithValue(*row.ID)
	companyID := nullable.NewNullNullable[uuid.UUID]()
	if row.CompanyID != nil {
		companyID.Set(*row.CompanyID)
	}
	roleID := nullable.NewNullableWithValue(*row.RoleID)
	userFullname := nullable.NewNullableWithValue(*vo.NewUserFullnameMust(row.Name))
	username := nullable.NewNullableWithValue(*vo.NewUsernameMust(row.Username))
	email := nullable.NewNullableWithValue(*vo.NewEmailMust(row.Email))
	ssoID := nullable.NewNullableWithValue(row.SSOID)
	var role *model.Role
	if row.Role != nil {
		role = ToRole(row.Role)
	}
	var company *model.Company
	if row.Company != nil {
		company = ToCompany(row.Company)
	}

	return &model.User{
		ID:                   id,
		CreatedAt:            row.CreatedAt,
		UpdatedAt:            row.UpdatedAt,
		Name:                 userFullname,
		Username:             username,
		Email:                email,
		RoleID:               roleID,
		Role:                 role,
		RequirePasswordRenew: nullable.NewNullableWithValue(row.RequirePasswordRenew),
		CompanyID:            companyID,
		Company:              company,
		SSOID:                ssoID,
		HasPassword:          len(row.PasswordHash) > 0,
		FailedLogins:         row.FailedLogins,
		LockedUntil:          row.LockedUntil,
		LastLoginAt:          row.LastLoginAt,
		TOTPEnabled:          row.TOTPEnabled,
	}, nil
}

// GetCompanyAdmins gets the company admins of a company, paged
func (r *User) GetCompanyAdmins(
	ctx context.Context,
	companyID *uuid.UUID,
	queryArgs *vo.QueryArgs,
) (*model.Result[model.User], error) {
	result := model.NewEmptyResult[model.User]()
	if companyID == nil {
		return result, errs.Wrap(errors.New("company id is nil"))
	}
	db := r.whereRoleIn(r.DB.WithContext(ctx), data.RoleCompanyUser)
	db = db.Where(clause.Eq{Column: col(database.USER_TABLE, "company_id"), Value: companyID.String()})
	db, err := useQuery(db, database.USER_TABLE, queryArgs, userAllowedColumns...)
	if err != nil {
		return result, errs.Wrap(err)
	}
	dbUsers := []database.User{}
	if res := withPeek(db, queryArgs).Find(&dbUsers); res.Error != nil {
		return result, errs.Wrap(res.Error)
	}
	result.HasNextPage = trimPeek(&dbUsers, queryArgs)
	for i := range dbUsers {
		usr, err := ToUser(&dbUsers[i])
		if err != nil {
			return result, errs.Wrap(err)
		}
		result.Rows = append(result.Rows, usr)
	}
	return result, nil
}

// GetCompanyAdminByID gets a company admin of the company. A user of another
// company or with another role is gorm.ErrRecordNotFound, the same as a
// missing user.
func (r *User) GetCompanyAdminByID(
	ctx context.Context,
	companyID *uuid.UUID,
	id *uuid.UUID,
) (*model.User, error) {
	if companyID == nil || id == nil {
		return nil, gorm.ErrRecordNotFound
	}
	dbUser := &database.User{}
	db := r.whereRoleIn(r.DB.WithContext(ctx).Preload("Role"), data.RoleCompanyUser)
	res := db.
		Where(clause.Eq{Column: idCol(database.USER_TABLE), Value: id.String()}).
		Where(clause.Eq{Column: col(database.USER_TABLE, "company_id"), Value: companyID.String()}).
		First(dbUser)
	if res.Error != nil {
		return nil, res.Error
	}
	usr, err := ToUser(dbUser)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return usr, nil
}

// GetCompanyUsersWithoutCompany returns the usernames of company admins that
// belong to no company
func (r *User) GetCompanyUsersWithoutCompany(ctx context.Context) ([]string, error) {
	var names []string
	res := r.whereRoleIn(selectColumns(r.DB.WithContext(ctx).Model(&database.User{}), selectCol(database.USER_TABLE, "username")), data.RoleCompanyUser).
		Where(clause.Eq{Column: col(database.USER_TABLE, "company_id"), Value: nil}).
		Scan(&names)
	if res.Error != nil {
		return nil, errs.Wrap(res.Error)
	}
	return names, nil
}

// ClearCompanyUserRecoveryCodes empties the TOTP recovery code of every
// company admin. The portal has no recovery code, so a stored one must never
// be usable. Users of other roles keep theirs.
func (r *User) ClearCompanyUserRecoveryCodes(ctx context.Context) error {
	res := r.whereRoleIn(r.DB.WithContext(ctx).Model(&database.User{}), data.RoleCompanyUser).
		Where(clause.Neq{Column: col(database.USER_TABLE, "totp_recovery_code"), Value: ""}).
		Update("totp_recovery_code", "")
	return errs.Wrap(res.Error)
}

// ResetPasswordByID sets a temporary password that must be renewed at the
// next login, and clears the lockout
func (r *User) ResetPasswordByID(
	ctx context.Context,
	id *uuid.UUID,
	passwordHash string,
) error {
	row := map[string]any{
		"password_hash":          passwordHash,
		"require_password_renew": true,
		"failed_logins":          0,
		"failed_logins_since":    nil,
		"locked_until":           nil,
	}
	AddUpdatedAt(row)
	res := r.DB.WithContext(ctx).
		Model(&database.User{}).
		Where(clause.Eq{Column: idCol(database.USER_TABLE), Value: id.String()}).
		Updates(row)
	return errs.Wrap(res.Error)
}

// UnlockByID clears the failed login count and the lockout of a user
func (r *User) UnlockByID(
	ctx context.Context,
	id *uuid.UUID,
) error {
	row := map[string]any{
		"failed_logins":       0,
		"failed_logins_since": nil,
		"locked_until":        nil,
	}
	AddUpdatedAt(row)
	res := r.DB.WithContext(ctx).
		Model(&database.User{}).
		Where(clause.Eq{Column: idCol(database.USER_TABLE), Value: id.String()}).
		Updates(row)
	return errs.Wrap(res.Error)
}

// DeleteCompanyUserByID removes a company admin: the row is anonymized,
// detached from its company, so the company can be deleted later, and soft
// deleted. Running it on a row that is already deleted does the same again.
func (r *User) DeleteCompanyUserByID(
	ctx context.Context,
	id *uuid.UUID,
) error {
	newName := fmt.Sprintf("deleted-%s", uuid.New().String())
	now := time.Now().UTC()
	res := r.DB.WithContext(ctx).
		Unscoped().
		Table(database.USER_TABLE).
		Where(clause.Eq{Column: idCol(database.USER_TABLE), Value: id.String()}).
		Updates(map[string]any{
			"name":                newName,
			"username":            newName,
			"email":               fmt.Sprintf("%s@deleted.deleteduser", newName),
			"password_hash":       "",
			"totp_enabled":        false,
			"totp_secret":         nil,
			"totp_auth_url":       nil,
			"totp_recovery_code":  nil,
			"sso_id":              "",
			"api_key":             "",
			"company_id":          nil,
			"failed_logins":       0,
			"failed_logins_since": nil,
			"locked_until":        nil,
			"deleted_at":          now,
			"updated_at":          now,
		})
	if res.Error != nil {
		return errs.Wrap(res.Error)
	}
	return r.deletePasskeys(ctx, r.DB, id)
}

// GetCompanyUserIDsByCompanyID returns the ids of every company admin row of
// a company, deleted rows included
func (r *User) GetCompanyUserIDsByCompanyID(
	ctx context.Context,
	companyID *uuid.UUID,
) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	res := r.whereRoleIn(selectColumns(r.DB.WithContext(ctx).Unscoped().Model(&database.User{}), selectCol(database.USER_TABLE, "id")), data.RoleCompanyUser).
		Where(clause.Eq{Column: col(database.USER_TABLE, "company_id"), Value: companyID.String()}).
		Scan(&ids)
	if res.Error != nil {
		return nil, errs.Wrap(res.Error)
	}
	return ids, nil
}

// PortalLoginUser is what a portal login reads of a user in one query
type PortalLoginUser struct {
	User         *model.User
	PasswordHash string
	RoleName     string
	CompanyID    *uuid.UUID
	LockedUntil  *time.Time
}

// GetPortalLoginByUsername reads the user with the username for a portal
// login, gorm.ErrRecordNotFound when there is none
func (r *User) GetPortalLoginByUsername(ctx context.Context, username string) (*PortalLoginUser, error) {
	dbUser := &database.User{}
	res := r.DB.WithContext(ctx).
		Preload("Role").
		Where(clause.Eq{Column: col(database.USER_TABLE, "username"), Value: username}).
		First(dbUser)
	if res.Error != nil {
		return nil, res.Error
	}
	return toPortalLoginUser(dbUser)
}

// GetPortalLoginByID reads a user by id like GetPortalLoginByUsername
func (r *User) GetPortalLoginByID(ctx context.Context, id *uuid.UUID) (*PortalLoginUser, error) {
	if id == nil {
		return nil, gorm.ErrRecordNotFound
	}
	dbUser := &database.User{}
	res := r.DB.WithContext(ctx).
		Preload("Role").
		Where(clause.Eq{Column: idCol(database.USER_TABLE), Value: id.String()}).
		First(dbUser)
	if res.Error != nil {
		return nil, res.Error
	}
	return toPortalLoginUser(dbUser)
}

func toPortalLoginUser(dbUser *database.User) (*PortalLoginUser, error) {
	usr, err := ToUser(dbUser)
	if err != nil {
		return nil, errs.Wrap(err)
	}
	out := &PortalLoginUser{
		User:         usr,
		PasswordHash: dbUser.PasswordHash,
		CompanyID:    dbUser.CompanyID,
		LockedUntil:  dbUser.LockedUntil,
	}
	if dbUser.Role != nil {
		out.RoleName = dbUser.Role.Name
	}
	return out, nil
}

// ReservePortalLoginAttempt counts a portal password attempt before the
// password is checked, so attempts that run at the same time cannot pass
// the limit. It counts only while the user is not locked and the count is
// under limit, and reports whether it counted. The count starts over when
// its first attempt is older than window. A right password gives the
// attempt back with ReleasePortalLoginAttempt, a wrong one keeps it and
// calls LockPortalLoginAtLimit.
func (r *User) ReservePortalLoginAttempt(
	ctx context.Context,
	id *uuid.UUID,
	now time.Time,
	window time.Duration,
	limit int,
) (bool, error) {
	if id == nil {
		return false, errs.Wrap(errors.New("user id is nil"))
	}
	byID := clause.Eq{Column: idCol(database.USER_TABLE), Value: id.String()}
	locked := col(database.USER_TABLE, "locked_until")
	notLocked := clause.Or(
		clause.Eq{Column: locked, Value: nil},
		clause.Lte{Column: locked, Value: utils.RFC3339UTC(now)},
	)
	since := col(database.USER_TABLE, "failed_logins_since")
	failed := col(database.USER_TABLE, "failed_logins")
	// a first attempt, or the first after the window ran out
	res := r.DB.WithContext(ctx).
		Model(&database.User{}).
		Where(byID).
		Where(notLocked).
		Where(clause.Or(
			clause.Eq{Column: since, Value: nil},
			clause.Lte{Column: since, Value: utils.RFC3339UTC(now.Add(-window))},
		)).
		Updates(map[string]any{
			"failed_logins":       1,
			"failed_logins_since": utils.RFC3339UTC(now),
			"locked_until":        nil,
		})
	if res.Error != nil {
		return false, errs.Wrap(res.Error)
	}
	if res.RowsAffected == 1 {
		return true, nil
	}
	res = r.DB.WithContext(ctx).
		Model(&database.User{}).
		Where(byID).
		Where(notLocked).
		Where(clause.Lt{Column: failed, Value: limit}).
		UpdateColumn("failed_logins", clause.Expr{SQL: "? + 1", Vars: []any{failed}})
	if res.Error != nil {
		return false, errs.Wrap(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// ReleasePortalLoginAttempt gives back an attempt counted by
// ReservePortalLoginAttempt
func (r *User) ReleasePortalLoginAttempt(ctx context.Context, id *uuid.UUID) error {
	if id == nil {
		return errs.Wrap(errors.New("user id is nil"))
	}
	failed := col(database.USER_TABLE, "failed_logins")
	res := r.DB.WithContext(ctx).
		Model(&database.User{}).
		Where(clause.Eq{Column: idCol(database.USER_TABLE), Value: id.String()}).
		Where(clause.Gt{Column: failed, Value: 0}).
		UpdateColumn("failed_logins", clause.Expr{SQL: "? - 1", Vars: []any{failed}})
	return errs.Wrap(res.Error)
}

// LockPortalLoginAtLimit locks the user until now plus lockFor when the
// count has reached limit and clears the count. locked is true for the
// one call that locked it.
func (r *User) LockPortalLoginAtLimit(
	ctx context.Context,
	id *uuid.UUID,
	now time.Time,
	limit int,
	lockFor time.Duration,
) (bool, error) {
	if id == nil {
		return false, errs.Wrap(errors.New("user id is nil"))
	}
	res := r.DB.WithContext(ctx).
		Model(&database.User{}).
		Where(clause.Eq{Column: idCol(database.USER_TABLE), Value: id.String()}).
		Where(clause.Gte{Column: col(database.USER_TABLE, "failed_logins"), Value: limit}).
		Updates(map[string]any{
			"failed_logins":       0,
			"failed_logins_since": nil,
			"locked_until":        utils.RFC3339UTC(now.Add(lockFor)),
		})
	if res.Error != nil {
		return false, errs.Wrap(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// RecordPortalLogin clears the failed login count of a user and sets the
// last login time
func (r *User) RecordPortalLogin(ctx context.Context, id *uuid.UUID, now time.Time) error {
	if id == nil {
		return errs.Wrap(errors.New("user id is nil"))
	}
	res := r.DB.WithContext(ctx).
		Model(&database.User{}).
		Where(clause.Eq{Column: idCol(database.USER_TABLE), Value: id.String()}).
		UpdateColumns(map[string]any{
			"failed_logins":       0,
			"failed_logins_since": nil,
			"last_login_at":       utils.RFC3339UTC(now),
		})
	return errs.Wrap(res.Error)
}
