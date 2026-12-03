package webui

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// The built page holds to bench-web's Content-Security-Policy: no inline
// script or style, no file outside this origin, every asset a hashed name
// bench-web serves.
func TestDistHoldsToThePolicy(t *testing.T) {
	dist := Dist()
	index, err := fs.ReadFile(dist, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(index)
	if regexp.MustCompile(`<script(?:\s[^>]*)?>\s*[^<\s]`).MatchString(page) || strings.Contains(page, "<style") || strings.Contains(page, " style=") {
		t.Fatalf("inline script or style in index.html:\n%s", page)
	}
	refs := regexp.MustCompile(`(?:src|href)="([^"]*)"`).FindAllStringSubmatch(page, -1)
	hashed := regexp.MustCompile(`^assets/[A-Za-z0-9_.]+-[A-Za-z0-9_-]{8,}\.(?:js|css|woff2?|svg|png)$`)
	scripts := 0
	for _, ref := range refs {
		if ref[1] == "data:," {
			continue
		}
		name := strings.TrimPrefix(ref[1], "/")
		if !hashed.MatchString(name) {
			t.Errorf("index.html names %q, not a hashed asset", ref[1])
		} else if _, err := fs.Stat(dist, name); err != nil {
			t.Errorf("index.html names %q, which is not built", ref[1])
		}
		if strings.HasSuffix(name, ".js") {
			scripts++
		}
	}
	if scripts != 1 {
		t.Errorf("%d scripts in index.html", scripts)
	}
	entries, err := fs.ReadDir(dist, "assets")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := "assets/" + e.Name()
		if !hashed.MatchString(name) {
			t.Errorf("%s would not be served", name)
		}
		if !strings.HasSuffix(name, ".css") && !strings.HasSuffix(name, ".js") {
			continue
		}
		raw, _ := fs.ReadFile(dist, name)
		text := string(raw)
		for _, bad := range []string{"fonts.googleapis", "fonts.gstatic", "@import url(", "url(http", "url(data:font", "url(\"data:font", "sourceMappingURL"} {
			if strings.Contains(text, bad) {
				t.Errorf("%s holds %q", name, bad)
			}
		}
	}
}
