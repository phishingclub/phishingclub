//go:build dev

package frontend

import (
	"io/fs"
	"os"
)

// portalDevFolder is where the portal watch build of the dev compose service
// portal writes the app
const portalDevFolder = "frontend/portal_build"

// GetPortalFS returns the portal app built into the dev folder, nil when it
// holds no index.html
func GetPortalFS() fs.FS {
	if _, err := os.Stat(portalDevFolder + "/index.html"); err != nil {
		return nil
	}
	return os.DirFS(portalDevFolder)
}
