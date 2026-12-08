//go:build dev

package app

import (
	"io/fs"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/phishingclub/phishingclub/frontend"
	"go.uber.org/zap"
)

// portalSPAHandler serves the portal app from the dev build folder. The portal
// watch build rewrites the folder on every change, so the app and its csp are
// read again when index.html changes.
func portalSPAHandler(logger *zap.SugaredLogger) gin.HandlerFunc {
	var (
		mu      sync.Mutex
		spa     *portalSPA
		modTime time.Time
		size    int64 = -1
	)
	current := func() *portalSPA {
		fsys := frontend.GetPortalFS()
		var mt time.Time
		var sz int64 = -1
		if fsys != nil {
			if st, err := fs.Stat(fsys, "index.html"); err == nil {
				mt, sz = st.ModTime(), st.Size()
			} else {
				fsys = nil
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if spa == nil || !mt.Equal(modTime) || sz != size {
			spa = newPortalSPA(fsys, logger)
			modTime, size = mt, sz
		}
		return spa
	}
	return func(c *gin.Context) {
		current().serve(c)
	}
}
