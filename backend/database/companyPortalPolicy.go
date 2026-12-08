package database

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

const (
	COMPANY_PORTAL_POLICY_TABLE            = "company_portal_policies"
	COMPANY_PORTAL_POLICY_ALLOW_DENY_TABLE = "company_portal_policy_allow_denies"
)

// CompanyPortalPolicy is what the company admins of a company may see and do
// in the company portal. A row with a NULL company_id is the global default,
// a company row overrides it field by field. A NULL field is not set and is
// taken from the level above.
type CompanyPortalPolicy struct {
	ID        *uuid.UUID `gorm:"primary_key;not null;unique;type:uuid"`
	CreatedAt *time.Time `gorm:"not null;index;"`
	UpdatedAt *time.Time `gorm:"not null;index;"`
	CompanyID *uuid.UUID `gorm:"uniqueIndex;type:uuid"` // NULL is the global default

	Enabled *bool
	// login host of the company, company rows only, never inherited
	DomainID *uuid.UUID `gorm:"uniqueIndex;type:uuid"`
	// the company signs in on the shared login host, company rows only
	UseSharedHost *bool
	// the shared login host of every company that uses it, global row only
	SharedDomainID  *uuid.UUID `gorm:"type:uuid"`
	ResultsDetail   *string    `gorm:"type:varchar(16)"`
	ShowUpcoming    *bool
	ShowEventTimes  *bool
	ShowEventClient *bool
	// test campaigns of the company are listed in the portal
	ShowTestCampaigns *bool
	// when the campaign details are shown: off, afterClose or always
	CampaignDetails *string `gorm:"type:varchar(16)"`
	ViewPrograms    *bool
	ViewRecipients  *bool
	DownloadReports *bool
	// the allow listing of a campaign or program is shown
	AllowListing *bool
	// true when the row sets the network filters, the lists are in
	// company_portal_policy_allow_denies; NULL is not set
	AllowDenySet *bool

	Company *Company `gorm:"foreignKey:CompanyID"`
	Domain  *Domain  `gorm:"foreignKey:DomainID"`
}

func (e *CompanyPortalPolicy) Migrate(db *gorm.DB) error {
	// at most one global row (company_id IS NULL)
	idx := `CREATE UNIQUE INDEX IF NOT EXISTS idx_company_portal_policies_null_company_id ON company_portal_policies ((company_id IS NULL)) WHERE (company_id IS NULL)`
	return db.Exec(idx).Error
}

func (CompanyPortalPolicy) TableName() string {
	return COMPANY_PORTAL_POLICY_TABLE
}

// CompanyPortalPolicyAllowDeny links a portal policy row to an allow or deny
// list that decides from where its portal can be used
type CompanyPortalPolicyAllowDeny struct {
	PortalPolicyID *uuid.UUID `gorm:"not null;index;type:uuid;uniqueIndex:idx_company_portal_policy_allow_deny;primaryKey;"`
	AllowDenyID    *uuid.UUID `gorm:"not null;index;type:uuid;uniqueIndex:idx_company_portal_policy_allow_deny;primaryKey;"`
}

func (CompanyPortalPolicyAllowDeny) TableName() string {
	return COMPANY_PORTAL_POLICY_ALLOW_DENY_TABLE
}
