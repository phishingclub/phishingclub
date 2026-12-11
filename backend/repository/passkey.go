package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Passkey is the repository of the WebAuthn credentials of users
type Passkey struct {
	DB *gorm.DB
}

func passkeyUserEq(userID uuid.UUID) clause.Expression {
	return clause.Eq{Column: col(database.PASSKEY_TABLE, "user_id"), Value: userID.String()}
}

func toPasskey(row *database.Passkey) *model.Passkey {
	out := &model.Passkey{
		Name:         row.Name,
		RPID:         row.RPID,
		CredentialID: row.CredentialID,
		Credential:   row.Credential,
		LastUsedAt:   row.LastUsedAt,
	}
	if row.ID != nil {
		out.ID = *row.ID
	}
	if row.UserID != nil {
		out.UserID = *row.UserID
	}
	if row.CreatedAt != nil {
		out.CreatedAt = *row.CreatedAt
	}
	return out
}

// ListByUserID returns the passkeys of a user, oldest first, at most
// model.PasskeyMaxPerUser
func (r *Passkey) ListByUserID(ctx context.Context, userID uuid.UUID) ([]*model.Passkey, error) {
	var rows []database.Passkey
	res := r.DB.WithContext(ctx).
		Where(passkeyUserEq(userID)).
		Order(clause.OrderByColumn{Column: col(database.PASSKEY_TABLE, "created_at")}).
		Limit(model.PasskeyMaxPerUser).
		Find(&rows)
	if res.Error != nil {
		return nil, errs.Wrap(res.Error)
	}
	out := make([]*model.Passkey, 0, len(rows))
	for i := range rows {
		out = append(out, toPasskey(&rows[i]))
	}
	return out, nil
}

// CountByUserID returns how many passkeys a user has
func (r *Passkey) CountByUserID(ctx context.Context, userID uuid.UUID) (int64, error) {
	var n int64
	res := r.DB.WithContext(ctx).
		Model(&database.Passkey{}).
		Where(passkeyUserEq(userID)).
		Count(&n)
	return n, errs.Wrap(res.Error)
}

// CountByUserIDs returns the passkey count of each of the users that has one
func (r *Passkey) CountByUserIDs(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]int, error) {
	out := map[uuid.UUID]int{}
	if len(userIDs) == 0 {
		return out, nil
	}
	values := make([]any, 0, len(userIDs))
	for _, id := range userIDs {
		values = append(values, id.String())
	}
	// a user has at most model.PasskeyMaxPerUser rows, so the ids are
	// counted here
	var ids []uuid.UUID
	res := selectColumns(r.DB.WithContext(ctx).Model(&database.Passkey{}),
		selectCol(database.PASSKEY_TABLE, "user_id"),
	).
		Where(clause.IN{Column: col(database.PASSKEY_TABLE, "user_id"), Values: values}).
		Scan(&ids)
	if res.Error != nil {
		return nil, errs.Wrap(res.Error)
	}
	for _, id := range ids {
		out[id]++
	}
	return out, nil
}

// Insert stores a new passkey
func (r *Passkey) Insert(ctx context.Context, p *model.Passkey) error {
	now := time.Now().UTC()
	id := p.ID
	userID := p.UserID
	row := &database.Passkey{
		ID:           &id,
		CreatedAt:    &now,
		UpdatedAt:    &now,
		UserID:       &userID,
		Name:         p.Name,
		RPID:         p.RPID,
		CredentialID: p.CredentialID,
		Credential:   p.Credential,
	}
	res := r.DB.WithContext(ctx).Create(row)
	if res.Error != nil {
		return errs.Wrap(res.Error)
	}
	p.CreatedAt = now
	return nil
}

// UpdateAfterLogin stores the credential record a login changed, its sign
// count and flags, and the time of use. It changes nothing when the passkey
// was removed meanwhile and reports whether it changed the row.
func (r *Passkey) UpdateAfterLogin(ctx context.Context, id uuid.UUID, userID uuid.UUID, credential string, now time.Time) (bool, error) {
	res := r.DB.WithContext(ctx).
		Model(&database.Passkey{}).
		Where(clause.Eq{Column: idCol(database.PASSKEY_TABLE), Value: id.String()}).
		Where(passkeyUserEq(userID)).
		Updates(map[string]any{
			"credential":   credential,
			"last_used_at": now,
			"updated_at":   now,
		})
	if res.Error != nil {
		return false, errs.Wrap(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// DeleteByID removes one passkey of the user and reports whether there was one
func (r *Passkey) DeleteByID(ctx context.Context, userID uuid.UUID, id uuid.UUID) (bool, error) {
	res := r.DB.WithContext(ctx).
		Where(clause.Eq{Column: idCol(database.PASSKEY_TABLE), Value: id.String()}).
		Where(passkeyUserEq(userID)).
		Delete(&database.Passkey{})
	if res.Error != nil {
		return false, errs.Wrap(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// DeleteByUserID removes every passkey of a user
func (r *Passkey) DeleteByUserID(ctx context.Context, userID uuid.UUID) (int64, error) {
	res := r.DB.WithContext(ctx).
		Where(passkeyUserEq(userID)).
		Delete(&database.Passkey{})
	return res.RowsAffected, errs.Wrap(res.Error)
}
