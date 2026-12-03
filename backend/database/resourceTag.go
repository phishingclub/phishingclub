package database

import (
	"time"

	"github.com/google/uuid"
)

const (
	RESOURCE_TAG_TABLE = "resource_tags"
	TAG_COLOR_TABLE    = "tag_colors"
)

// ResourceTag is one tag an admin gave a campaign template, an email or a
// page. ResourceType names the kind with the names the installed resources
// use, and ResourceID is the id of the entity. The rows are deleted together
// with the entity.
type ResourceTag struct {
	ID           *uuid.UUID `gorm:"primary_key;not null;unique;type:uuid"`
	CreatedAt    *time.Time `gorm:"not null"`
	ResourceType string     `gorm:"not null;uniqueIndex:idx_resource_tag"`
	ResourceID   *uuid.UUID `gorm:"not null;type:uuid;uniqueIndex:idx_resource_tag"`
	Tag          string     `gorm:"not null;index;uniqueIndex:idx_resource_tag"`
}

func (ResourceTag) TableName() string { return RESOURCE_TAG_TABLE }

// TagColor is the color an admin picked for a tag, by tag name. It colors the
// tag wherever it shows, also a tag that comes from a Bait Box package, and
// wins over the color the Bait Box gives the tag. Color is a named color or a
// hex value like #1a2b3c.
type TagColor struct {
	ID        *uuid.UUID `gorm:"primary_key;not null;unique;type:uuid"`
	CreatedAt *time.Time `gorm:"not null"`
	Tag       string     `gorm:"not null;uniqueIndex"`
	Color     string     `gorm:"not null"`
}

func (TagColor) TableName() string { return TAG_COLOR_TABLE }
