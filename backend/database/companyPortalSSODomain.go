package database

import (
	"time"

	"github.com/google/uuid"
)

const (
	COMPANY_PORTAL_SSO_DOMAIN_TABLE = "company_portal_sso_domains"
)

// CompanyPortalSSODomain is an email domain whose users sign in with the SSO
// of the company on the shared login host. A domain belongs to one company.
type CompanyPortalSSODomain struct {
	ID        *uuid.UUID `gorm:"primary_key;not null;unique;type:uuid"`
	CreatedAt *time.Time `gorm:"not null;index;"`
	CompanyID *uuid.UUID `gorm:"not null;index;type:uuid"`
	// lowercase host name
	Domain string `gorm:"not null;uniqueIndex;type:varchar(253)"`

	Company *Company `gorm:"foreignKey:CompanyID"`
}

func (CompanyPortalSSODomain) TableName() string {
	return COMPANY_PORTAL_SSO_DOMAIN_TABLE
}
