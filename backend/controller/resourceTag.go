package controller

import (
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/service"
)

// ResourceTag is the controller of the tags admins give resources
type ResourceTag struct {
	Common
	ResourceTagService *service.ResourceTag
}

// Get returns the tags of the entities named in the ids query, a comma
// separated list, by entity id.
func (c *ResourceTag) Get(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	ids := []*uuid.UUID{}
	for _, raw := range strings.Split(g.Query("ids"), ",") {
		if raw == "" {
			continue
		}
		id, err := uuid.Parse(raw)
		if err != nil {
			c.Response.BadRequestMessage(g, errs.MsgFailedToParseUUID)
			return
		}
		ids = append(ids, &id)
	}
	tags, err := c.ResourceTagService.Get(g.Request.Context(), session, g.Param("type"), ids)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, gin.H{"tags": tags})
}

// Names returns the tags in use on one resource type in the company context
func (c *ResourceTag) Names(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	names, err := c.ResourceTagService.Names(
		g.Request.Context(), session, g.Param("type"), companyIDFromRequestQuery(g),
	)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, gin.H{"names": names})
}

type setResourceTagsRequest struct {
	Tags []string `json:"tags"`
}

// Set replaces the tags of one entity
func (c *ResourceTag) Set(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	id, ok := c.handleParseIDParam(g)
	if !ok {
		return
	}
	var req setResourceTagsRequest
	if ok := c.handleParseRequest(g, &req); !ok {
		return
	}
	tags, err := c.ResourceTagService.Set(g.Request.Context(), session, g.Param("type"), id, req.Tags)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, gin.H{"tags": tags})
}

// Colors returns the colors admins picked for tags
func (c *ResourceTag) Colors(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	colors, err := c.ResourceTagService.Colors(g.Request.Context(), session)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, gin.H{"colors": colors})
}

type setTagColorRequest struct {
	Tag   string `json:"tag"`
	Color string `json:"color"`
}

// SetColor stores the color of a tag, an empty color removes it
func (c *ResourceTag) SetColor(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	var req setTagColorRequest
	if ok := c.handleParseRequest(g, &req); !ok {
		return
	}
	err := c.ResourceTagService.SetColor(g.Request.Context(), session, req.Tag, req.Color)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, gin.H{})
}
