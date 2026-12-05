package webui

import (
	"strings"
	"testing"
)

// TestFramePage: the page head's h1 is the Heading when one is set, else the
// title; a failure is announced as an alert, a note is not; the mark keeps a
// size even if the stylesheet does not load.
func TestFramePage(t *testing.T) {
	render := func(p Page) string {
		var b strings.Builder
		if err := WritePage(&b, p); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	signIn := render(Page{Title: "Sign in", Heading: SignInHeading, Message: "Sign-in is not available right now.", Error: true})
	for _, want := range []string{`<h1 class="vk-pagehead__title">Sign in to SuperBench</h1>`, `vk-notice--error" role="alert"`, `<svg class="brandmark sh-mark" width="28" height="28"`} {
		if !strings.Contains(signIn, want) {
			t.Errorf("no %s in %s", want, signIn)
		}
	}
	out := render(Page{Title: "Sign out", Message: "This browser is signed out."})
	if !strings.Contains(out, `<h1 class="vk-pagehead__title">Sign out</h1>`) || !strings.Contains(out, `vk-notice--info" role="note"`) || strings.Contains(out, `role="alert"`) {
		t.Errorf("sign out: %s", out)
	}
}
