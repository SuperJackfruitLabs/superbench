package webserver

import (
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strings"
)

// The headers every response carries (spec section 3, plan Global Constraints).
// style-src stays 'self': the page's components set their few inline styles
// through the CSSOM (element.style), which the policy does not block, and a
// browser check of the Appearance dialog under this exact header logged no
// violation.
const (
	contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"
	noStore               = "no-store"
	immutable             = "public, max-age=31536000, immutable"
)

// hsts is the Strict-Transport-Security value on an https origin: a year,
// this host only (no includeSubDomains, no preload).
const hsts = "max-age=31536000"

// secure sets the security headers and no-store before any handler runs, so
// every response carries them, including a 404, an error and any early
// return; with https (the origin browsers use is https) also HSTS. Only a
// hashed asset actually served replaces Cache-Control.
func secure(https bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		if https {
			h.Set("Strict-Transport-Security", hsts)
		}
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", noStore)
		next.ServeHTTP(w, r)
	})
}

// hashedAsset is a build output name with a content hash, as Vite writes
// them (assets/index-AbCd12_-.js): the only files cached.
var hashedAsset = regexp.MustCompile(`^assets/[A-Za-z0-9_.]+-[A-Za-z0-9_-]{8,}\.(?:js|css|woff2?|svg|png)$`)

// assetTypes are fixed here rather than read from the host's MIME tables.
var assetTypes = map[string]string{
	".js":    "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".woff2": "font/woff2",
	".woff":  "font/woff",
	".svg":   "image/svg+xml",
	".png":   "image/png",
}

// asset serves one hashed file from the embedded page build, immutable. Any
// other name under /assets/ is 404; nothing is listed or redirected.
func (s *Server) asset(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/")
	if s.static == nil || !hashedAsset.MatchString(name) || !fs.ValidPath(name) {
		notFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		plain(w, http.StatusMethodNotAllowed, "method not allowed\n")
		return
	}
	raw, err := fs.ReadFile(s.static, name)
	if err != nil {
		notFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", assetTypes[path.Ext(name)])
	h.Set("Cache-Control", immutable)
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		w.Write(raw)
	}
}
