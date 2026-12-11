package controller

import (
	"encoding/json"

	"github.com/gin-gonic/gin"
	"github.com/go-errors/errors"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/errs"
	"github.com/phishingclub/phishingclub/service"
	"github.com/phishingclub/phishingclub/vo"
)

// UserPasswordRequest is a request that confirms an action with the password
type UserPasswordRequest struct {
	Password string `json:"password"`
}

// UserPasskeyRegisterRequest is the browser answer of a passkey registration
type UserPasskeyRegisterRequest struct {
	Ceremony   string          `json:"ceremony"`
	Name       string          `json:"name"`
	Credential json.RawMessage `json:"credential"`
}

// handlePasskeyError answers the passkey errors and returns false, or
// returns true for no error
func (c *User) handlePasskeyError(g *gin.Context, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, errs.ErrAuthenticationFailed):
		c.Response.BadRequestMessage(g, "Incorrect password")
	case errors.Is(err, service.ErrPasskeyInvalid),
		errors.Is(err, service.ErrPasskeyHost),
		errors.Is(err, service.ErrPasskeyLimit):
		c.Response.BadRequestMessage(g, err.Error())
	case errors.Is(err, service.ErrPasskeyNotFound):
		c.Response.NotFound(g)
	default:
		return c.handleErrors(g, err)
	}
	return false
}

// parsePassword reads the password of a confirm request
func (c *User) parsePassword(g *gin.Context) (*vo.ReasonableLengthPassword, bool) {
	var req UserPasswordRequest
	if ok := c.handleParseRequest(g, &req); !ok {
		return nil, false
	}
	passwd, err := vo.NewReasonableLengthPassword(req.Password)
	if err != nil {
		// a password that breaks the rules can not be the right one
		c.Response.BadRequestMessage(g, "Incorrect password")
		return nil, false
	}
	return passwd, true
}

// ListPasskeys lists the passkeys of the signed in user
func (c *User) ListPasskeys(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	out, err := c.UserService.ListPasskeys(g.Request.Context(), session, g.Request.Host)
	if !c.handlePasskeyError(g, err) {
		return
	}
	c.Response.OK(g, out)
}

// BeginPasskeyRegister checks the password and starts adding a passkey
func (c *User) BeginPasskeyRegister(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	passwd, ok := c.parsePassword(g)
	if !ok {
		return
	}
	out, err := c.UserService.BeginPasskeyRegister(g.Request.Context(), session, passwd, g.Request.Host)
	if !c.handlePasskeyError(g, err) {
		return
	}
	c.Response.OK(g, out)
}

// FinishPasskeyRegister stores the new passkey
func (c *User) FinishPasskeyRegister(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	var req UserPasskeyRegisterRequest
	if ok := c.handleParseRequest(g, &req); !ok {
		return
	}
	out, err := c.UserService.FinishPasskeyRegister(g.Request.Context(), session, g.Request.Host, req.Ceremony, req.Name, req.Credential)
	if !c.handlePasskeyError(g, err) {
		return
	}
	c.Response.OK(g, out)
}

// RemovePasskey checks the password and removes one passkey
func (c *User) RemovePasskey(g *gin.Context) {
	session, _, ok := c.handleSession(g)
	if !ok {
		return
	}
	id, err := uuid.Parse(g.Param("id"))
	if err != nil {
		c.Response.NotFound(g)
		return
	}
	passwd, ok := c.parsePassword(g)
	if !ok {
		return
	}
	err = c.UserService.RemovePasskey(g.Request.Context(), session, passwd, id)
	if !c.handlePasskeyError(g, err) {
		return
	}
	c.Response.OK(g, gin.H{})
}
