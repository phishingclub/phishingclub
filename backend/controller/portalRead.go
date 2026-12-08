package controller

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/service"
	"github.com/phishingclub/phishingclub/vo"
	"gorm.io/gorm"
)

// portalPageMax is the largest page a portal list gives
const portalPageMax = 100

// PortalRead is the controller of the portal read routes: dashboard,
// campaigns, programs, recipients, groups and report downloads
type PortalRead struct {
	Common
	PortalService *service.Portal
}

// session returns the portal session the session handler checked
func (c *PortalRead) session(g *gin.Context) (*model.PortalSession, bool) {
	v, ok := g.Get(portalSessionKey)
	if ok {
		if ps, ok := v.(*model.PortalSession); ok && ps != nil && ps.User != nil {
			return ps, true
		}
	}
	c.Response.Unauthorized(g)
	return nil, false
}

// idParam reads a uuid path parameter, a bad one is not found
func (c *PortalRead) idParam(g *gin.Context, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(g.Param(name))
	if err != nil {
		c.Response.NotFound(g)
		return uuid.Nil, false
	}
	return id, true
}

// query reads the paging of a list, the page size capped
func (c *PortalRead) query(g *gin.Context) (*vo.QueryArgs, bool) {
	q, ok := c.handleQueryArgs(g)
	if !ok {
		return nil, false
	}
	if q.Limit > portalPageMax {
		q.Limit = portalPageMax
	}
	return q, true
}

// handle answers an error and returns false, or returns true for none
func (c *PortalRead) handle(g *gin.Context, err error) bool {
	if err == nil {
		return true
	}
	switch {
	case errors.Is(err, service.ErrPortalForbidden):
		c.Response.Forbidden(g)
	case errors.Is(err, service.ErrPortalReportBusy):
		c.Response.TooManyRequests(g, "A report is being generated, try again in a moment")
	case errors.Is(err, service.ErrPortalSessionRefused):
		c.Response.Unauthorized(g)
	case errors.Is(err, gorm.ErrRecordNotFound):
		c.Response.NotFound(g)
	case errors.As(err, &errs.ValidationError{}):
		c.Response.BadRequestMessage(g, "Invalid request")
	default:
		c.Logger.Errorw("portal read failed", "error", err)
		c.Response.ServerError(g)
	}
	return false
}

// Dashboard returns the start page data
func (c *PortalRead) Dashboard(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	out, err := c.PortalService.GetDashboard(g.Request.Context(), ps)
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// Campaigns lists the campaigns of a state
func (c *PortalRead) Campaigns(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	q, ok := c.query(g)
	if !ok {
		return
	}
	out, err := c.PortalService.ListCampaigns(g.Request.Context(), ps, g.Query("state"), q)
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// Campaign returns a campaign with its results
func (c *PortalRead) Campaign(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	out, err := c.PortalService.GetCampaign(g.Request.Context(), ps, id)
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// CampaignGroups returns the results of a campaign by group
func (c *PortalRead) CampaignGroups(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	out, err := c.PortalService.GetCampaignGroups(g.Request.Context(), ps, id, g.Query("by"))
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// CampaignRecipients lists the outcome of each person of a campaign
func (c *PortalRead) CampaignRecipients(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	q, ok := c.query(g)
	if !ok {
		return
	}
	out, err := c.PortalService.GetCampaignRecipients(g.Request.Context(), ps, id, q)
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// CampaignTimeline lists the events of a campaign
func (c *PortalRead) CampaignTimeline(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	q, ok := c.query(g)
	if !ok {
		return
	}
	out, err := c.PortalService.GetCampaignTimeline(g.Request.Context(), ps, id, q)
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// CampaignReport downloads the report PDF of a closed campaign
func (c *PortalRead) CampaignReport(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	pdf, filename, err := c.PortalService.GetCampaignReportPDF(g.Request.Context(), ps, id)
	if c.handle(g, err) {
		c.responseWithPDF(g, pdf, filename)
	}
}

// CampaignDetails returns the emails and phishing domains of a campaign
func (c *PortalRead) CampaignDetails(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	out, err := c.PortalService.GetCampaignDetails(g.Request.Context(), ps, id)
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// CampaignAllowListing returns the mail filter allow listing of a campaign
func (c *PortalRead) CampaignAllowListing(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	out, err := c.PortalService.GetCampaignAllowListing(g.Request.Context(), ps, id)
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// ProgramAllowListing returns the mail filter allow listing of a program
func (c *PortalRead) ProgramAllowListing(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	out, err := c.PortalService.GetProgramAllowListing(g.Request.Context(), ps, id)
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// portalPreviewCSP is the policy of a portal preview, the admin preview
// sandbox (adminPreviewCSP) that only the portal itself may frame. The
// sandbox gives the document an opaque origin, so its scripts can not read
// the portal cookie or call the portal API, while its own images, styles,
// fonts and scripts still load. allow-same-origin is deliberately absent.
const portalPreviewCSP = adminPreviewCSP + "; frame-ancestors 'self'"

// CampaignPreview returns the email or a page of a campaign as its own html
// document under the sandbox policy. The key is one the campaign details
// gave; the content is rendered on the server, never taken from the request.
func (c *PortalRead) CampaignPreview(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	body, err := c.PortalService.GetCampaignPreview(g.Request.Context(), ps, id, g.Param("key"))
	if !c.handle(g, err) {
		return
	}
	g.Header("Content-Security-Policy", portalPreviewCSP)
	g.Header("X-Frame-Options", "SAMEORIGIN")
	g.Header("Referrer-Policy", "no-referrer")
	g.Header("X-Content-Type-Options", "nosniff")
	g.Header("Cache-Control", "no-store")
	g.Data(http.StatusOK, "text/html; charset=utf-8", body)
}

// Programs lists the programs of a state
func (c *PortalRead) Programs(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	q, ok := c.query(g)
	if !ok {
		return
	}
	out, err := c.PortalService.ListPrograms(g.Request.Context(), ps, g.Query("state"), q)
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// Program returns a program with its results
func (c *PortalRead) Program(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	out, err := c.PortalService.GetProgram(g.Request.Context(), ps, id)
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// ProgramTimeline returns the counts of a program per day or week
func (c *PortalRead) ProgramTimeline(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	out, err := c.PortalService.GetProgramTimeline(g.Request.Context(), ps, id, g.Query("from"), g.Query("to"))
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// ProgramGroups returns the results of a program by group
func (c *PortalRead) ProgramGroups(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	out, err := c.PortalService.GetProgramGroups(g.Request.Context(), ps, id, g.Query("by"))
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// ProgramRecipients lists the people of a program with their counts
func (c *PortalRead) ProgramRecipients(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	q, ok := c.query(g)
	if !ok {
		return
	}
	out, err := c.PortalService.GetProgramRecipients(g.Request.Context(), ps, id, q)
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// ProgramRecipientSchedule returns the plan of one person of a program
func (c *PortalRead) ProgramRecipientSchedule(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	recipientID, ok := c.idParam(g, "recipientID")
	if !ok {
		return
	}
	out, err := c.PortalService.GetProgramRecipientSchedule(g.Request.Context(), ps, id, recipientID)
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// ProgramReport downloads the report PDF of a program
func (c *PortalRead) ProgramReport(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	pdf, filename, err := c.PortalService.GetProgramReportPDF(g.Request.Context(), ps, id)
	if c.handle(g, err) {
		c.responseWithPDF(g, pdf, filename)
	}
}

// Recipients lists the recipients of the company
func (c *PortalRead) Recipients(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	q, ok := c.query(g)
	if !ok {
		return
	}
	out, err := c.PortalService.ListRecipients(g.Request.Context(), ps, q)
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// Recipient returns a recipient with its groups
func (c *PortalRead) Recipient(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	out, err := c.PortalService.GetRecipient(g.Request.Context(), ps, id)
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// RecipientHistory lists the campaigns and programs a recipient was sent
func (c *PortalRead) RecipientHistory(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	q, ok := c.query(g)
	if !ok {
		return
	}
	out, err := c.PortalService.GetRecipientHistory(g.Request.Context(), ps, id, q)
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// Groups lists the recipient groups of the company
func (c *PortalRead) Groups(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	q, ok := c.query(g)
	if !ok {
		return
	}
	out, err := c.PortalService.ListGroups(g.Request.Context(), ps, q)
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// Group returns a recipient group
func (c *PortalRead) Group(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	out, err := c.PortalService.GetGroup(g.Request.Context(), ps, id)
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}

// GroupRecipients lists the members of a recipient group
func (c *PortalRead) GroupRecipients(g *gin.Context) {
	ps, ok := c.session(g)
	if !ok {
		return
	}
	id, ok := c.idParam(g, "id")
	if !ok {
		return
	}
	q, ok := c.query(g)
	if !ok {
		return
	}
	out, err := c.PortalService.GetGroupRecipients(g.Request.Context(), ps, id, q)
	if c.handle(g, err) {
		c.Response.OK(g, out)
	}
}
