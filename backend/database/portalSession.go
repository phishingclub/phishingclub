package database

import (
	"time"

	"github.com/google/uuid"
)

const (
	PORTAL_SESSION_TABLE = "portal_sessions"
)

// PortalSession is a login of a company admin on the company portal. It is
// kept apart from the admin sessions table, so neither server can load a
// session of the other. The cookie holds a random token, the row only its
// sha256. A row with a stage other than full is a login step in progress.
type PortalSession struct {
	ID        *uuid.UUID `gorm:"primary_key;not null;unique;type:uuid"`
	CreatedAt *time.Time `gorm:"not null;index"`
	// hex sha256 of the cookie token
	TokenHash string `gorm:"not null;uniqueIndex;type:varchar(64)"`
	// full, totp, totp_setup or password_renew
	Stage string `gorm:"not null;type:varchar(16)"`
	// password or sso
	AuthMethod string     `gorm:"not null;type:varchar(16);default:'password'"`
	Host       string     `gorm:"not null;type:varchar(255)"`
	CompanyID  *uuid.UUID `gorm:"not null;type:uuid;index"`
	UserID     *uuid.UUID `gorm:"not null;type:uuid;index"`
	IPAddress  string     `gorm:"not null;default:''"`
	UserAgent  string     `gorm:"not null;default:''"`
	ExpiresAt  *time.Time `gorm:"not null;index"`
	MaxAgeAt   *time.Time `gorm:"not null;index"`
	LastSeenAt *time.Time `gorm:"not null"`
}

func (PortalSession) TableName() string {
	return PORTAL_SESSION_TABLE
}
