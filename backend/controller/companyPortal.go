package controller

import (
	"context"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/database"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/repository"
	"github.com/phishingclub/phishingclub/service"
)

// CompanyPortal is the admin side controller of the company portal: the
// global and company portal policy and branding, the login host check and
// the company admins. Every handler needs an administrator session.
type CompanyPortal struct {
	Common
	PortalPolicyService *service.PortalPolicy
	CompanyAdminService *service.CompanyAdmin
	PortalSSOService    *service.PortalSSO
	BrandingService     *service.Branding
}

// CompanyAdminColumnsMap is the sort allowlist of the company admin list
var CompanyAdminColumnsMap = map[string]string{
	"created_at": repository.ColumnRef(database.USER_TABLE, "created_at"),
	"updated_at": repository.ColumnRef(database.USER_TABLE, "updated_at"),
	"name":       repository.ColumnRef(database.USER_TABLE, "name"),
	"username":   repository.ColumnRef(database.USER_TABLE, "username"),
	"email":      repository.ColumnRef(database.USER_TABLE, "email"),
}

// upsertPortalPolicyRequest is the request body of the policy upsert, a
// null field is not set and is inherited. Enabled and DomainID are only
// taken for a company and are never inherited. AllowDenyIDs are the network
// filters, an empty list sets none.
type upsertPortalPolicyRequest struct {
	Enabled           *bool        `json:"enabled"`
	DomainID          *uuid.UUID   `json:"domainID"`
	UseSharedHost     *bool        `json:"useSharedHost"`
	ResultsDetail     *string      `json:"resultsDetail"`
	ShowUpcoming      *bool        `json:"showUpcoming"`
	ShowEventTimes    *bool        `json:"showEventTimes"`
	ShowEventClient   *bool        `json:"showEventClient"`
	ShowTestCampaigns *bool        `json:"showTestCampaigns"`
	CampaignDetails   *string      `json:"campaignDetails"`
	ViewPrograms      *bool        `json:"viewPrograms"`
	ViewRecipients    *bool        `json:"viewRecipients"`
	DownloadReports   *bool        `json:"downloadReports"`
	AllowListing      *bool        `json:"allowListing"`
	AllowDenyIDs      *[]uuid.UUID `json:"allowDenyIDs"`
}

// parseUUIDParam parses a uuid path param, a bad value is a 400
func (c *CompanyPortal) parseUUIDParam(g *gin.Context, name string) (*uuid.UUID, bool) {
	id, err := uuid.Parse(g.Param(name))
	if err != nil {
		c.Response.BadRequestMessage(g, errs.MsgFailedToParseUUID)
		return nil, false
	}
	return &id, true
}

// companyAndUser parses the company and the company admin from the path
func (c *CompanyPortal) companyAndUser(g *gin.Context) (*uuid.UUID, *uuid.UUID, bool) {
	companyID, ok := c.parseUUIDParam(g, "id")
	if !ok {
		return nil, nil, false
	}
	userID, ok := c.parseUUIDParam(g, "userID")
	if !ok {
		return nil, nil, false
	}
	return companyID, userID, true
}

func (c *CompanyPortal) getPolicy(g *gin.Context, companyID *uuid.UUID) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	view, err := c.PortalPolicyService.Get(g.Request.Context(), session, companyID)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, view)
}

func (c *CompanyPortal) upsertPolicy(g *gin.Context, companyID *uuid.UUID) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	var req upsertPortalPolicyRequest
	if ok := c.handleParseRequest(g, &req); !ok {
		return
	}
	view, err := c.PortalPolicyService.Upsert(
		g.Request.Context(),
		session,
		companyID,
		&model.CompanyPortalPolicy{
			Enabled:           req.Enabled,
			DomainID:          req.DomainID,
			UseSharedHost:     req.UseSharedHost,
			ResultsDetail:     req.ResultsDetail,
			ShowUpcoming:      req.ShowUpcoming,
			ShowEventTimes:    req.ShowEventTimes,
			ShowEventClient:   req.ShowEventClient,
			ShowTestCampaigns: req.ShowTestCampaigns,
			CampaignDetails:   req.CampaignDetails,
			ViewPrograms:      req.ViewPrograms,
			ViewRecipients:    req.ViewRecipients,
			DownloadReports:   req.DownloadReports,
			AllowListing:      req.AllowListing,
			AllowDenyIDs:      req.AllowDenyIDs,
		},
	)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, view)
}

func (c *CompanyPortal) deletePolicy(g *gin.Context, companyID *uuid.UUID) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	err := c.PortalPolicyService.Delete(g.Request.Context(), session, companyID)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, gin.H{})
}

// GetGlobalPolicy returns the stored global policy and its resolved values
func (c *CompanyPortal) GetGlobalPolicy(g *gin.Context) { c.getPolicy(g, nil) }

// UpsertGlobalPolicy stores the global policy
func (c *CompanyPortal) UpsertGlobalPolicy(g *gin.Context) { c.upsertPolicy(g, nil) }

// DeleteGlobalPolicy removes the global policy
func (c *CompanyPortal) DeleteGlobalPolicy(g *gin.Context) { c.deletePolicy(g, nil) }

// setSharedHostRequest is the shared login host, null removes it
type setSharedHostRequest struct {
	DomainID *uuid.UUID `json:"domainID"`
}

// SetSharedHost sets or removes the shared login host and answers the
// global policy view
func (c *CompanyPortal) SetSharedHost(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	var req setSharedHostRequest
	if ok := c.handleParseRequest(g, &req); !ok {
		return
	}
	view, err := c.PortalPolicyService.SetSharedHost(g.Request.Context(), session, req.DomainID)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, view)
}

// GetCompanyPolicy returns the stored policy of a company, the resolved
// values and their sources
func (c *CompanyPortal) GetCompanyPolicy(g *gin.Context) {
	companyID, ok := c.parseUUIDParam(g, "id")
	if !ok {
		return
	}
	c.getPolicy(g, companyID)
}

// UpsertCompanyPolicy stores the policy of a company
func (c *CompanyPortal) UpsertCompanyPolicy(g *gin.Context) {
	companyID, ok := c.parseUUIDParam(g, "id")
	if !ok {
		return
	}
	c.upsertPolicy(g, companyID)
}

// DeleteCompanyPolicy removes the policy of a company
func (c *CompanyPortal) DeleteCompanyPolicy(g *gin.Context) {
	companyID, ok := c.parseUUIDParam(g, "id")
	if !ok {
		return
	}
	c.deletePolicy(g, companyID)
}

// DomainCheck returns the shared registrable domain warning of a login host.
// The optional domainID query picks the domain, else the stored login host.
func (c *CompanyPortal) DomainCheck(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	companyID, ok := c.parseUUIDParam(g, "id")
	if !ok {
		return
	}
	var domainID *uuid.UUID
	if raw := g.Query("domainID"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			c.Response.BadRequestMessage(g, errs.MsgFailedToParseUUID)
			return
		}
		domainID = &id
	}
	check, err := c.PortalPolicyService.GetDomainCheck(g.Request.Context(), session, companyID, domainID)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, check)
}

// ListAdmins lists the company admins of a company, paged. A sort column
// that is not allowlisted is a 400.
func (c *CompanyPortal) ListAdmins(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	companyID, ok := c.parseUUIDParam(g, "id")
	if !ok {
		return
	}
	queryArgs, ok := c.handleQueryArgs(g)
	if !ok {
		return
	}
	if queryArgs.OrderBy != "" {
		if _, known := CompanyAdminColumnsMap[queryArgs.OrderBy]; !known {
			c.Response.BadRequestMessage(g, "unknown sort column")
			return
		}
	}
	queryArgs.DefaultSortBy("name")
	queryArgs.RemapOrderBy(CompanyAdminColumnsMap)
	admins, err := c.CompanyAdminService.List(g.Request.Context(), session, companyID, queryArgs)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, admins)
}

// GetAdmin returns one company admin
func (c *CompanyPortal) GetAdmin(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	companyID, userID, ok := c.companyAndUser(g)
	if !ok {
		return
	}
	admin, err := c.CompanyAdminService.Get(g.Request.Context(), session, companyID, userID)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, admin)
}

// CreateAdmin creates a company admin. A temporary password made by the
// server is in the answer this once.
func (c *CompanyPortal) CreateAdmin(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	companyID, ok := c.parseUUIDParam(g, "id")
	if !ok {
		return
	}
	var req service.CompanyAdminCreateRequest
	if ok := c.handleParseRequest(g, &req); !ok {
		return
	}
	id, temporaryPassword, err := c.CompanyAdminService.Create(g.Request.Context(), session, companyID, &req)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, gin.H{
		"id":                id.String(),
		"temporaryPassword": temporaryPassword,
	})
}

// UpdateAdmin changes the name, username and email of a company admin
func (c *CompanyPortal) UpdateAdmin(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	companyID, userID, ok := c.companyAndUser(g)
	if !ok {
		return
	}
	var req service.CompanyAdminUpdateRequest
	if ok := c.handleParseRequest(g, &req); !ok {
		return
	}
	err := c.CompanyAdminService.Update(g.Request.Context(), session, companyID, userID, &req)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, gin.H{})
}

// DeleteAdmin removes a company admin
func (c *CompanyPortal) DeleteAdmin(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	companyID, userID, ok := c.companyAndUser(g)
	if !ok {
		return
	}
	err := c.CompanyAdminService.Delete(g.Request.Context(), session, companyID, userID)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, gin.H{})
}

// ResetAdminPassword sets a temporary password. A password made by the
// server is in the answer this once.
func (c *CompanyPortal) ResetAdminPassword(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	companyID, userID, ok := c.companyAndUser(g)
	if !ok {
		return
	}
	var req service.CompanyAdminPasswordRequest
	if ok := c.handleParseOptionalRequest(g, &req); !ok {
		return
	}
	temporaryPassword, err := c.CompanyAdminService.ResetPassword(g.Request.Context(), session, companyID, userID, &req)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, gin.H{"temporaryPassword": temporaryPassword})
}

// ResetAdminTOTP removes the TOTP of a company admin
func (c *CompanyPortal) ResetAdminTOTP(g *gin.Context) {
	c.adminAction(g, c.CompanyAdminService.ResetTOTP)
}

// UnlockAdmin clears the lockout of a company admin
func (c *CompanyPortal) UnlockAdmin(g *gin.Context) {
	c.adminAction(g, c.CompanyAdminService.Unlock)
}

// ExpireAdminSessions ends the portal sessions of a company admin
func (c *CompanyPortal) ExpireAdminSessions(g *gin.Context) {
	c.adminAction(g, c.CompanyAdminService.ExpireSessions)
}

// UnlinkAdminSSO clears the SSO link of a company admin
func (c *CompanyPortal) UnlinkAdminSSO(g *gin.Context) {
	c.adminAction(g, c.CompanyAdminService.UnlinkSSO)
}

// adminAction runs an account action without a body on a company admin
func (c *CompanyPortal) adminAction(
	g *gin.Context,
	action func(ctx context.Context, session *model.Session, companyID *uuid.UUID, userID *uuid.UUID) error,
) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	companyID, userID, ok := c.companyAndUser(g)
	if !ok {
		return
	}
	err := action(g.Request.Context(), session, companyID, userID)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, gin.H{})
}

// GetAdminSessions lists the active portal sessions of a company admin
func (c *CompanyPortal) GetAdminSessions(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	if !c.handleGlobalAuthorization(g, session) {
		return
	}
	companyID, userID, ok := c.companyAndUser(g)
	if !ok {
		return
	}
	queryArgs, ok := c.handleQueryArgs(g)
	if !ok {
		return
	}
	// the store sorts its sessions itself
	queryArgs.OrderBy = ""
	sessions, err := c.CompanyAdminService.ListSessions(g.Request.Context(), session, companyID, userID, queryArgs)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, sessions)
}
