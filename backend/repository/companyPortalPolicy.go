package repository

import (
	"context"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/utils"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// CompanyPortalPolicy is the repository for the company portal policy rows
type CompanyPortalPolicy struct {
	DB *gorm.DB
}

// GetByCompanyID returns the policy row of a company, or the global row when
// companyID is nil
func (r *CompanyPortalPolicy) GetByCompanyID(
	ctx context.Context,
	companyID *uuid.UUID,
) (*model.CompanyPortalPolicy, error) {
	var row database.CompanyPortalPolicy
	res := whereCompany(r.DB.WithContext(ctx), database.COMPANY_PORTAL_POLICY_TABLE, companyID).
		First(&row)
	if res.Error != nil {
		return nil, errs.Wrap(res.Error)
	}
	out := ToCompanyPortalPolicy(&row)
	if err := r.loadAllowDenyIDs(ctx, []*model.CompanyPortalPolicy{out}); err != nil {
		return nil, err
	}
	return out, nil
}

// GetByDomainID returns the company row that uses the domain as its login
// host
func (r *CompanyPortalPolicy) GetByDomainID(
	ctx context.Context,
	domainID *uuid.UUID,
) (*model.CompanyPortalPolicy, error) {
	var row database.CompanyPortalPolicy
	res := r.DB.WithContext(ctx).
		Where(clause.Eq{Column: col(database.COMPANY_PORTAL_POLICY_TABLE, "domain_id"), Value: domainID.String()}).
		First(&row)
	if res.Error != nil {
		return nil, errs.Wrap(res.Error)
	}
	out := ToCompanyPortalPolicy(&row)
	if err := r.loadAllowDenyIDs(ctx, []*model.CompanyPortalPolicy{out}); err != nil {
		return nil, err
	}
	return out, nil
}

// GetAllCompanyRows returns every company row. There is at most one row per
// company.
func (r *CompanyPortalPolicy) GetAllCompanyRows(ctx context.Context) ([]*model.CompanyPortalPolicy, error) {
	var rows []database.CompanyPortalPolicy
	res := r.DB.WithContext(ctx).
		Where(clause.Neq{Column: companyColumn(database.COMPANY_PORTAL_POLICY_TABLE), Value: nil}).
		Find(&rows)
	if res.Error != nil {
		return nil, errs.Wrap(res.Error)
	}
	out := make([]*model.CompanyPortalPolicy, 0, len(rows))
	for i := range rows {
		out = append(out, ToCompanyPortalPolicy(&rows[i]))
	}
	if err := r.loadAllowDenyIDs(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetByCompanyIDsWithGlobal returns the rows of the companies and the global
// row in one query
func (r *CompanyPortalPolicy) GetByCompanyIDsWithGlobal(
	ctx context.Context,
	companyIDs []*uuid.UUID,
) ([]*model.CompanyPortalPolicy, error) {
	column := companyColumn(database.COMPANY_PORTAL_POLICY_TABLE)
	cond := clause.Expression(clause.Eq{Column: column, Value: nil})
	if ids := uuidValues(companyIDs); len(ids) > 0 {
		cond = clause.Or(cond, clause.IN{Column: column, Values: ids})
	}
	var rows []database.CompanyPortalPolicy
	res := r.DB.WithContext(ctx).Where(cond).Find(&rows)
	if res.Error != nil {
		return nil, errs.Wrap(res.Error)
	}
	out := make([]*model.CompanyPortalPolicy, 0, len(rows))
	for i := range rows {
		out = append(out, ToCompanyPortalPolicy(&rows[i]))
	}
	if err := r.loadAllowDenyIDs(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// PortalLoginHostCompany is a company that uses a domain as its login host
type PortalLoginHostCompany struct {
	DomainID    uuid.UUID
	CompanyID   uuid.UUID
	CompanyName string
}

// GetLoginHostCompanies returns, by domain id, the company that uses each of
// the domains as its login host, in one query
func (r *CompanyPortalPolicy) GetLoginHostCompanies(
	ctx context.Context,
	domainIDs []*uuid.UUID,
) (map[uuid.UUID]PortalLoginHostCompany, error) {
	out := map[uuid.UUID]PortalLoginHostCompany{}
	ids := uuidValues(domainIDs)
	if len(ids) == 0 {
		return out, nil
	}
	pt := database.COMPANY_PORTAL_POLICY_TABLE
	ct := database.COMPANY_TABLE
	db := r.DB.WithContext(ctx).
		Model(&database.CompanyPortalPolicy{}).
		Joins(LeftJoinOn(pt, "company_id", ct, "id"))
	db = selectColumns(db,
		selectCol(pt, "domain_id"),
		selectCol(pt, "company_id"),
		selectColAs(ct, "name", "company_name"),
	).
		Where(clause.IN{Column: col(pt, "domain_id"), Values: ids}).
		Where(clause.Neq{Column: idCol(ct), Value: nil})
	var rows []PortalLoginHostCompany
	if res := db.Scan(&rows); res.Error != nil {
		return nil, errs.Wrap(res.Error)
	}
	for _, row := range rows {
		out[row.DomainID] = row
	}
	return out, nil
}

// Upsert stores the policy of a company, or the global row when companyID is
// nil, and returns the stored row. The row and its network filters are
// written in one transaction, so a reader never sees the filters set
// without their lists.
func (r *CompanyPortalPolicy) Upsert(
	ctx context.Context,
	companyID *uuid.UUID,
	policy *model.CompanyPortalPolicy,
) (*model.CompanyPortalPolicy, error) {
	row := policy.ToDBMap()
	var ids []uuid.UUID
	if policy.AllowDenyIDs != nil {
		ids = *policy.AllowDenyIDs
	}
	t := database.COMPANY_PORTAL_POLICY_TABLE
	err := r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		find := func() (*uuid.UUID, error) {
			var existing database.CompanyPortalPolicy
			res := whereCompany(tx, t, companyID).Limit(1).Find(&existing)
			if res.Error != nil {
				return nil, res.Error
			}
			return existing.ID, nil
		}
		update := func(id *uuid.UUID) error {
			AddUpdatedAt(row)
			return tx.Model(&database.CompanyPortalPolicy{}).
				Where(clause.Eq{Column: idCol(t), Value: id.String()}).
				Updates(row).Error
		}
		id, err := find()
		if err != nil {
			return err
		}
		if id != nil {
			if err := update(id); err != nil {
				return err
			}
			return replacePortalAllowDeniesTx(tx, id, ids)
		}
		insert := map[string]any{}
		for k, v := range row {
			insert[k] = v
		}
		newID := uuid.New()
		insert["id"] = newID
		// a NULL company_id is the global row
		insert["company_id"] = nil
		if companyID != nil {
			insert["company_id"] = companyID.String()
		}
		AddTimestamps(insert)
		// the insert runs in a savepoint, so a refusal by the unique index
		// leaves the transaction usable
		createErr := tx.Transaction(func(sp *gorm.DB) error {
			return sp.Model(&database.CompanyPortalPolicy{}).Create(insert).Error
		})
		if createErr == nil {
			return replacePortalAllowDeniesTx(tx, &newID, ids)
		}
		// another save made the row first, the unique index refused this
		// one, so it updates that row instead. A refusal of the domain
		// unique index is returned as is.
		id, err = find()
		if err != nil || id == nil {
			return createErr
		}
		if err := update(id); err != nil {
			return err
		}
		return replacePortalAllowDeniesTx(tx, id, ids)
	})
	if err != nil {
		return nil, errs.Wrap(err)
	}
	return r.GetByCompanyID(ctx, companyID)
}

// loadAllowDenyIDs fills the network filters of the rows that set them, in
// one query
func (r *CompanyPortalPolicy) loadAllowDenyIDs(ctx context.Context, rows []*model.CompanyPortalPolicy) error {
	byID := map[uuid.UUID]*model.CompanyPortalPolicy{}
	values := []any{}
	for _, row := range rows {
		if row == nil || row.ID == nil || row.AllowDenyIDs == nil {
			continue
		}
		byID[*row.ID] = row
		values = append(values, *row.ID)
	}
	if len(values) == 0 {
		return nil
	}
	t := database.COMPANY_PORTAL_POLICY_ALLOW_DENY_TABLE
	var links []database.CompanyPortalPolicyAllowDeny
	res := r.DB.WithContext(ctx).
		Where(clause.IN{Column: col(t, "portal_policy_id"), Values: values}).
		Order(clause.OrderByColumn{Column: col(t, "allow_deny_id")}).
		Find(&links)
	if res.Error != nil {
		return errs.Wrap(res.Error)
	}
	for _, link := range links {
		if link.PortalPolicyID == nil || link.AllowDenyID == nil {
			continue
		}
		if row, ok := byID[*link.PortalPolicyID]; ok {
			ids := append(*row.AllowDenyIDs, *link.AllowDenyID)
			row.AllowDenyIDs = &ids
		}
	}
	return nil
}

// replacePortalAllowDeniesTx sets the network filters of a policy row
// inside a transaction, no ids removes them all
func replacePortalAllowDeniesTx(tx *gorm.DB, policyID *uuid.UUID, ids []uuid.UUID) error {
	t := database.COMPANY_PORTAL_POLICY_ALLOW_DENY_TABLE
	res := tx.Where(clause.Eq{Column: col(t, "portal_policy_id"), Value: policyID.String()}).
		Delete(&database.CompanyPortalPolicyAllowDeny{})
	if res.Error != nil {
		return res.Error
	}
	if len(ids) == 0 {
		return nil
	}
	batch := make([]database.CompanyPortalPolicyAllowDeny, 0, len(ids))
	for i := range ids {
		id := ids[i]
		pid := *policyID
		batch = append(batch, database.CompanyPortalPolicyAllowDeny{PortalPolicyID: &pid, AllowDenyID: &id})
	}
	return tx.Create(&batch).Error
}

// PortalPolicyUser is a policy row that uses an allow deny list as a
// network filter: the company of the row and its name, a nil company is
// the global row
type PortalPolicyUser struct {
	CompanyID   *uuid.UUID
	CompanyName string
}

// GetUsingAllowDeny returns the policy rows that use an allow deny list as
// a network filter, the global row first and then by company name, in one
// query
func (r *CompanyPortalPolicy) GetUsingAllowDeny(ctx context.Context, allowDenyID *uuid.UUID) ([]PortalPolicyUser, error) {
	lt := database.COMPANY_PORTAL_POLICY_ALLOW_DENY_TABLE
	pt := database.COMPANY_PORTAL_POLICY_TABLE
	ct := database.COMPANY_TABLE
	db := r.DB.WithContext(ctx).
		Model(&database.CompanyPortalPolicyAllowDeny{}).
		Joins(LeftJoinOn(lt, "portal_policy_id", pt, "id")).
		Joins(LeftJoinOn(pt, "company_id", ct, "id"))
	db = selectColumns(db,
		selectCol(pt, "company_id"),
		selectColAs(ct, "name", "company_name"),
	).
		Where(clause.Eq{Column: col(lt, "allow_deny_id"), Value: allowDenyID.String()}).
		Where(clause.Neq{Column: idCol(pt), Value: nil}).
		Order(clause.OrderBy{Columns: []clause.OrderByColumn{
			{Column: col(ct, "name")},
		}})
	var rows []PortalPolicyUser
	if res := db.Scan(&rows); res.Error != nil {
		return nil, errs.Wrap(res.Error)
	}
	out := make([]PortalPolicyUser, 0, len(rows))
	for _, row := range rows {
		if row.CompanyID == nil {
			out = append([]PortalPolicyUser{row}, out...)
			continue
		}
		out = append(out, row)
	}
	return out, nil
}

// DeleteByCompanyID removes the policy of a company, or the global row when
// companyID is nil
func (r *CompanyPortalPolicy) DeleteByCompanyID(
	ctx context.Context,
	companyID *uuid.UUID,
) error {
	return errs.Wrap(r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var rows []database.CompanyPortalPolicy
		if res := whereCompany(tx, database.COMPANY_PORTAL_POLICY_TABLE, companyID).Find(&rows); res.Error != nil {
			return res.Error
		}
		for _, row := range rows {
			if row.ID == nil {
				continue
			}
			res := tx.Where(clause.Eq{Column: col(database.COMPANY_PORTAL_POLICY_ALLOW_DENY_TABLE, "portal_policy_id"), Value: row.ID.String()}).
				Delete(&database.CompanyPortalPolicyAllowDeny{})
			if res.Error != nil {
				return res.Error
			}
		}
		return whereCompany(tx, database.COMPANY_PORTAL_POLICY_TABLE, companyID).
			Delete(&database.CompanyPortalPolicy{}).Error
	}))
}

// SetSharedDomainID stores the shared login host on the global row, which
// is made when there is none. A nil id removes it.
func (r *CompanyPortalPolicy) SetSharedDomainID(ctx context.Context, domainID *uuid.UUID) error {
	var value any
	if domainID != nil {
		value = domainID.String()
	}
	db := r.DB.WithContext(ctx)
	global, err := r.GetByCompanyID(ctx, nil)
	switch {
	case err == nil:
		res := db.Model(&database.CompanyPortalPolicy{}).
			Where(clause.Eq{Column: idCol(database.COMPANY_PORTAL_POLICY_TABLE), Value: global.ID.String()}).
			Updates(map[string]any{"shared_domain_id": value, "updated_at": utils.NowRFC3339UTC()})
		return errs.Wrap(res.Error)
	case errors.Is(err, gorm.ErrRecordNotFound):
		insert := map[string]any{
			"id":               uuid.New(),
			"company_id":       nil,
			"shared_domain_id": value,
		}
		AddTimestamps(insert)
		if res := db.Model(&database.CompanyPortalPolicy{}).Create(insert); res.Error != nil {
			// another save made the global row first
			again, getErr := r.GetByCompanyID(ctx, nil)
			if getErr != nil {
				return errs.Wrap(res.Error)
			}
			res := db.Model(&database.CompanyPortalPolicy{}).
				Where(clause.Eq{Column: idCol(database.COMPANY_PORTAL_POLICY_TABLE), Value: again.ID.String()}).
				Updates(map[string]any{"shared_domain_id": value, "updated_at": utils.NowRFC3339UTC()})
			return errs.Wrap(res.Error)
		}
		return nil
	default:
		return err
	}
}

// CountUsingSharedHost counts the company rows that pick the shared login
// host
func (r *CompanyPortalPolicy) CountUsingSharedHost(ctx context.Context) (int64, error) {
	var n int64
	res := r.DB.WithContext(ctx).
		Model(&database.CompanyPortalPolicy{}).
		Where(clause.Neq{Column: companyColumn(database.COMPANY_PORTAL_POLICY_TABLE), Value: nil}).
		Where(clause.Eq{Column: col(database.COMPANY_PORTAL_POLICY_TABLE, "use_shared_host"), Value: true}).
		Count(&n)
	if res.Error != nil {
		return 0, errs.Wrap(res.Error)
	}
	return n, nil
}

// ToCompanyPortalPolicy maps a database row to the model
func ToCompanyPortalPolicy(row *database.CompanyPortalPolicy) *model.CompanyPortalPolicy {
	return &model.CompanyPortalPolicy{
		ID:                row.ID,
		CreatedAt:         row.CreatedAt,
		UpdatedAt:         row.UpdatedAt,
		CompanyID:         row.CompanyID,
		Enabled:           row.Enabled,
		DomainID:          row.DomainID,
		UseSharedHost:     row.UseSharedHost,
		SharedDomainID:    row.SharedDomainID,
		ResultsDetail:     row.ResultsDetail,
		ShowUpcoming:      row.ShowUpcoming,
		ShowEventTimes:    row.ShowEventTimes,
		ShowEventClient:   row.ShowEventClient,
		ShowTestCampaigns: row.ShowTestCampaigns,
		CampaignDetails:   row.CampaignDetails,
		ViewPrograms:      row.ViewPrograms,
		ViewRecipients:    row.ViewRecipients,
		DownloadReports:   row.DownloadReports,
		AllowListing:      row.AllowListing,
		AllowDenyIDs:      allowDenyIDsSet(row.AllowDenySet),
	}
}

// allowDenyIDsSet is an empty list, filled by loadAllowDenyIDs, for a row
// that sets its network filters, else nil
func allowDenyIDsSet(set *bool) *[]uuid.UUID {
	if set == nil || !*set {
		return nil
	}
	return &[]uuid.UUID{}
}
