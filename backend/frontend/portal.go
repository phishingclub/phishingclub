//go:build !dev

package frontend

import (
	"embed"
	"io/fs"
)

// the folder always holds a .gitkeep, so the pattern matches before the
// portal app is copied in by the build
//
//go:embed all:portal_build
var portalContent embed.FS

// GetPortalFS returns the built portal app, nil when the build holds no
// index.html
func GetPortalFS() fs.FS {
	sub, err := fs.Sub(portalContent, "portal_build")
	if err != nil {
		return nil
	}
	if _, err := fs.Stat(sub, "index.html"); err != nil {
		return nil
	}
	return sub
}
