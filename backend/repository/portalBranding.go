package repository

import (
	"context"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// PortalBranding is the repository for the portal branding rows
type PortalBranding struct {
	DB *gorm.DB
}

// GetByCompanyID returns the branding row of a company, or the global row
// when companyID is nil
func (r *PortalBranding) GetByCompanyID(
	ctx context.Context,
	companyID *uuid.UUID,
) (*model.PortalBranding, error) {
	var row database.PortalBranding
	res := whereCompany(r.DB.WithContext(ctx), database.PORTAL_BRANDING_TABLE, companyID).
		First(&row)
	if res.Error != nil {
		return nil, errs.Wrap(res.Error)
	}
	return ToPortalBranding(&row), nil
}

// UpdateFields sets columns of the row of a company, or of the global row
// when companyID is nil, and makes the row when there is none. The column
// names come from the model, never from a request.
func (r *PortalBranding) UpdateFields(
	ctx context.Context,
	companyID *uuid.UUID,
	fields map[string]any,
) error {
	db := r.DB.WithContext(ctx)
	update := func(id *uuid.UUID) error {
		row := map[string]any{}
		for k, v := range fields {
			row[k] = v
		}
		AddUpdatedAt(row)
		res := db.Model(&database.PortalBranding{}).
			Where(clause.Eq{Column: idCol(database.PORTAL_BRANDING_TABLE), Value: id.String()}).
			Updates(row)
		return errs.Wrap(res.Error)
	}
	existing, err := r.GetByCompanyID(ctx, companyID)
	switch {
	case err == nil:
		return update(existing.ID)
	case errors.Is(err, gorm.ErrRecordNotFound):
		insert := map[string]any{}
		for k, v := range fields {
			insert[k] = v
		}
		insert["id"] = uuid.New()
		insert["company_id"] = nil
		if companyID != nil {
			insert["company_id"] = companyID.String()
		}
		AddTimestamps(insert)
		if res := db.Model(&database.PortalBranding{}).Create(insert); res.Error != nil {
			// another save made the row first, so this one updates it
			again, getErr := r.GetByCompanyID(ctx, companyID)
			if getErr != nil {
				return errs.Wrap(res.Error)
			}
			return update(again.ID)
		}
		return nil
	default:
		return err
	}
}

// DeleteByCompanyID removes the branding row of a company. It never touches
// the global row.
func (r *PortalBranding) DeleteByCompanyID(ctx context.Context, companyID uuid.UUID) error {
	res := r.DB.WithContext(ctx).
		Where(clause.Eq{Column: companyColumn(database.PORTAL_BRANDING_TABLE), Value: companyID.String()}).
		Delete(&database.PortalBranding{})
	return errs.Wrap(res.Error)
}

// ToPortalBranding maps a database row to the model
func ToPortalBranding(row *database.PortalBranding) *model.PortalBranding {
	return &model.PortalBranding{
		ID:          row.ID,
		CreatedAt:   row.CreatedAt,
		UpdatedAt:   row.UpdatedAt,
		CompanyID:   row.CompanyID,
		Title:       row.Title,
		AccentColor: row.AccentColor,
		PortalColor: row.PortalColor,
		Display: map[string]*model.BrandingDisplay{
			data.BrandingSlotHeaderLogo:     model.ParsePortalBrandingDisplay(row.HeaderLogoDisplay),
			data.BrandingSlotLoginLogo:      model.ParsePortalBrandingDisplay(row.LoginLogoDisplay),
			data.BrandingSlotLoginSideImage: model.ParsePortalBrandingDisplay(row.LoginSideImageDisplay),
		},
		LoginSideImageHidden: row.LoginSideImageHidden,
	}
}
