package controller

import (
	"net/http"
	"net/url"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/service"
)

// portal pages the SSO callback sends the browser to
const (
	portalLoginPage     = "/login/"
	portalDashboardPage = "/dashboard/"
)

// PortalSSO is the controller of the portal SSO login and callback
type PortalSSO struct {
	Common
	PortalSSOService *service.PortalSSO
}

// setPortalSSOCookie sets the SSO login cookie. SameSite lax, so the
// browser sends it on the redirect back from the provider.
func setPortalSSOCookie(g *gin.Context, value string) {
	http.SetCookie(g.Writer, &http.Cookie{
		Name:     service.PortalSSOCookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   int(service.PortalSSOCookieLife / time.Second),
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// clearPortalSSOCookie removes the SSO login cookie
func clearPortalSSOCookie(g *gin.Context) {
	http.SetCookie(g.Writer, &http.Cookie{
		Name:     service.PortalSSOCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// redirectSSOError sends the browser to the login page with a reason code
func redirectSSOError(g *gin.Context, reason string) {
	q := url.Values{}
	q.Set("ssoError", reason)
	g.Redirect(http.StatusSeeOther, portalLoginPage+"?"+q.Encode())
}

// portalSSODiscoverRequest is the email typed on the shared login page
type portalSSODiscoverRequest struct {
	Email string `json:"email"`
}

// Discover tells, on the shared login host, whether the email signs in
// with SSO and where the login starts
func (c *PortalSSO) Discover(g *gin.Context) {
	g.Header("Cache-Control", "no-store")
	host, ok := service.PortalHostFromContext(g.Request.Context())
	if !ok || !host.Shared {
		c.Response.NotFound(g)
		return
	}
	var req portalSSODiscoverRequest
	if err := g.ShouldBindJSON(&req); err != nil {
		c.Response.BadRequestMessage(g, "Invalid request")
		return
	}
	out, err := c.PortalSSOService.Discover(g.Request.Context(), host, req.Email)
	if err != nil {
		c.Logger.Errorw("failed to discover portal SSO", "error", err)
		c.Response.ServerError(g)
		return
	}
	c.Response.OK(g, out)
}

// Login starts an SSO login: it sets the SSO cookie and redirects to the
// provider of the company of the host, or on the shared host of the
// company the email domain in the query picks
func (c *PortalSSO) Login(g *gin.Context) {
	g.Header("Cache-Control", "no-store")
	host, ok := service.PortalHostFromContext(g.Request.Context())
	if !ok {
		c.Response.NotFound(g)
		return
	}
	authURL, cookie, err := c.PortalSSOService.StartLogin(g.Request.Context(), host, g.Query("domain"))
	if err != nil {
		clearPortalSSOCookie(g)
		redirectSSOError(g, service.PortalSSOReason(err))
		return
	}
	setPortalSSOCookie(g, cookie)
	g.Redirect(http.StatusSeeOther, authURL)
}

// Callback finishes an SSO login. The SSO cookie is cleared on every
// outcome.
func (c *PortalSSO) Callback(g *gin.Context) {
	g.Header("Cache-Control", "no-store")
	host, ok := service.PortalHostFromContext(g.Request.Context())
	if !ok {
		c.Response.NotFound(g)
		return
	}
	cookie, _ := g.Cookie(service.PortalSSOCookieName)
	clearPortalSSOCookie(g)
	token, next, err := c.PortalSSOService.Callback(g.Request.Context(), service.PortalClient{
		IP:        g.ClientIP(),
		UserAgent: g.Request.UserAgent(),
		Host:      host,
	}, service.PortalSSOCallback{
		CompanyID:     g.Param("companyID"),
		Cookie:        cookie,
		State:         g.Query("state"),
		Code:          g.Query("code"),
		ProviderError: g.Query("error"),
		Issuer:        g.Query("iss"),
		OldToken:      portalToken(g),
	})
	if err != nil {
		redirectSSOError(g, service.PortalSSOReason(err))
		return
	}
	SetPortalCookie(g, token)
	switch next {
	case model.PortalStageTOTP, model.PortalStageTOTPSetup:
		g.Redirect(http.StatusSeeOther, portalLoginPage+"?step="+next)
	default:
		g.Redirect(http.StatusSeeOther, portalDashboardPage)
	}
}

// upsertPortalSSORequest is the body of the SSO config save. A blank
// clientSecret keeps the stored one while the provider and client stay the
// same; clearClientSecret removes it.
type upsertPortalSSORequest struct {
	Enabled      bool   `json:"enabled"`
	Preset       string `json:"preset"`
	IssuerURL    string `json:"issuerURL"`
	TenantID     string `json:"tenantID"`
	ClientID     string `json:"clientID"`
	ClientSecret string `json:"clientSecret"`
	// ClearClientSecret removes the stored secret, for a public client
	ClearClientSecret bool   `json:"clearClientSecret"`
	Scopes            string `json:"scopes"`
	ACRValues         string `json:"acrValues"`
	ButtonLabel       string `json:"buttonLabel"`
	SSOOnly           bool   `json:"ssoOnly"`
	SSORequireTOTP    bool   `json:"ssoRequireTOTP"`
	// EmailDomains pick the company on the shared login host
	EmailDomains []string `json:"emailDomains"`
}

// GetSSO returns the SSO config of a company, the secret left out
func (c *CompanyPortal) GetSSO(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	companyID, ok := c.parseUUIDParam(g, "id")
	if !ok {
		return
	}
	view, err := c.PortalSSOService.Get(g.Request.Context(), session, companyID)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, view)
}

// UpsertSSO stores the SSO config of a company
func (c *CompanyPortal) UpsertSSO(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	companyID, ok := c.parseUUIDParam(g, "id")
	if !ok {
		return
	}
	var req upsertPortalSSORequest
	if ok := c.handleParseRequest(g, &req); !ok {
		return
	}
	view, err := c.PortalSSOService.Upsert(g.Request.Context(), session, companyID, &model.CompanyPortalSSO{
		Enabled:           req.Enabled,
		Preset:            req.Preset,
		IssuerURL:         req.IssuerURL,
		TenantID:          req.TenantID,
		ClientID:          req.ClientID,
		ClientSecret:      req.ClientSecret,
		ClearClientSecret: req.ClearClientSecret,
		Scopes:            req.Scopes,
		ACRValues:         req.ACRValues,
		ButtonLabel:       req.ButtonLabel,
		SSOOnly:           req.SSOOnly,
		SSORequireTOTP:    req.SSORequireTOTP,
		EmailDomains:      req.EmailDomains,
	})
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, view)
}

// DeleteSSO removes the SSO config of a company
func (c *CompanyPortal) DeleteSSO(g *gin.Context) {
	c.companySSOAction(g, func(g *gin.Context, session *model.Session, companyID *uuid.UUID) (any, error) {
		return gin.H{}, c.PortalSSOService.Delete(g.Request.Context(), session, companyID)
	})
}

// TestSSO runs discovery against the stored SSO config of a company
func (c *CompanyPortal) TestSSO(g *gin.Context) {
	c.companySSOAction(g, func(g *gin.Context, session *model.Session, companyID *uuid.UUID) (any, error) {
		return c.PortalSSOService.Test(g.Request.Context(), session, companyID)
	})
}

func (c *CompanyPortal) companySSOAction(
	g *gin.Context,
	action func(g *gin.Context, session *model.Session, companyID *uuid.UUID) (any, error),
) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	companyID, ok := c.parseUUIDParam(g, "id")
	if !ok {
		return
	}
	out, err := action(g, session, companyID)
	if ok := c.handleErrors(g, err); !ok {
		return
	}
	c.Response.OK(g, out)
}
