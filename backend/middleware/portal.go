package middleware

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/go-errors/errors"
	"github.com/phishingclub/phishingclub/api"
	"github.com/phishingclub/phishingclub/controller"
	"github.com/phishingclub/phishingclub/service"
	"go.uber.org/zap"
)

// PortalAPIPrefix is the path prefix of every portal API route
const PortalAPIPrefix = "/api/portal/"

// portal API routes that browsers open by navigation, which can not carry
// a header. They are GET only.
var portalNavigationPaths = map[string]bool{
	"/api/portal/v1/sso/login": true,
}

// the SSO callback of a company, /api/portal/v1/sso/callback/:companyID,
// is a browser navigation from the provider
const portalSSOCallbackPrefix = "/api/portal/v1/sso/callback/"

const portalBrandingImagePrefix = "/api/portal/v1/branding/image/"

// a campaign preview, /api/portal/v1/campaigns/:id/details/:key, opens in a
// frame or a new tab
const portalCampaignsPrefix = "/api/portal/v1/campaigns/"

// portalPreviewPath reports whether p is a campaign preview path
func portalPreviewPath(p string) bool {
	if !strings.HasPrefix(p, portalCampaignsPrefix) {
		return false
	}
	parts := strings.Split(p[len(portalCampaignsPrefix):], "/")
	return len(parts) == 3 && parts[0] != "" && parts[1] == "details" && parts[2] != ""
}

// PortalHeaders sets the headers every portal response carries. HSTS has no
// includeSubDomains, the operator may use the parent domain for other
// things.
func PortalHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Strict-Transport-Security", "max-age=31536000")
		c.Header("X-Robots-Tag", "noindex, nofollow")
		c.Header("X-Frame-Options", "DENY")
		c.Next()
	}
}

// portalRefuse ends a request the origin check refused
func portalRefuse(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
		"success": false,
		"data":    nil,
		"error":   "Forbidden",
	})
}

// oneSegmentAfter reports whether p is prefix followed by one non empty
// path segment
func oneSegmentAfter(p, prefix string) bool {
	return strings.HasPrefix(p, prefix) && len(p) > len(prefix) &&
		!strings.Contains(p[len(prefix):], "/")
}

// portalHeaderExempt reports whether a portal API request may come without
// the X-Portal header: a GET of a navigation route, the SSO callback, a
// campaign preview or a branding image. None of them changes anything but
// the SSO callback, which is bound to its login by state, nonce and PKCE.
func portalHeaderExempt(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	p := r.URL.Path
	if portalNavigationPaths[p] || portalPreviewPath(p) || oneSegmentAfter(p, portalSSOCallbackPrefix) {
		return true
	}
	return oneSegmentAfter(p, portalBrandingImagePrefix)
}

// normalHost lowercases a host and drops the default https port
func normalHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	return strings.TrimSuffix(h, ":443")
}

// portalSameOrigin reports whether the Origin of the request, or the
// Referer when there is no Origin, is https on the request host
func portalSameOrigin(r *http.Request) bool {
	want := normalHost(r.Host)
	if want == "" {
		return false
	}
	raw := r.Header.Get("Origin")
	isOrigin := raw != ""
	if !isOrigin {
		raw = r.Header.Get("Referer")
	}
	if raw == "" || raw == "null" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" {
		return false
	}
	if isOrigin && (u.Path != "" || u.RawQuery != "") {
		return false
	}
	return normalHost(u.Host) == want
}

// PortalOriginCheck refuses every request that is not a GET or HEAD unless
// its Origin, or Referer without Origin, is https on the request host, and
// every portal API request without the header X-Portal: 1, except the GET
// routes a browser opens by navigation. The header forces a CORS preflight,
// which the portal never answers.
func PortalOriginCheck() gin.HandlerFunc {
	return func(c *gin.Context) {
		r := c.Request
		if strings.HasPrefix(r.URL.Path, PortalAPIPrefix) && !portalHeaderExempt(r) &&
			r.Header.Get("X-Portal") != "1" {
			portalRefuse(c)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !portalSameOrigin(r) {
			portalRefuse(c)
			return
		}
		c.Next()
	}
}

// NewPortalSessionHandler lets a request through only with a full portal
// session that passes every check of service.PortalAuth.Authenticate, and
// puts it in the context. It reads only the portal cookie: the admin
// session cookie and the API key header are never looked at.
func NewPortalSessionHandler(
	auth *service.PortalAuth,
	responseHandler api.JSONResponseHandler,
	logger *zap.SugaredLogger,
) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		host, ok := service.PortalHostFromContext(c.Request.Context())
		if !ok {
			responseHandler.Unauthorized(c)
			return
		}
		token, err := c.Cookie(service.PortalCookieName)
		if err != nil || token == "" {
			responseHandler.Unauthorized(c)
			return
		}
		ps, err := auth.Authenticate(c.Request.Context(), token, service.PortalClient{
			IP:        c.ClientIP(),
			UserAgent: c.Request.UserAgent(),
			Host:      host,
		})
		// the cookie is kept on both answers, it may hold a login step in
		// progress. A failed check, such as a database error, is no sign out:
		// it answers 500 so the user is not sent to the login.
		if errors.Is(err, service.ErrPortalSessionRefused) {
			responseHandler.Unauthorized(c)
			return
		}
		if err != nil || ps == nil {
			logger.Errorw("failed to check a portal session", "error", err)
			responseHandler.ServerError(c)
			return
		}
		controller.SetPortalSessionInGinContext(c, ps)
		c.Next()
	}
}
