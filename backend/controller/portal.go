package controller

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/password"
	"github.com/phishingclub/phishingclub/service"
	"gorm.io/gorm"
)

// portalSessionKey is the gin context key of the checked portal session. It
// differs from the admin session key, so no admin handler finds it.
const portalSessionKey = "portalSession"

// SetPortalSessionInGinContext puts the checked portal session in the context
func SetPortalSessionInGinContext(c *gin.Context, s *model.PortalSession) {
	c.Set(portalSessionKey, s)
}

// SetPortalCookie sets the portal session cookie: Secure, HttpOnly, path /,
// no domain and SameSite strict, as the __Host- prefix needs
func SetPortalCookie(g *gin.Context, token string) {
	http.SetCookie(g.Writer, &http.Cookie{
		Name:     service.PortalCookieName,
		Value:    token,
		Path:     "/",
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

// ClearPortalCookie removes the portal session cookie in the browser
func ClearPortalCookie(g *gin.Context) {
	http.SetCookie(g.Writer, &http.Cookie{
		Name:     service.PortalCookieName,
		Value:    "",
		Path:     "/",
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
	})
}

// Portal is the controller of the company portal login and session routes
type Portal struct {
	Common
	PortalAuthService *service.PortalAuth
}

// portalClient reads who sent the request and the portal host the dispatch
// found. Without a host it answers 404.
func (c *Portal) portalClient(g *gin.Context) (service.PortalClient, bool) {
	host, ok := service.PortalHostFromContext(g.Request.Context())
	if !ok {
		c.Response.NotFound(g)
		return service.PortalClient{}, false
	}
	return service.PortalClient{
		IP:          g.ClientIP(),
		UserAgent:   g.Request.UserAgent(),
		Host:        host,
		RequestHost: g.Request.Host,
	}, true
}

// portalSession returns the session the session handler checked
func (c *Portal) portalSession(g *gin.Context) (*model.PortalSession, bool) {
	v, ok := g.Get(portalSessionKey)
	if !ok {
		c.Response.Unauthorized(g)
		return nil, false
	}
	ps, ok := v.(*model.PortalSession)
	if !ok || ps == nil || ps.User == nil {
		c.Response.Unauthorized(g)
		return nil, false
	}
	return ps, true
}

func portalToken(g *gin.Context) string {
	token, err := g.Cookie(service.PortalCookieName)
	if err != nil {
		return ""
	}
	return token
}

// handlePortalError answers a portal error and returns false, or returns
// true for no error
func (c *Portal) handlePortalError(g *gin.Context, err error) bool {
	if err == nil {
		return true
	}
	switch {
	case errors.Is(err, service.ErrPortalSessionRefused):
		// the cookie is kept: it may hold a login step of another endpoint
		c.Response.Unauthorized(g)
	case errors.Is(err, service.ErrPortalInvalidCredentials),
		errors.Is(err, service.ErrPortalWrongCode),
		errors.Is(err, service.ErrPortalWrongPassword),
		errors.Is(err, service.ErrPortalPasswordRule),
		errors.Is(err, service.ErrPortalBadRequest),
		errors.Is(err, service.ErrPortalLastFactor),
		errors.Is(err, service.ErrPasskeyInvalid),
		errors.Is(err, service.ErrPasskeyHost),
		errors.Is(err, service.ErrPasskeyLimit):
		c.Response.BadRequestMessage(g, err.Error())
	case errors.Is(err, service.ErrPasskeyNotFound):
		c.Response.NotFound(g)
	case errors.Is(err, errs.ErrUserMFATooManyAttempts):
		c.Response.TooManyRequests(g, "Too many attempts, try again in a few minutes")
	case errors.Is(err, password.ErrBusy):
		c.Response.TooManyRequests(g, "Busy, try again in a moment")
	case errors.Is(err, gorm.ErrRecordNotFound):
		c.Response.NotFound(g)
	case errors.As(err, &errs.ValidationError{}):
		c.Response.BadRequestMessage(g, "Invalid request")
	default:
		c.Logger.Errorw("portal request failed", "error", err)
		c.Response.ServerError(g)
	}
	return false
}

type portalLoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// Login is the password step
func (c *Portal) Login(g *gin.Context) {
	client, ok := c.portalClient(g)
	if !ok {
		return
	}
	var req portalLoginRequest
	if !c.handleParseRequest(g, &req) {
		return
	}
	token, next, err := c.PortalAuthService.Login(g.Request.Context(), client, req.Username, req.Password, portalToken(g))
	if !c.handlePortalError(g, err) {
		return
	}
	SetPortalCookie(g, token)
	c.Response.OK(g, model.PortalLoginStep{Next: next})
}

type portalTOTPRequest struct {
	Code string `json:"code"`
}

// LoginTOTP is the TOTP step
func (c *Portal) LoginTOTP(g *gin.Context) {
	client, ok := c.portalClient(g)
	if !ok {
		return
	}
	var req portalTOTPRequest
	if !c.handleParseRequest(g, &req) {
		return
	}
	token, next, err := c.PortalAuthService.LoginTOTP(g.Request.Context(), client, portalToken(g), req.Code)
	if !c.handlePortalError(g, err) {
		return
	}
	SetPortalCookie(g, token)
	c.Response.OK(g, model.PortalLoginStep{Next: next})
}

// GetTOTPSetup shows the new TOTP secret of the setup step
func (c *Portal) GetTOTPSetup(g *gin.Context) {
	client, ok := c.portalClient(g)
	if !ok {
		return
	}
	setup, err := c.PortalAuthService.GetTOTPSetup(g.Request.Context(), client, portalToken(g))
	if !c.handlePortalError(g, err) {
		return
	}
	c.Response.OK(g, setup)
}

type portalCodeRequest struct {
	Code string `json:"code"`
}

// VerifyTOTPSetup checks the first code of the new TOTP secret
func (c *Portal) VerifyTOTPSetup(g *gin.Context) {
	client, ok := c.portalClient(g)
	if !ok {
		return
	}
	var req portalCodeRequest
	if !c.handleParseRequest(g, &req) {
		return
	}
	token, next, err := c.PortalAuthService.VerifyTOTPSetup(g.Request.Context(), client, portalToken(g), req.Code)
	if !c.handlePortalError(g, err) {
		return
	}
	SetPortalCookie(g, token)
	c.Response.OK(g, model.PortalLoginStep{Next: next})
}

type portalRenewRequest struct {
	Password string `json:"password"`
}

// RenewPassword sets the new password of the password renew step
func (c *Portal) RenewPassword(g *gin.Context) {
	client, ok := c.portalClient(g)
	if !ok {
		return
	}
	var req portalRenewRequest
	if !c.handleParseRequest(g, &req) {
		return
	}
	token, next, err := c.PortalAuthService.RenewPassword(g.Request.Context(), client, portalToken(g), req.Password)
	if !c.handlePortalError(g, err) {
		return
	}
	SetPortalCookie(g, token)
	c.Response.OK(g, model.PortalLoginStep{Next: next})
}

// CancelLogin ends a login step, so start over shows the sign in page of
// the host again
func (c *Portal) CancelLogin(g *gin.Context) {
	client, ok := c.portalClient(g)
	if !ok {
		return
	}
	err := c.PortalAuthService.CancelLogin(g.Request.Context(), portalToken(g), client)
	if !c.handlePortalError(g, err) {
		return
	}
	c.Response.OK(g, nil)
}

// Logout ends the session
func (c *Portal) Logout(g *gin.Context) {
	ps, ok := c.portalSession(g)
	if !ok {
		return
	}
	err := c.PortalAuthService.Logout(g.Request.Context(), ps)
	ClearPortalCookie(g)
	if !c.handlePortalError(g, err) {
		return
	}
	c.Response.OK(g, nil)
}

// Session returns the signed in user, the company name and the policy flags
func (c *Portal) Session(g *gin.Context) {
	ps, ok := c.portalSession(g)
	if !ok {
		return
	}
	info, err := c.PortalAuthService.SessionInfo(g.Request.Context(), ps)
	if !c.handlePortalError(g, err) {
		return
	}
	c.Response.OK(g, info)
}

type portalChangePasswordRequest struct {
	CurrentPassword string `json:"currentPassword"`
	NewPassword     string `json:"newPassword"`
}

// ChangePassword changes the password of the signed in user
func (c *Portal) ChangePassword(g *gin.Context) {
	ps, ok := c.portalSession(g)
	if !ok {
		return
	}
	var req portalChangePasswordRequest
	if !c.handleParseRequest(g, &req) {
		return
	}
	err := c.PortalAuthService.ChangePassword(g.Request.Context(), ps, req.CurrentPassword, req.NewPassword)
	if !c.handlePortalError(g, err) {
		return
	}
	c.Response.OK(g, nil)
}

// Sessions lists the sessions of the signed in user
func (c *Portal) Sessions(g *gin.Context) {
	ps, ok := c.portalSession(g)
	if !ok {
		return
	}
	queryArgs, ok := c.handleQueryArgs(g)
	if !ok {
		return
	}
	if queryArgs.Limit > 100 {
		queryArgs.Limit = 100
	}
	rows, err := c.PortalAuthService.ListSessions(g.Request.Context(), ps, queryArgs)
	if !c.handlePortalError(g, err) {
		return
	}
	c.Response.OK(g, rows)
}

// RevokeSession ends one session of the signed in user
func (c *Portal) RevokeSession(g *gin.Context) {
	ps, ok := c.portalSession(g)
	if !ok {
		return
	}
	id, err := uuid.Parse(g.Param("id"))
	if err != nil {
		c.Response.NotFound(g)
		return
	}
	err = c.PortalAuthService.RevokeSession(g.Request.Context(), ps, id)
	if !c.handlePortalError(g, err) {
		return
	}
	if id == ps.ID {
		ClearPortalCookie(g)
	}
	c.Response.OK(g, nil)
}

// portalSessionState is the answer of the public session state route
type portalSessionState struct {
	SignedIn bool `json:"signedIn"`
}

// SessionState tells the page whether the request holds a signed in
// session, so a signed out page needs no failed request to find out. It
// answers 200 with signedIn only, sets no cookie and extends no session.
func (c *Portal) SessionState(g *gin.Context) {
	client, ok := c.portalClient(g)
	if !ok {
		return
	}
	signedIn, err := c.PortalAuthService.SignedIn(g.Request.Context(), portalToken(g), client)
	if err != nil {
		c.Logger.Errorw("failed to check the portal session state", "error", err)
		c.Response.ServerError(g)
		return
	}
	c.Response.OK(g, &portalSessionState{SignedIn: signedIn})
}

type portalPasskeyRequest struct {
	Ceremony   string          `json:"ceremony"`
	Name       string          `json:"name"`
	Credential json.RawMessage `json:"credential"`
}

type portalPasswordRequest struct {
	Password string `json:"password"`
}

// LoginMFA tells the second factor step which methods it can use
func (c *Portal) LoginMFA(g *gin.Context) {
	client, ok := c.portalClient(g)
	if !ok {
		return
	}
	out, err := c.PortalAuthService.LoginMFAMethods(g.Request.Context(), client, portalToken(g))
	if !c.handlePortalError(g, err) {
		return
	}
	c.Response.OK(g, out)
}

// BeginLoginPasskey starts the passkey ceremony of the second factor step
func (c *Portal) BeginLoginPasskey(g *gin.Context) {
	client, ok := c.portalClient(g)
	if !ok {
		return
	}
	out, err := c.PortalAuthService.BeginLoginPasskey(g.Request.Context(), client, portalToken(g))
	if !c.handlePortalError(g, err) {
		return
	}
	c.Response.OK(g, out)
}

// LoginPasskey checks the passkey of the second factor step
func (c *Portal) LoginPasskey(g *gin.Context) {
	client, ok := c.portalClient(g)
	if !ok {
		return
	}
	var req portalPasskeyRequest
	if !c.handleParseRequest(g, &req) {
		return
	}
	token, next, err := c.PortalAuthService.LoginPasskey(g.Request.Context(), client, portalToken(g), req.Ceremony, req.Credential)
	if !c.handlePortalError(g, err) {
		return
	}
	SetPortalCookie(g, token)
	c.Response.OK(g, model.PortalLoginStep{Next: next})
}

// BeginSetupPasskey starts adding the first passkey in the setup step
func (c *Portal) BeginSetupPasskey(g *gin.Context) {
	client, ok := c.portalClient(g)
	if !ok {
		return
	}
	out, err := c.PortalAuthService.BeginSetupPasskey(g.Request.Context(), client, portalToken(g))
	if !c.handlePortalError(g, err) {
		return
	}
	c.Response.OK(g, out)
}

// FinishSetupPasskey stores the first passkey of the setup step
func (c *Portal) FinishSetupPasskey(g *gin.Context) {
	client, ok := c.portalClient(g)
	if !ok {
		return
	}
	var req portalPasskeyRequest
	if !c.handleParseRequest(g, &req) {
		return
	}
	token, next, err := c.PortalAuthService.FinishSetupPasskey(g.Request.Context(), client, portalToken(g), req.Ceremony, req.Name, req.Credential)
	if !c.handlePortalError(g, err) {
		return
	}
	SetPortalCookie(g, token)
	c.Response.OK(g, model.PortalLoginStep{Next: next})
}

// Passkeys lists the passkeys of the signed in user
func (c *Portal) Passkeys(g *gin.Context) {
	ps, ok := c.portalSession(g)
	if !ok {
		return
	}
	out, err := c.PortalAuthService.ListPasskeys(g.Request.Context(), ps)
	if !c.handlePortalError(g, err) {
		return
	}
	c.Response.OK(g, out)
}

// BeginAddPasskey checks the password and starts adding a passkey
func (c *Portal) BeginAddPasskey(g *gin.Context) {
	ps, ok := c.portalSession(g)
	if !ok {
		return
	}
	var req portalPasswordRequest
	if !c.handleParseRequest(g, &req) {
		return
	}
	out, err := c.PortalAuthService.BeginAddPasskey(g.Request.Context(), ps, g.Request.Host, req.Password)
	if !c.handlePortalError(g, err) {
		return
	}
	c.Response.OK(g, out)
}

// AddPasskey stores the new passkey
func (c *Portal) AddPasskey(g *gin.Context) {
	ps, ok := c.portalSession(g)
	if !ok {
		return
	}
	var req portalPasskeyRequest
	if !c.handleParseRequest(g, &req) {
		return
	}
	out, err := c.PortalAuthService.FinishAddPasskey(g.Request.Context(), ps, g.Request.Host, req.Ceremony, req.Name, req.Credential)
	if !c.handlePortalError(g, err) {
		return
	}
	c.Response.OK(g, out)
}

// RemovePasskey checks the password and removes one passkey
func (c *Portal) RemovePasskey(g *gin.Context) {
	ps, ok := c.portalSession(g)
	if !ok {
		return
	}
	id, err := uuid.Parse(g.Param("id"))
	if err != nil {
		c.Response.NotFound(g)
		return
	}
	// a missing or malformed body is an empty password, so an id of
	// another user is not found before the password is read
	var req portalPasswordRequest
	_ = g.ShouldBindJSON(&req)
	err = c.PortalAuthService.RemovePasskey(g.Request.Context(), ps, req.Password, id)
	if !c.handlePortalError(g, err) {
		return
	}
	c.Response.OK(g, nil)
}
