package database

import (
	"time"

	"github.com/google/uuid"
)

const (
	COMPANY_PORTAL_SSO_TABLE = "company_portal_sso"
)

// CompanyPortalSSO is the OpenID Connect provider the company admins of one
// company sign in to the portal with. There is no global row, SSO is never
// inherited.
type CompanyPortalSSO struct {
	ID        *uuid.UUID `gorm:"primary_key;not null;unique;type:uuid"`
	CreatedAt *time.Time `gorm:"not null;index;"`
	UpdatedAt *time.Time `gorm:"not null;index;"`
	CompanyID *uuid.UUID `gorm:"not null;uniqueIndex;type:uuid"`

	Enabled bool `gorm:"not null;default:false"`
	// oidc or entra
	Preset string `gorm:"not null;type:varchar(16);default:'oidc'"`
	// for entra built from the tenant id
	IssuerURL    string `gorm:"not null;type:varchar(1024);default:''"`
	TenantID     string `gorm:"not null;type:varchar(64);default:''"`
	ClientID     string `gorm:"not null;type:varchar(255);default:''"`
	ClientSecret string `gorm:"not null;type:varchar(1024);default:''"`
	Scopes       string `gorm:"not null;type:varchar(1024);default:''"`
	ACRValues    string `gorm:"not null;type:varchar(1024);default:''"`
	ButtonLabel  string `gorm:"not null;type:varchar(64);default:''"`
	// refuse password login for the company admins of the company
	SSOOnly bool `gorm:"not null;default:false"`
	// ask for the portal TOTP step after SSO
	SSORequireTOTP bool `gorm:"not null;default:false"`

	Company *Company `gorm:"foreignKey:CompanyID"`
}

func (CompanyPortalSSO) TableName() string {
	return COMPANY_PORTAL_SSO_TABLE
}
