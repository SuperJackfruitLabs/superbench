// Package webui is the built page app bench-web serves: web/app's Vite
// output, committed under dist so a Go build needs no Node.
// scripts/check-webui.sh rebuilds it and fails if the copy here differs.
package webui

import (
	"embed"
	"io/fs"
)

// FS holds dist: index.html and the hashed files under dist/assets.
//
//go:embed dist
var FS embed.FS

// Dist is FS rooted at dist.
func Dist() fs.FS {
	sub, err := fs.Sub(FS, "dist")
	if err != nil {
		panic(err) // dist is embedded at build time
	}
	return sub
}
