package model

import (
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/phishingclub/phishingclub/validate"
	"github.com/phishingclub/phishingclub/vo"
)

// Company is a company
type Company struct {
	ID        nullable.Nullable[uuid.UUID]            `json:"id"`
	CreatedAt *time.Time                              `json:"createdAt"`
	UpdatedAt *time.Time                              `json:"updatedAt"`
	Name      nullable.Nullable[vo.String64]          `json:"name"`
	Comment   nullable.Nullable[vo.OptionalString1MB] `json:"comment"`
	Color     nullable.Nullable[vo.OptionalHexColor]  `json:"color"`
	// AssetsKey is a read only slug naming the company asset folder. It is
	// generated server side and never written from client input.
	AssetsKey nullable.Nullable[vo.String64] `json:"assetsKey"`
	// DeletingAt is set while a delete of the company runs in the background.
	// It is read only.
	DeletingAt *time.Time `json:"deletingAt"`
	// DeleteFailure says why the delete of the company waits, kept in memory
	// until the delete goes on
	DeleteFailure string `json:"deleteFailure,omitempty"`
	// PortalState is the resolved portal state (on, off), filled in
	// the admin companies list only
	PortalState string `json:"portalState,omitempty"`
}

// Validate checks if the Company configuration with a valid state
func (c *Company) Validate() error {
	if err := validate.NullableFieldRequired("name", c.Name); err != nil {
		return err
	}
	return nil
}

// ToDBMap converts the fields that can be stored or updated to a map
// if the value is nullable and not set, it is not included
// if the value is nullable and set, it is included, if it is null, it is set to nil
func (c *Company) ToDBMap() map[string]any {
	m := map[string]any{}
	if c.Name.IsSpecified() {
		m["name"] = nil
		if name, err := c.Name.Get(); err == nil {
			m["name"] = name.String()
		}
	}
	if c.Comment.IsSpecified() {
		m["comment"] = nil
		if comment, err := c.Comment.Get(); err == nil {
			m["comment"] = comment.String()
		}
	}
	if c.Color.IsSpecified() {
		m["color"] = nil
		if color, err := c.Color.Get(); err == nil {
			m["color"] = color.String()
		}
	}
	return m
}
