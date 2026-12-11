package model

import (
	"time"

	"github.com/google/uuid"
)

// CompanyAdmin is a company admin as the operator sees it in the admin API.
// It never holds the password hash, the TOTP secret, the recovery code, the
// API key or the SSO subject.
type CompanyAdmin struct {
	ID                   uuid.UUID  `json:"id"`
	CreatedAt            *time.Time `json:"createdAt"`
	UpdatedAt            *time.Time `json:"updatedAt"`
	CompanyID            uuid.UUID  `json:"companyID"`
	Name                 string     `json:"name"`
	Username             string     `json:"username"`
	Email                string     `json:"email"`
	HasPassword          bool       `json:"hasPassword"`
	RequirePasswordRenew bool       `json:"requirePasswordRenew"`
	TOTPEnabled          bool       `json:"totpEnabled"`
	Passkeys             int        `json:"passkeys"`
	SSOLinked            bool       `json:"ssoLinked"`
	FailedLogins         int        `json:"failedLogins"`
	LockedUntil          *time.Time `json:"lockedUntil"`
	LastLoginAt          *time.Time `json:"lastLoginAt"`
}

// ToCompanyAdmin maps a user loaded as a company admin to the admin API view
func ToCompanyAdmin(u *User) *CompanyAdmin {
	out := &CompanyAdmin{
		CreatedAt:    u.CreatedAt,
		UpdatedAt:    u.UpdatedAt,
		HasPassword:  u.HasPassword,
		TOTPEnabled:  u.TOTPEnabled,
		FailedLogins: u.FailedLogins,
		LockedUntil:  u.LockedUntil,
		LastLoginAt:  u.LastLoginAt,
	}
	if v, err := u.ID.Get(); err == nil {
		out.ID = v
	}
	if v, err := u.CompanyID.Get(); err == nil {
		out.CompanyID = v
	}
	if v, err := u.Name.Get(); err == nil {
		out.Name = v.String()
	}
	if v, err := u.Username.Get(); err == nil {
		out.Username = v.String()
	}
	if v, err := u.Email.Get(); err == nil {
		out.Email = v.String()
	}
	if v, err := u.RequirePasswordRenew.Get(); err == nil {
		out.RequirePasswordRenew = v
	}
	if v, err := u.SSOID.Get(); err == nil && v != "" {
		out.SSOLinked = true
	}
	return out
}

// PortalUserSession is one live portal session of a company admin as the
// operator lists it. It holds only the first part of the session id and
// never the token or its hash.
type PortalUserSession struct {
	IDPrefix   string     `json:"idPrefix"`
	CreatedAt  *time.Time `json:"createdAt"`
	LastSeenAt *time.Time `json:"lastSeenAt"`
	ExpiresAt  *time.Time `json:"expiresAt"`
	IP         string     `json:"ipAddress"`
	UserAgent  string     `json:"userAgent"`
	AuthMethod string     `json:"authMethod"`
	Host       string     `json:"host"`
}

// PortalSessionSummary is one active portal session of a company admin as
// the account page lists it. It never holds the token.
type PortalSessionSummary struct {
	ID         uuid.UUID  `json:"id"`
	CreatedAt  *time.Time `json:"createdAt"`
	LastSeenAt *time.Time `json:"lastSeenAt"`
	ExpiresAt  *time.Time `json:"expiresAt"`
	IP         string     `json:"ipAddress"`
	UserAgent  string     `json:"userAgent"`
	AuthMethod string     `json:"authMethod"`
	Current    bool       `json:"current"`
}
