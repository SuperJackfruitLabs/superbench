package webui

import (
	"io/fs"
	"regexp"
)

var (
	styleLink   = regexp.MustCompile(`<link rel="stylesheet"[^>]*\shref="/(assets/[^"]+)"`)
	hashedSheet = regexp.MustCompile(`^assets/[A-Za-z0-9_.]+-[A-Za-z0-9_-]{8,}\.css$`)
)

// Stylesheet is the page app's stylesheet (/assets/style-<hash>.css) as the
// build's index.html links it, so bench-web's own pages can wear the same
// frame: "" without a build, or when the link is not a hashed stylesheet in it.
func Stylesheet(dist fs.FS) string {
	if dist == nil {
		return ""
	}
	raw, err := fs.ReadFile(dist, "index.html")
	if err != nil {
		return ""
	}
	m := styleLink.FindSubmatch(raw)
	if m == nil || !hashedSheet.Match(m[1]) {
		return ""
	}
	if _, err := fs.Stat(dist, string(m[1])); err != nil {
		return ""
	}
	return "/" + string(m[1])
}
