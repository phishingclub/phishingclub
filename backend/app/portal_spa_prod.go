//go:build !dev

package app

import (
	"github.com/gin-gonic/gin"
	"github.com/phishingclub/phishingclub/frontend"
	"go.uber.org/zap"
)

// portalSPAHandler serves the embedded portal app, read once at start
func portalSPAHandler(logger *zap.SugaredLogger) gin.HandlerFunc {
	return newPortalSPA(frontend.GetPortalFS(), logger).serve
}
