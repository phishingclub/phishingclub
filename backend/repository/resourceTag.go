package repository

import (
	"context"

	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The resource types that can be tagged, named as the installed resources
// name them.
const (
	TagResourcePage             = "page"
	TagResourceEmail            = "email"
	TagResourceCampaignTemplate = "campaigntemplate"
)

// taggedResource is the table of one resource type that can be tagged
type taggedResource struct {
	table string
	model any
}

// taggedResources is the fixed list of resource types that can be tagged. A
// type from a request only picks an entry here.
var taggedResources = map[string]taggedResource{
	TagResourcePage:             {database.PAGE_TABLE, &database.Page{}},
	TagResourceEmail:            {database.EMAIL_TABLE, &database.Email{}},
	TagResourceCampaignTemplate: {database.CAMPAIGN_TEMPLATE_TABLE, &database.CampaignTemplate{}},
}

// IsTagResource reports whether the resource type can be tagged
func IsTagResource(resourceType string) bool {
	_, ok := taggedResources[resourceType]
	return ok
}

// ResourceTag is the repository of the tags admins give resources
type ResourceTag struct {
	DB *gorm.DB
}

// Exists reports whether the entity of the type exists. An unknown type has
// no entities.
func (r *ResourceTag) Exists(ctx context.Context, resourceType string, id *uuid.UUID) (bool, error) {
	res, ok := taggedResources[resourceType]
	if !ok {
		return false, nil
	}
	var n int64
	err := r.DB.WithContext(ctx).Model(res.model).
		Where(clause.Eq{Column: col(res.table, "id"), Value: id}).
		Count(&n).Error
	return n > 0, err
}

// GetByResources returns the tags of the given entities of one type, sorted by tag.
func (r *ResourceTag) GetByResources(
	ctx context.Context, resourceType string, ids []*uuid.UUID,
) ([]*database.ResourceTag, error) {
	rows := []*database.ResourceTag{}
	if len(ids) == 0 {
		return rows, nil
	}
	err := r.DB.WithContext(ctx).
		Where(clause.Eq{Column: col(database.RESOURCE_TAG_TABLE, "resource_type"), Value: resourceType}).
		Where(clause.IN{Column: col(database.RESOURCE_TAG_TABLE, "resource_id"), Values: uuidValues(ids)}).
		Order(clause.OrderByColumn{Column: col(database.RESOURCE_TAG_TABLE, "tag")}).
		Find(&rows).Error
	return rows, err
}

// Replace swaps the tags of one entity for tags, in one transaction.
func (r *ResourceTag) Replace(ctx context.Context, resourceType string, id *uuid.UUID, tags []string) error {
	return r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := deleteResourceTagsTx(tx, resourceType, id)
		if err != nil || len(tags) == 0 {
			return err
		}
		rows := make([]*database.ResourceTag, 0, len(tags))
		for _, tag := range tags {
			rowID := uuid.New()
			rows = append(rows, &database.ResourceTag{
				ID: &rowID, CreatedAt: now(), ResourceType: resourceType, ResourceID: id, Tag: tag,
			})
		}
		return tx.Create(rows).Error
	})
}

// deleteResourceTagsTx removes the tags of one entity, inside the transaction
// that deletes the entity.
func deleteResourceTagsTx(tx *gorm.DB, resourceType string, id *uuid.UUID) error {
	return tx.
		Where(clause.Eq{Column: col(database.RESOURCE_TAG_TABLE, "resource_type"), Value: resourceType}).
		Where(clause.Eq{Column: col(database.RESOURCE_TAG_TABLE, "resource_id"), Value: id}).
		Delete(&database.ResourceTag{}).Error
}

// Names returns up to limit distinct tags of the entities of one type that the
// company context lists: the global ones and those of the company. The tags
// of deleted entities are left out.
func (r *ResourceTag) Names(
	ctx context.Context, resourceType string, companyID *uuid.UUID, limit int,
) ([]string, error) {
	names := []string{}
	res, ok := taggedResources[resourceType]
	if !ok {
		return names, nil
	}
	listed := withCompanyIncludingNullContext(
		r.DB.Session(&gorm.Session{NewDB: true}).Model(res.model).Select("?", col(res.table, "id")),
		companyID, res.table,
	)
	tag := col(database.RESOURCE_TAG_TABLE, "tag")
	err := r.DB.WithContext(ctx).
		Model(&database.ResourceTag{}).
		Distinct().
		Select("?", tag).
		Where(clause.Eq{Column: col(database.RESOURCE_TAG_TABLE, "resource_type"), Value: resourceType}).
		Where(clause.Expr{SQL: "? IN (?)", Vars: []any{col(database.RESOURCE_TAG_TABLE, "resource_id"), listed}}).
		Order(clause.OrderByColumn{Column: tag}).
		Limit(limit).
		Scan(&names).Error
	return names, err
}

// withTag keeps the rows of table that carry the tag of the query: given by an
// admin, or coming from the Bait Box package the row was installed from.
// resourceType is the resource type of the table. Without a tag the query is
// left as it is.
func withTag(db *gorm.DB, table, resourceType string, q *vo.QueryArgs) *gorm.DB {
	if q == nil || q.Tag == "" {
		return db
	}
	own := db.Session(&gorm.Session{NewDB: true}).
		Model(&database.ResourceTag{}).
		Select("?", col(database.RESOURCE_TAG_TABLE, "resource_id")).
		Where(clause.Eq{Column: col(database.RESOURCE_TAG_TABLE, "resource_type"), Value: resourceType}).
		Where(clause.Eq{Column: col(database.RESOURCE_TAG_TABLE, "tag"), Value: q.Tag})
	id := col(table, "id")
	return db.Where(clause.Or(
		clause.Expr{SQL: "? IN (?)", Vars: []any{id, own}},
		clause.Expr{SQL: "? IN (?)", Vars: []any{id, packageTagged(db, resourceType, q.Tag)}},
	))
}

// GetColors returns up to limit tag colors, sorted by tag.
func (r *ResourceTag) GetColors(ctx context.Context, limit int) ([]*database.TagColor, error) {
	rows := []*database.TagColor{}
	err := r.DB.WithContext(ctx).
		Order(clause.OrderByColumn{Column: col(database.TAG_COLOR_TABLE, "tag")}).
		Limit(limit).
		Find(&rows).Error
	return rows, err
}

// SetColor stores the color of a tag, in one transaction. An empty color
// removes it.
func (r *ResourceTag) SetColor(ctx context.Context, tag, color string) error {
	return r.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := tx.
			Where(clause.Eq{Column: col(database.TAG_COLOR_TABLE, "tag"), Value: tag}).
			Delete(&database.TagColor{}).Error
		if err != nil || color == "" {
			return err
		}
		id := uuid.New()
		return tx.Create(&database.TagColor{ID: &id, CreatedAt: now(), Tag: tag, Color: color}).Error
	})
}
