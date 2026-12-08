package database

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

const (
	PORTAL_BRANDING_TABLE = "portal_branding"
)

// PortalBranding is the title, colours and image display of the
// company portal. A row with a NULL company_id is the global portal
// branding, a company row overrides it field by field. A NULL field is not
// set and is taken from the level above. The images are files on disk.
type PortalBranding struct {
	ID        *uuid.UUID `gorm:"primary_key;not null;unique;type:uuid"`
	CreatedAt *time.Time `gorm:"not null;index;"`
	UpdatedAt *time.Time `gorm:"not null;index;"`
	CompanyID *uuid.UUID `gorm:"uniqueIndex;type:uuid"` // NULL is the global row

	Title *string `gorm:"type:varchar(64)"`
	// AccentColor is the login color
	AccentColor *string `gorm:"type:varchar(7)"`
	// PortalColor is the color after sign in, NULL uses the login color
	PortalColor *string `gorm:"type:varchar(7)"`
	// display settings of each image slot as JSON
	HeaderLogoDisplay     *string `gorm:"type:varchar(255)"`
	LoginLogoDisplay      *string `gorm:"type:varchar(255)"`
	LoginSideImageDisplay *string `gorm:"type:varchar(255)"`
	LoginSideImageHidden  *bool

	Company *Company `gorm:"foreignKey:CompanyID"`
}

func (e *PortalBranding) Migrate(db *gorm.DB) error {
	// at most one global row (company_id IS NULL)
	idx := `CREATE UNIQUE INDEX IF NOT EXISTS idx_portal_branding_null_company_id ON portal_branding ((company_id IS NULL)) WHERE (company_id IS NULL)`
	return db.Exec(idx).Error
}

func (PortalBranding) TableName() string {
	return PORTAL_BRANDING_TABLE
}
