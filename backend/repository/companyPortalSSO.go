package repository

import (
	"context"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/utils"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// CompanyPortalSSO is the repository of the company portal SSO rows
type CompanyPortalSSO struct {
	DB *gorm.DB
}

func portalSSOCompanyEq(companyID uuid.UUID) clause.Expression {
	return clause.Eq{Column: col(database.COMPANY_PORTAL_SSO_TABLE, "company_id"), Value: companyID.String()}
}

// GetByCompanyID returns the SSO row of a company, gorm.ErrRecordNotFound
// when there is none
func (r *CompanyPortalSSO) GetByCompanyID(ctx context.Context, companyID uuid.UUID) (*model.CompanyPortalSSO, error) {
	var row database.CompanyPortalSSO
	res := r.DB.WithContext(ctx).Where(portalSSOCompanyEq(companyID)).First(&row)
	if res.Error != nil {
		return nil, res.Error
	}
	return ToCompanyPortalSSO(&row), nil
}

// Upsert stores the SSO row of a company and returns it
func (r *CompanyPortalSSO) Upsert(ctx context.Context, companyID uuid.UUID, sso *model.CompanyPortalSSO) (*model.CompanyPortalSSO, error) {
	row := sso.ToDBMap()
	db := r.DB.WithContext(ctx)
	update := func() error {
		AddUpdatedAt(row)
		res := db.Model(&database.CompanyPortalSSO{}).Where(portalSSOCompanyEq(companyID)).Updates(row)
		return errs.Wrap(res.Error)
	}
	_, err := r.GetByCompanyID(ctx, companyID)
	switch {
	case err == nil:
		if err := update(); err != nil {
			return nil, err
		}
	case errors.Is(err, gorm.ErrRecordNotFound):
		insert := map[string]any{}
		for k, v := range row {
			insert[k] = v
		}
		insert["id"] = uuid.New()
		insert["company_id"] = companyID.String()
		AddTimestamps(insert)
		if res := db.Model(&database.CompanyPortalSSO{}).Create(insert); res.Error != nil {
			// another save made the row first, this one updates it
			if _, getErr := r.GetByCompanyID(ctx, companyID); getErr != nil {
				return nil, errs.Wrap(res.Error)
			}
			if err := update(); err != nil {
				return nil, err
			}
		}
	default:
		return nil, errs.Wrap(err)
	}
	return r.GetByCompanyID(ctx, companyID)
}

// DeleteByCompanyID removes the SSO row and the email domains of a company
func (r *CompanyPortalSSO) DeleteByCompanyID(ctx context.Context, companyID uuid.UUID) error {
	res := r.DB.WithContext(ctx).Where(portalSSOCompanyEq(companyID)).Delete(&database.CompanyPortalSSO{})
	if res.Error != nil {
		return errs.Wrap(res.Error)
	}
	res = r.DB.WithContext(ctx).Where(portalSSODomainCompanyEq(companyID)).Delete(&database.CompanyPortalSSODomain{})
	return errs.Wrap(res.Error)
}

func portalSSODomainCompanyEq(companyID uuid.UUID) clause.Expression {
	return clause.Eq{Column: col(database.COMPANY_PORTAL_SSO_DOMAIN_TABLE, "company_id"), Value: companyID.String()}
}

// GetEmailDomains returns the email domains of a company, sorted
func (r *CompanyPortalSSO) GetEmailDomains(ctx context.Context, companyID uuid.UUID) ([]string, error) {
	out := []string{}
	res := selectColumns(r.DB.WithContext(ctx).Model(&database.CompanyPortalSSODomain{}),
		selectCol(database.COMPANY_PORTAL_SSO_DOMAIN_TABLE, "domain"),
	).
		Where(portalSSODomainCompanyEq(companyID)).
		Order(clause.OrderByColumn{Column: col(database.COMPANY_PORTAL_SSO_DOMAIN_TABLE, "domain")}).
		Limit(model.PortalSSOMaxEmailDomains).
		Scan(&out)
	if res.Error != nil {
		return nil, errs.Wrap(res.Error)
	}
	return out, nil
}

// GetEmailDomainOwners returns, for each of the domains that is stored,
// the company it belongs to
func (r *CompanyPortalSSO) GetEmailDomainOwners(ctx context.Context, domains []string) (map[string]uuid.UUID, error) {
	out := map[string]uuid.UUID{}
	if len(domains) == 0 {
		return out, nil
	}
	values := make([]any, 0, len(domains))
	for _, d := range domains {
		values = append(values, d)
	}
	var rows []database.CompanyPortalSSODomain
	res := r.DB.WithContext(ctx).
		Where(clause.IN{Column: col(database.COMPANY_PORTAL_SSO_DOMAIN_TABLE, "domain"), Values: values}).
		Find(&rows)
	if res.Error != nil {
		return nil, errs.Wrap(res.Error)
	}
	for _, row := range rows {
		if row.CompanyID != nil {
			out[row.Domain] = *row.CompanyID
		}
	}
	return out, nil
}

// GetCompanyByEmailDomain returns the company an email domain belongs to,
// gorm.ErrRecordNotFound when none
func (r *CompanyPortalSSO) GetCompanyByEmailDomain(ctx context.Context, domain string) (uuid.UUID, error) {
	var row database.CompanyPortalSSODomain
	res := r.DB.WithContext(ctx).
		Where(clause.Eq{Column: col(database.COMPANY_PORTAL_SSO_DOMAIN_TABLE, "domain"), Value: domain}).
		First(&row)
	if res.Error != nil {
		return uuid.Nil, res.Error
	}
	if row.CompanyID == nil {
		return uuid.Nil, gorm.ErrRecordNotFound
	}
	return *row.CompanyID, nil
}

// HasEnabledEmailDomain reports whether any email domain belongs to a
// company with SSO enabled whose portal is on and signs in on the shared
// login host
func (r *CompanyPortalSSO) HasEnabledEmailDomain(ctx context.Context) (bool, error) {
	dt := database.COMPANY_PORTAL_SSO_DOMAIN_TABLE
	st := database.COMPANY_PORTAL_SSO_TABLE
	pt := database.COMPANY_PORTAL_POLICY_TABLE
	var n int64
	res := r.DB.WithContext(ctx).
		Model(&database.CompanyPortalSSODomain{}).
		Joins(LeftJoinOn(dt, "company_id", st, "company_id")).
		Joins(LeftJoinOn(dt, "company_id", pt, "company_id")).
		Where(clause.Eq{Column: col(st, "enabled"), Value: true}).
		Where(clause.Eq{Column: col(pt, "enabled"), Value: true}).
		Where(clause.Eq{Column: col(pt, "use_shared_host"), Value: true}).
		Where(clause.Eq{Column: col(pt, "domain_id"), Value: nil}).
		Count(&n)
	if res.Error != nil {
		return false, errs.Wrap(res.Error)
	}
	return n > 0, nil
}

// ReplaceEmailDomains stores the email domains of a company, replacing the
// ones it had. A domain of another company is refused by the unique index.
func (r *CompanyPortalSSO) ReplaceEmailDomains(ctx context.Context, companyID uuid.UUID, domains []string) error {
	return r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Where(portalSSODomainCompanyEq(companyID)).Delete(&database.CompanyPortalSSODomain{})
		if res.Error != nil {
			return errs.Wrap(res.Error)
		}
		for _, d := range domains {
			row := map[string]any{
				"id":         uuid.New(),
				"company_id": companyID.String(),
				"domain":     d,
			}
			row["created_at"] = utils.NowRFC3339UTC()
			if res := tx.Model(&database.CompanyPortalSSODomain{}).Create(row); res.Error != nil {
				return errs.Wrap(res.Error)
			}
		}
		return nil
	})
}

// ToCompanyPortalSSO maps a database row to the model
func ToCompanyPortalSSO(row *database.CompanyPortalSSO) *model.CompanyPortalSSO {
	return &model.CompanyPortalSSO{
		ID:              row.ID,
		CreatedAt:       row.CreatedAt,
		UpdatedAt:       row.UpdatedAt,
		CompanyID:       row.CompanyID,
		Enabled:         row.Enabled,
		Preset:          row.Preset,
		IssuerURL:       row.IssuerURL,
		TenantID:        row.TenantID,
		ClientID:        row.ClientID,
		ClientSecret:    row.ClientSecret,
		HasClientSecret: row.ClientSecret != "",
		Scopes:          row.Scopes,
		ACRValues:       row.ACRValues,
		ButtonLabel:     row.ButtonLabel,
		SSOOnly:         row.SSOOnly,
		SSORequireTOTP:  row.SSORequireTOTP,
	}
}

// companyAdminsOf narrows a user query to the company admins of a company
func (r *User) companyAdminsOf(db *gorm.DB, companyID uuid.UUID) *gorm.DB {
	return r.whereRoleIn(db, data.RoleCompanyUser).
		Where(clause.Eq{Column: col(database.USER_TABLE, "company_id"), Value: companyID.String()})
}

// noSSOLink matches a user without an SSO subject
func noSSOLink() clause.Expression {
	ssoID := col(database.USER_TABLE, "sso_id")
	return clause.Or(clause.Eq{Column: ssoID, Value: nil}, clause.Eq{Column: ssoID, Value: ""})
}

// portalLoginsWhere reads at most two company admins of the company that
// match the condition, so a caller can refuse an ambiguous match
func (r *User) portalLoginsWhere(ctx context.Context, companyID uuid.UUID, conds ...clause.Expression) ([]*PortalLoginUser, error) {
	var rows []database.User
	db := r.companyAdminsOf(r.DB.WithContext(ctx).Preload("Role"), companyID)
	for _, c := range conds {
		db = db.Where(c)
	}
	if res := db.Limit(2).Find(&rows); res.Error != nil {
		return nil, errs.Wrap(res.Error)
	}
	out := make([]*PortalLoginUser, 0, len(rows))
	for i := range rows {
		lu, err := toPortalLoginUser(&rows[i])
		if err != nil {
			return nil, err
		}
		out = append(out, lu)
	}
	return out, nil
}

// GetPortalLoginsBySSOID reads the company admins of the company linked to
// the SSO subject, at most two
func (r *User) GetPortalLoginsBySSOID(ctx context.Context, companyID uuid.UUID, subject string) ([]*PortalLoginUser, error) {
	if subject == "" {
		return nil, nil
	}
	return r.portalLoginsWhere(ctx, companyID,
		clause.Eq{Column: col(database.USER_TABLE, "sso_id"), Value: subject},
	)
}

// GetUnlinkedPortalLoginsByEmail reads the company admins of the company
// with no SSO subject whose email equals email apart from ASCII letter case,
// at most two
func (r *User) GetUnlinkedPortalLoginsByEmail(ctx context.Context, companyID uuid.UUID, email string) ([]*PortalLoginUser, error) {
	if email == "" {
		return nil, nil
	}
	return r.portalLoginsWhere(ctx, companyID,
		noSSOLink(),
		equalIgnoringASCIICase(col(database.USER_TABLE, "email"), email),
	)
}

// LinkPortalSSO stores the SSO subject on a company admin of the company
// that has none. It reports false when the user got a link meanwhile or is
// no longer a company admin of the company.
func (r *User) LinkPortalSSO(ctx context.Context, companyID uuid.UUID, userID uuid.UUID, subject string) (bool, error) {
	db := r.companyAdminsOf(r.DB.WithContext(ctx).Model(&database.User{}), companyID)
	res := db.
		Where(clause.Eq{Column: idCol(database.USER_TABLE), Value: userID.String()}).
		Where(noSSOLink()).
		UpdateColumn("sso_id", subject)
	if res.Error != nil {
		return false, errs.Wrap(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// UnlinkPortalSSO removes the SSO subject of a company admin of the
// company when it is still subject. It reports whether it did.
func (r *User) UnlinkPortalSSO(ctx context.Context, companyID uuid.UUID, userID uuid.UUID, subject string) (bool, error) {
	if subject == "" {
		return false, nil
	}
	db := r.companyAdminsOf(r.DB.WithContext(ctx).Model(&database.User{}), companyID)
	res := db.
		Where(clause.Eq{Column: idCol(database.USER_TABLE), Value: userID.String()}).
		Where(clause.Eq{Column: col(database.USER_TABLE, "sso_id"), Value: subject}).
		UpdateColumn("sso_id", "")
	if res.Error != nil {
		return false, errs.Wrap(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// ClearCompanySSOLinks removes the SSO subject of every company admin of
// the company and returns the ids of the users that had one
func (r *User) ClearCompanySSOLinks(ctx context.Context, companyID uuid.UUID) ([]uuid.UUID, error) {
	ssoID := col(database.USER_TABLE, "sso_id")
	linked := clause.And(clause.Neq{Column: ssoID, Value: nil}, clause.Neq{Column: ssoID, Value: ""})
	var ids []uuid.UUID
	res := r.companyAdminsOf(selectColumns(r.DB.WithContext(ctx).Model(&database.User{}), selectCol(database.USER_TABLE, "id")), companyID).
		Where(linked).
		Scan(&ids)
	if res.Error != nil {
		return nil, errs.Wrap(res.Error)
	}
	res = r.companyAdminsOf(r.DB.WithContext(ctx).Model(&database.User{}), companyID).
		Where(linked).
		UpdateColumn("sso_id", "")
	if res.Error != nil {
		return nil, errs.Wrap(res.Error)
	}
	return ids, nil
}
