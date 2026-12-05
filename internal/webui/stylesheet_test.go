package webui

import (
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
