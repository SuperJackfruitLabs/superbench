package webui

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

// TestStylesheetIsTheBuiltOne: the link comes from the build's index.html,
// and only names a hashed stylesheet that is in the build.
func TestStylesheetIsTheBuiltOne(t *testing.T) {
	build := func(link string) fstest.MapFS {
		return fstest.MapFS{"index.html": {Data: []byte(`<!doctype html><head>` + link + `</head>`)}, "assets/style-AbCd12_-.css": {Data: []byte("a{}")}}
	}
	for link, want := range map[string]string{
		`<link rel="stylesheet" crossorigin href="/assets/style-AbCd12_-.css">`:    "/assets/style-AbCd12_-.css",
		`<link rel="stylesheet" href="/assets/style-Missing1.css">`:                "",
		`<link rel="stylesheet" href="https://elsewhere.test/style-AbCd12_-.css">`: "",
		`<link rel="stylesheet" href="/assets/style.css">`:                         "",
		``: "",
	} {
		if got := Stylesheet(build(link)); got != want {
			t.Errorf("%s: %q, want %q", link, got, want)
		}
	}
	if Stylesheet(nil) != "" {
		t.Error("nil build")
	}
	if got := Stylesheet(Dist()); got == "" {
		t.Error("the committed build links no stylesheet")
	}
}

// TestServerFrameHasAPhoneLayout: bench-web's own pages run no script, so
// vibekit's phone frame (switched on in script) never starts there; the
// built stylesheet drops their rail below the shell's phone width instead.
func TestServerFrameHasAPhoneLayout(t *testing.T) {
	var page strings.Builder
	if err := WritePage(&page, Page{Title: "Sign in"}); err != nil || !strings.Contains(page.String(), `class="sh-root sh-root--server"`) {
		t.Fatalf("frame root: %v %s", err, page.String())
	}
	css, err := fs.ReadFile(Dist(), strings.TrimPrefix(Stylesheet(Dist()), "/"))
	if err != nil {
		t.Fatal(err)
	}
	rule := regexp.MustCompile(`@media[^{]*899\.98px[^{]*\{[^@]*\.sh-root--server \.vk-appshell__nav\{display:none\}`)
	if !rule.Match(css) {
		t.Fatal("the built stylesheet has no phone rule for the server frame")
	}
}
