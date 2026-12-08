package middleware

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/phishingclub/phishingclub/api"
	"github.com/phishingclub/phishingclub/controller"
	"github.com/phishingclub/phishingclub/data"
	"github.com/phishingclub/phishingclub/model"
	"github.com/phishingclub/phishingclub/service"
	"go.uber.org/zap"
)

// NewSoftSessionHandler is like NewSessionHandler but returns 404 on auth failure
// instead of 401, so unauthenticated requests are indistinguishable from missing resources.
func NewSoftSessionHandler(
	sessionService *service.Session,
	userService *service.User,
	logger *zap.SugaredLogger,
) gin.HandlerFunc {
	return func(c *gin.Context) {
		refuse := func(c *gin.Context) {
			c.Header("Cache-Control", "no-store")
			c.AbortWithStatus(http.StatusNotFound)
		}
		isValidAPISession := handleAPISession(c, userService, logger, refuse)
		if isValidAPISession {
			return
		}
		s, err := sessionService.GetAndExtendSession(c)
		if err != nil {
			refuse(c)
			return
		}
		if s.User == nil {
			refuse(c)
			return
		}
		if !adminRoleAllowed(s, logger) {
			refuse(c)
			return
		}
		controller.SetSessionInGinContext(c, s)
		c.Next()
	}
}

// adminRoleAllowed is the role gate of the administration server: only a
// session whose user has the super administrator or system role passes. A
// company admin, an unknown role or a role that is not loaded is refused.
func adminRoleAllowed(s *model.Session, logger *zap.SugaredLogger) bool {
	if s != nil && model.IsAdminServerUser(s.User) {
		return true
	}
	logger.Debugw("refused a session without an administration role on the admin server")
	return false
}

// NewSessionHandler creates a middleware that authenticates the user
// by checking it has a session, and if it does, it extends the session and puts
// the user and the session in the gin context.
// if the user does not have a session or must renew password, it returns an unauthorized response.
// if the request contains a valid user API key, the entire session handling is skipped
func NewSessionHandler(
	sessionService *service.Session,
	userService *service.User,
	responseHandler api.JSONResponseHandler,
	logger *zap.SugaredLogger,
) gin.HandlerFunc {
	return func(c *gin.Context) {
		isValidAPISession := handleAPISession(c, userService, logger, responseHandler.Unauthorized)
		if isValidAPISession {
			return
		}
		s, err := sessionService.GetAndExtendSession(c)
		if err != nil {
			// errors are logged in service
			_ = err
			responseHandler.Unauthorized(c)
			return
		}
		user := s.User
		if user == nil {
			logger.Error("user not found in session")
			responseHandler.Unauthorized(c)
			return
		}
		if !adminRoleAllowed(s, logger) {
			responseHandler.Unauthorized(c)
			return
		}
		controller.SetSessionInGinContext(c, s)
		c.Next()
	}
}

// handleAPISession handles if there is a API token in the request header
// returns true if the request was handled: a valid API session request, or a
// key of a user without an administration role, which refuse answered
func handleAPISession(
	c *gin.Context,
	userService *service.User,
	logger *zap.SugaredLogger,
	refuse func(*gin.Context),
) bool {
	if headerAPIKey := c.Request.Header.Get(data.APIHeaderKey); len(headerAPIKey) > 0 {
		// to check API apiUsers in constant time, we have to retrieve them all
		// hash them all and constant time check.
		apiUsers, err := userService.GetAllAPIKeysSHA256(c)
		if err != nil {
			logger.Error("failed to get all api key hashes")
			// responseHandler.BadRequest(c)
			return false
		}
		incomingHash := sha256.Sum256([]byte(headerAPIKey))
		found := false
		// compare each key using constant-time comparison to avoid hash timing leaks.
		// early exit via break is acceptable here because the key slice is derived from
		// a go map, which randomizes iteration order on every call, an attacker cannot
		// correlate iteration count to a stable key position across requests.
		var rApiUser *model.APIUser
		for _, apiUser := range apiUsers {
			if subtle.ConstantTimeCompare(incomingHash[:], apiUser.APIKeyHash[:]) == 1 {
				found = true
				rApiUser = apiUser
				break
			}
		}
		if !found {
			logger.Debug("API key not found")
			userService.AuditAPIKeyFailed(c.ClientIP())
			// responseHandler.Unauthorized(c)
			return false
		}
		// get user
		systemService, err := model.NewSystemSession()
		if err != nil {
			logger.Error("failed to get system user")
			return false
		}
		user, err := userService.GetByID(c, systemService, rApiUser.ID)
		if err != nil {
			logger.Error("failed to get user from API token")
			return false
		}
		now := time.Now()
		t := now.Add(time.Duration(1 * time.Minute)).UTC()
		expiresAt := &t
		maxAgeAt := &t
		sid := uuid.MustParse(data.APISessionID)
		session := &model.Session{
			ID:                &sid,
			ExpiresAt:         expiresAt,
			MaxAgeAt:          maxAgeAt,
			IP:                c.ClientIP(),
			User:              user,
			IsUserLoaded:      true,
			IsAPITokenRequest: true,
		}
		// the key resolves to its user, which must hold an administration role
		if !adminRoleAllowed(session, logger) {
			refuse(c)
			return true
		}
		controller.SetSessionInGinContext(c, session)
		c.Next()
		return true
	}
	return false
}
