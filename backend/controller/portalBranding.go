package controller

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/service"
	"gorm.io/gorm"
)

// PortalBranding is the controller of the public portal branding routes.
// The company always comes from the portal host, never from the request.
type PortalBranding struct {
	Common
	BrandingService  *service.Branding
	PortalSSOService *service.PortalSSO
	// PortalAuthService finds the company of a signed in user on the shared
	// login host
	PortalAuthService *service.PortalAuth
}

// brandingCompany returns the company whose branding the request shows:
// the company of an own host; on the shared host the company of a valid
// full session of the request, nil (the global branding) without one. The
// request itself never names a company.
func (c *PortalBranding) brandingCompany(g *gin.Context, host service.PortalHost) (*uuid.UUID, error) {
	if !host.Shared {
		id := host.CompanyID
		return &id, nil
	}
	token, err := g.Cookie(service.PortalCookieName)
	if err != nil || token == "" || c.PortalAuthService == nil {
		return nil, nil
	}
	companyID, ok, err := c.PortalAuthService.SessionCompany(g.Request.Context(), token, service.PortalClient{
		IP:        g.ClientIP(),
		UserAgent: g.Request.UserAgent(),
		Host:      host,
	})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	return &companyID, nil
}

// portalBrandingAnswer is the answer of the public branding route
type portalBrandingAnswer struct {
	Title                string                           `json:"title"`
	AccentColor          *string                          `json:"accentColor"`
	PortalColor          *string                          `json:"portalColor"`
	HeaderLogo           string                           `json:"headerLogo"`
	LoginLogo            string                           `json:"loginLogo"`
	LoginSideImage       string                           `json:"loginSideImage"`
	LoginSideImageHidden bool                             `json:"loginSideImageHidden"`
	Display              map[string]model.BrandingDisplay `json:"display"`
	Version              string                           `json:"version"`
	SSO                  *model.PortalSSOLoginInfo        `json:"sso"`
	// SharedHost tells the page it is on the shared login host
	SharedHost bool `json:"sharedHost"`
}

// Get returns the branding of the company of the host and its SSO button.
// On the shared login host it is the global branding and the email first
// SSO button before sign in, and the branding of the company of the
// session after.
func (c *PortalBranding) Get(g *gin.Context) {
	host, ok := service.PortalHostFromContext(g.Request.Context())
	if !ok {
		c.Response.NotFound(g)
		return
	}
	companyID, err := c.brandingCompany(g, host)
	if err != nil {
		c.Logger.Errorw("failed to check the portal session for branding", "error", err)
		c.Response.ServerError(g)
		return
	}
	resolved, err := c.BrandingService.ResolvePortal(g.Request.Context(), companyID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.Response.NotFound(g)
			return
		}
		c.Logger.Errorw("failed to resolve the portal branding", "error", err)
		c.Response.ServerError(g)
		return
	}
	var info *model.PortalSSOLoginInfo
	if companyID == nil {
		info, err = c.PortalSSOService.SharedLoginInfo(g.Request.Context())
	} else {
		info, err = c.PortalSSOService.LoginInfo(g.Request.Context(), *companyID)
	}
	if err != nil {
		c.Logger.Errorw("failed to read the portal SSO config", "error", err)
		info = &model.PortalSSOLoginInfo{Label: model.PortalSSODefaultLabel}
	}
	c.Response.OK(g, &portalBrandingAnswer{
		Title:                resolved.Title,
		AccentColor:          resolved.AccentColor,
		PortalColor:          resolved.PortalColor,
		HeaderLogo:           resolved.HeaderLogo,
		LoginLogo:            resolved.LoginLogo,
		LoginSideImage:       resolved.LoginSideImage,
		LoginSideImageHidden: resolved.LoginSideImageHidden,
		Display:              resolved.Display,
		Version:              resolved.Version,
		SSO:                  info,
		SharedHost:           host.Shared,
	})
}

// Image streams the PNG a slot shows on the portal of the host company. A
// 404 tells the page to use the built in look.
func (c *PortalBranding) Image(g *gin.Context) {
	host, ok := service.PortalHostFromContext(g.Request.Context())
	if !ok {
		c.Response.NotFound(g)
		return
	}
	companyID, err := c.brandingCompany(g, host)
	if err != nil {
		c.Logger.Errorw("failed to check the portal session for branding", "error", err)
		c.Response.ServerError(g)
		return
	}
	content, found, err := c.BrandingService.PortalImage(g.Request.Context(), companyID, g.Param("slot"))
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		c.Logger.Errorw("failed to read a portal branding image", "error", err)
		c.Response.ServerError(g)
		return
	}
	if err != nil || !found {
		c.Response.NotFound(g)
		return
	}
	servePNG(g, content)
}

// servePNG answers a branding image that the browser must check again
// before use, with a 304 when its copy is current
func servePNG(g *gin.Context, content []byte) {
	etag := service.PortalImageETag(content)
	g.Header("Cache-Control", "no-cache")
	g.Header("X-Content-Type-Options", "nosniff")
	g.Header("ETag", etag)
	if etagMatches(g.GetHeader("If-None-Match"), etag) {
		g.Status(http.StatusNotModified)
		return
	}
	g.Data(http.StatusOK, "image/png", content)
}

// etagMatches reports whether an If-None-Match header names the tag
func etagMatches(header string, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimPrefix(strings.TrimSpace(part), "W/")
		if part == "*" || part == etag {
			return true
		}
	}
	return false
}

// setPortalBrandingTextRequest is the title, login colour (accentColor) and
// portal colour of a level, null or empty inherits
type setPortalBrandingTextRequest struct {
	Title       *string `json:"title"`
	AccentColor *string `json:"accentColor"`
	PortalColor *string `json:"portalColor"`
}

// setPortalSideImageRequest shows or hides the side image, null inherits
type setPortalSideImageRequest struct {
	Hidden *bool `json:"hidden"`
}

// emptyToNil makes a blank value inherit
func emptyToNil(v *string) *string {
	if v == nil || strings.TrimSpace(*v) == "" {
		return nil
	}
	return v
}

// portalBrandingCompany parses the company of a company route; the global
// routes have none
func (c *CompanyPortal) portalBrandingCompany(g *gin.Context, company bool) (*uuid.UUID, bool) {
	if !company {
		return nil, true
	}
	return c.parseUUIDParam(g, "id")
}

func (c *CompanyPortal) getBranding(g *gin.Context, company bool) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	companyID, ok := c.portalBrandingCompany(g, company)
	if !ok {
		return
	}
	view, err := c.BrandingService.GetPortal(g.Request.Context(), session, companyID)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	g.Header("Cache-Control", "no-store")
	c.Response.OK(g, view)
}

func (c *CompanyPortal) setBrandingText(g *gin.Context, company bool) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	companyID, ok := c.portalBrandingCompany(g, company)
	if !ok {
		return
	}
	var req setPortalBrandingTextRequest
	if ok := c.handleParseRequest(g, &req); !ok {
		return
	}
	view, err := c.BrandingService.SetPortalText(
		g.Request.Context(), session, companyID, emptyToNil(req.Title), emptyToNil(req.AccentColor), emptyToNil(req.PortalColor),
	)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, view)
}

func (c *CompanyPortal) getBrandingImage(g *gin.Context, company bool) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	companyID, ok := c.portalBrandingCompany(g, company)
	if !ok {
		return
	}
	content, found, err := c.BrandingService.GetPortalImage(g.Request.Context(), session, companyID, g.Param("slot"))
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	if !found {
		c.Response.NotFound(g)
		return
	}
	servePNG(g, content)
}

func (c *CompanyPortal) uploadBrandingImage(g *gin.Context, company bool) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	companyID, ok := c.portalBrandingCompany(g, company)
	if !ok {
		return
	}
	content, ok := readBrandingUpload(g, &c.Common)
	if !ok {
		return
	}
	err := c.BrandingService.SetPortalImage(g.Request.Context(), session, companyID, g.Param("slot"), content)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, gin.H{})
}

func (c *CompanyPortal) resetBrandingImage(g *gin.Context, company bool) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	companyID, ok := c.portalBrandingCompany(g, company)
	if !ok {
		return
	}
	err := c.BrandingService.ResetPortalImage(g.Request.Context(), session, companyID, g.Param("slot"))
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, gin.H{})
}

func (c *CompanyPortal) setBrandingDisplay(g *gin.Context, company bool, inherit bool) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	companyID, ok := c.portalBrandingCompany(g, company)
	if !ok {
		return
	}
	var display *service.BrandingDisplay
	if !inherit {
		var req service.BrandingDisplay
		if ok := c.handleParseRequest(g, &req); !ok {
			return
		}
		display = &req
	}
	err := c.BrandingService.SetPortalDisplay(g.Request.Context(), session, companyID, g.Param("slot"), display)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, gin.H{})
}

func (c *CompanyPortal) setBrandingSideImage(g *gin.Context, company bool) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	companyID, ok := c.portalBrandingCompany(g, company)
	if !ok {
		return
	}
	var req setPortalSideImageRequest
	if ok := c.handleParseRequest(g, &req); !ok {
		return
	}
	err := c.BrandingService.SetPortalSideImageHidden(g.Request.Context(), session, companyID, req.Hidden)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, gin.H{})
}

// GetGlobalBranding returns the global portal branding and what it shows
func (c *CompanyPortal) GetGlobalBranding(g *gin.Context) { c.getBranding(g, false) }

// SetGlobalBrandingText stores the global portal title and colours
func (c *CompanyPortal) SetGlobalBrandingText(g *gin.Context) { c.setBrandingText(g, false) }

// GetGlobalBrandingImage returns a global portal image for the preview
func (c *CompanyPortal) GetGlobalBrandingImage(g *gin.Context) { c.getBrandingImage(g, false) }

// UploadGlobalBrandingImage stores a global portal image
func (c *CompanyPortal) UploadGlobalBrandingImage(g *gin.Context) { c.uploadBrandingImage(g, false) }

// ResetGlobalBrandingImage removes a global portal image
func (c *CompanyPortal) ResetGlobalBrandingImage(g *gin.Context) { c.resetBrandingImage(g, false) }

// SetGlobalBrandingDisplay stores the display of a global portal slot
func (c *CompanyPortal) SetGlobalBrandingDisplay(g *gin.Context) {
	c.setBrandingDisplay(g, false, false)
}

// ResetGlobalBrandingDisplay makes the display of a global portal slot built in
func (c *CompanyPortal) ResetGlobalBrandingDisplay(g *gin.Context) {
	c.setBrandingDisplay(g, false, true)
}

// SetGlobalBrandingSideImage shows or hides the global portal side image
func (c *CompanyPortal) SetGlobalBrandingSideImage(g *gin.Context) { c.setBrandingSideImage(g, false) }

// GetCompanyBranding returns the portal branding of a company, what its
// portal shows and where each value comes from
func (c *CompanyPortal) GetCompanyBranding(g *gin.Context) { c.getBranding(g, true) }

// SetCompanyBrandingText stores the portal title and colours of a company
func (c *CompanyPortal) SetCompanyBrandingText(g *gin.Context) { c.setBrandingText(g, true) }

// GetCompanyBrandingImage returns the image a slot shows on the portal of a
// company, for the preview
func (c *CompanyPortal) GetCompanyBrandingImage(g *gin.Context) { c.getBrandingImage(g, true) }

// UploadCompanyBrandingImage stores a portal image of a company
func (c *CompanyPortal) UploadCompanyBrandingImage(g *gin.Context) { c.uploadBrandingImage(g, true) }

// ResetCompanyBrandingImage removes a portal image of a company
func (c *CompanyPortal) ResetCompanyBrandingImage(g *gin.Context) { c.resetBrandingImage(g, true) }

// SetCompanyBrandingDisplay stores the display of a portal slot of a company
func (c *CompanyPortal) SetCompanyBrandingDisplay(g *gin.Context) {
	c.setBrandingDisplay(g, true, false)
}

// ResetCompanyBrandingDisplay makes the display of a portal slot of a
// company inherit
func (c *CompanyPortal) ResetCompanyBrandingDisplay(g *gin.Context) {
	c.setBrandingDisplay(g, true, true)
}

// SetCompanyBrandingSideImage shows or hides the portal side image of a company
func (c *CompanyPortal) SetCompanyBrandingSideImage(g *gin.Context) { c.setBrandingSideImage(g, true) }
