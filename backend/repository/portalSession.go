package repository

import (
	"context"
	"time"

	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/utils"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// portalSessionAllowedColumns is the sort allowlist of the session list
var portalSessionAllowedColumns = assignTableToColumns(database.PORTAL_SESSION_TABLE, []string{
	"created_at",
	"last_seen_at",
})

// PortalSession is the repository of the portal sessions
type PortalSession struct {
	DB *gorm.DB
}

// IsPortalSessionSortColumn reports whether a session list may be sorted by
// the column
func IsPortalSessionSortColumn(name string) bool {
	_, ok := allowedColumn(portalSessionAllowedColumns, database.PORTAL_SESSION_TABLE, name)
	return ok
}

// Insert stores a session under the hash of its token
func (r *PortalSession) Insert(ctx context.Context, s *model.PortalSessionRow, tokenHash string) error {
	if tokenHash == "" {
		return errs.Wrap(errors.New("empty token hash"))
	}
	row := map[string]any{
		"id":           s.ID.String(),
		"created_at":   utils.RFC3339UTC(s.CreatedAt),
		"token_hash":   tokenHash,
		"stage":        s.Stage,
		"auth_method":  s.AuthMethod,
		"host":         s.Host,
		"company_id":   s.CompanyID.String(),
		"user_id":      s.UserID.String(),
		"ip_address":   s.IP,
		"user_agent":   s.UserAgent,
		"expires_at":   utils.RFC3339UTC(s.ExpiresAt),
		"max_age_at":   utils.RFC3339UTC(s.MaxAgeAt),
		"last_seen_at": utils.RFC3339UTC(s.LastSeenAt),
	}
	res := r.DB.WithContext(ctx).Model(&database.PortalSession{}).Create(row)
	return errs.Wrap(res.Error)
}

// active limits a query to sessions that are not idle or past max age
func (r *PortalSession) active(db *gorm.DB) *gorm.DB {
	now := utils.NowRFC3339UTC()
	return db.
		Where(clause.Gt{Column: col(database.PORTAL_SESSION_TABLE, "expires_at"), Value: now}).
		Where(clause.Gt{Column: col(database.PORTAL_SESSION_TABLE, "max_age_at"), Value: now})
}

// GetActiveByTokenHash returns the live session with the token hash, any
// stage, gorm.ErrRecordNotFound when there is none
func (r *PortalSession) GetActiveByTokenHash(ctx context.Context, tokenHash string) (*model.PortalSessionRow, error) {
	if tokenHash == "" {
		return nil, gorm.ErrRecordNotFound
	}
	var row database.PortalSession
	res := r.active(r.DB.WithContext(ctx)).
		Where(clause.Eq{Column: col(database.PORTAL_SESSION_TABLE, "token_hash"), Value: tokenHash}).
		First(&row)
	if res.Error != nil {
		return nil, res.Error
	}
	return toPortalSessionRow(&row), nil
}

// Touch moves the idle end of a session to expiresAt and its last use to
// now, only when the last use is older than PortalSessionExtendEvery, so a
// busy session is written at most once a minute
func (r *PortalSession) Touch(ctx context.Context, id uuid.UUID, now time.Time, expiresAt time.Time) error {
	res := r.DB.WithContext(ctx).
		Model(&database.PortalSession{}).
		Where(clause.Eq{Column: idCol(database.PORTAL_SESSION_TABLE), Value: id.String()}).
		Where(clause.Lte{
			Column: col(database.PORTAL_SESSION_TABLE, "last_seen_at"),
			Value:  utils.RFC3339UTC(now.Add(-model.PortalSessionExtendEvery)),
		}).
		Updates(map[string]any{
			"expires_at":   utils.RFC3339UTC(expiresAt),
			"last_seen_at": utils.RFC3339UTC(now),
		})
	return errs.Wrap(res.Error)
}

// SetStage moves a live login in progress to another step that ends at
// expiresAt
func (r *PortalSession) SetStage(ctx context.Context, id uuid.UUID, stage string, expiresAt time.Time) error {
	at := utils.RFC3339UTC(expiresAt)
	res := r.active(r.DB.WithContext(ctx).Model(&database.PortalSession{})).
		Where(clause.Eq{Column: idCol(database.PORTAL_SESSION_TABLE), Value: id.String()}).
		Updates(map[string]any{
			"stage":      stage,
			"expires_at": at,
			"max_age_at": at,
		})
	return errs.Wrap(res.Error)
}

// DeleteByID removes a session
func (r *PortalSession) DeleteByID(ctx context.Context, id uuid.UUID) error {
	res := r.DB.WithContext(ctx).
		Where(clause.Eq{Column: idCol(database.PORTAL_SESSION_TABLE), Value: id.String()}).
		Delete(&database.PortalSession{})
	return errs.Wrap(res.Error)
}

// DeleteByTokenHash removes the session with the token hash, any stage
func (r *PortalSession) DeleteByTokenHash(ctx context.Context, tokenHash string) error {
	if tokenHash == "" {
		return nil
	}
	res := r.DB.WithContext(ctx).
		Where(clause.Eq{Column: col(database.PORTAL_SESSION_TABLE, "token_hash"), Value: tokenHash}).
		Delete(&database.PortalSession{})
	return errs.Wrap(res.Error)
}

// DeleteFullByIDAndUserID removes a full session only when it belongs to
// the user and returns how many rows went
func (r *PortalSession) DeleteFullByIDAndUserID(ctx context.Context, id uuid.UUID, userID uuid.UUID) (int64, error) {
	res := r.DB.WithContext(ctx).
		Where(clause.Eq{Column: idCol(database.PORTAL_SESSION_TABLE), Value: id.String()}).
		Where(clause.Eq{Column: col(database.PORTAL_SESSION_TABLE, "user_id"), Value: userID.String()}).
		Where(clause.Eq{Column: col(database.PORTAL_SESSION_TABLE, "stage"), Value: model.PortalStageFull}).
		Delete(&database.PortalSession{})
	return res.RowsAffected, errs.Wrap(res.Error)
}

// DeleteByUserID removes every session of a user, any stage, except the
// one with the id except when it is not nil
func (r *PortalSession) DeleteByUserID(ctx context.Context, userID uuid.UUID, except *uuid.UUID) (int64, error) {
	q := r.DB.WithContext(ctx).
		Where(clause.Eq{Column: col(database.PORTAL_SESSION_TABLE, "user_id"), Value: userID.String()})
	if except != nil {
		q = q.Where(clause.Neq{Column: idCol(database.PORTAL_SESSION_TABLE), Value: except.String()})
	}
	res := q.Delete(&database.PortalSession{})
	return res.RowsAffected, errs.Wrap(res.Error)
}

// DeleteByCompanyID removes every session of a company, any stage
func (r *PortalSession) DeleteByCompanyID(ctx context.Context, companyID uuid.UUID) (int64, error) {
	res := r.DB.WithContext(ctx).
		Where(clause.Eq{Column: col(database.PORTAL_SESSION_TABLE, "company_id"), Value: companyID.String()}).
		Delete(&database.PortalSession{})
	return res.RowsAffected, errs.Wrap(res.Error)
}

// DeleteByCompanyIDAndAuthMethod removes every session of a company made
// with the sign in method, any stage
func (r *PortalSession) DeleteByCompanyIDAndAuthMethod(ctx context.Context, companyID uuid.UUID, authMethod string) (int64, error) {
	res := r.DB.WithContext(ctx).
		Where(clause.Eq{Column: col(database.PORTAL_SESSION_TABLE, "company_id"), Value: companyID.String()}).
		Where(clause.Eq{Column: col(database.PORTAL_SESSION_TABLE, "auth_method"), Value: authMethod}).
		Delete(&database.PortalSession{})
	return res.RowsAffected, errs.Wrap(res.Error)
}

// DeleteExpired removes the sessions that are idle or past max age
func (r *PortalSession) DeleteExpired(ctx context.Context) (int64, error) {
	now := utils.NowRFC3339UTC()
	res := r.DB.WithContext(ctx).
		Where(clause.Or(
			clause.Lte{Column: col(database.PORTAL_SESSION_TABLE, "expires_at"), Value: now},
			clause.Lte{Column: col(database.PORTAL_SESSION_TABLE, "max_age_at"), Value: now},
		)).
		Delete(&database.PortalSession{})
	return res.RowsAffected, errs.Wrap(res.Error)
}

// ListActiveFullByUserID lists the live full sessions of a user, paged.
// With no sort column the most recently used come first.
func (r *PortalSession) ListActiveFullByUserID(
	ctx context.Context,
	userID uuid.UUID,
	queryArgs *vo.QueryArgs,
) (*model.Result[model.PortalSessionRow], error) {
	result := model.NewEmptyResult[model.PortalSessionRow]()
	db := r.active(r.DB.WithContext(ctx)).
		Where(clause.Eq{Column: col(database.PORTAL_SESSION_TABLE, "user_id"), Value: userID.String()}).
		Where(clause.Eq{Column: col(database.PORTAL_SESSION_TABLE, "stage"), Value: model.PortalStageFull})
	q := vo.QueryArgs{}
	if queryArgs != nil {
		q = *queryArgs
	}
	// the session list has no search
	q.Search = ""
	sorted := q.OrderBy != ""
	db, err := useQuery(db, database.PORTAL_SESSION_TABLE, &q, portalSessionAllowedColumns...)
	if err != nil {
		return result, errs.Wrap(err)
	}
	if !sorted {
		db = db.Order(clause.OrderByColumn{Column: col(database.PORTAL_SESSION_TABLE, "last_seen_at"), Desc: true})
	}
	// a stable order between rows with the same time
	db = db.Order(clause.OrderByColumn{Column: idCol(database.PORTAL_SESSION_TABLE)})
	var rows []database.PortalSession
	if res := withPeek(db, &q).Find(&rows); res.Error != nil {
		return result, errs.Wrap(res.Error)
	}
	result.HasNextPage = trimPeek(&rows, &q)
	for i := range rows {
		result.Rows = append(result.Rows, toPortalSessionRow(&rows[i]))
	}
	return result, nil
}

func toPortalSessionRow(row *database.PortalSession) *model.PortalSessionRow {
	out := &model.PortalSessionRow{
		Stage:      row.Stage,
		AuthMethod: row.AuthMethod,
		Host:       row.Host,
		IP:         row.IPAddress,
		UserAgent:  row.UserAgent,
	}
	if row.ID != nil {
		out.ID = *row.ID
	}
	if row.CompanyID != nil {
		out.CompanyID = *row.CompanyID
	}
	if row.UserID != nil {
		out.UserID = *row.UserID
	}
	if row.CreatedAt != nil {
		out.CreatedAt = *row.CreatedAt
	}
	if row.ExpiresAt != nil {
		out.ExpiresAt = *row.ExpiresAt
	}
	if row.MaxAgeAt != nil {
		out.MaxAgeAt = *row.MaxAgeAt
	}
	if row.LastSeenAt != nil {
		out.LastSeenAt = *row.LastSeenAt
	}
	return out
}
