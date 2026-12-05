package webserver

import (
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// TestServerPagesWearTheFrame: every sign-in page variant keeps its status,
// its message and its links, and now sits in the suite's signed-out frame
// (a rail with no destinations, the account "not signed in"), styled by the
// page app's own stylesheet, which bench-web serves under its policy.
func TestServerPagesWearTheFrame(t *testing.T) {
	r := newRig(t)
	type variant struct {
		name, target, message string
		status                int
	}
	stylesheetLink := regexp.MustCompile(`<link rel="stylesheet" href="(/assets/[A-Za-z0-9_.-]+\.css)">`)
	variants := []variant{
		{"signed out", "/signin?note=signed_out", "You are signed out.", 200},
		{"not available", "/signin?issuer=nowhere", "Sign-in with that issuer is not available.", 503},
		{"sign out", "/signout", "", 200},
	}
	seen := map[string]string{}
	check := func(v variant, status int, body string) {
		t.Helper()
		if status != v.status || (v.message != "" && !strings.Contains(body, v.message)) {
			t.Errorf("%s: %d %s", v.name, status, body)
		}
		for _, want := range []string{`class="vk-appshell vk-appshell--daylight"`, `<ul class="vk-appnav__list"></ul>`,
			`aria-label="Account: not signed in"`, `<h1 class="vk-pagehead__title">`, `data-product="superbench"`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: no %s in %s", v.name, want, body)
			}
		}
		m := stylesheetLink.FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("%s: no stylesheet link in %s", v.name, body)
		}
		seen[m[1]] = v.name
	}
	for _, v := range variants {
		resp, body := r.tab().do("GET", v.target, "")
		check(v, resp.StatusCode, body)
	}
	// The sign-in page keeps its issuer link, return path and all.
	if _, body := r.tab().do("GET", "/signin?return=%2Fk%2Fb1", ""); !strings.Contains(body, `href="/signin?issuer=accounts&amp;return=%2Fk%2Fb1"`) ||
		!strings.Contains(body, "Sign in with accounts") {
		t.Errorf("issuer link: %s", body)
	}
	// Ended: the issuer says the sign-in must start again.
	b := r.tab()
	resp, _ := b.do("GET", "/signin?issuer=accounts&return=%2F", "")
	_, state, _ := r.iss.authorize(t, r.s, resp.Header.Get("Location"), false)
	resp, body := b.do("GET", "/callback?"+url.Values{"error": {"login_required"}, "state": {state}}.Encode(), "")
	check(variant{"ended", "", "Your sign-in has ended. Sign in again.", 200}, resp.StatusCode, body)
	// Too many sign-ins from one address.
	for i := 0; i < maxStartsPerSource; i++ {
		r.tabFrom("198.51.100.9:4000").do("GET", "/signin?issuer=accounts", "")
	}
	resp, body = r.tabFrom("198.51.100.9:4000").do("GET", "/signin?issuer=accounts", "")
	check(variant{"too many", "", "Too many sign-ins from your address", 429}, resp.StatusCode, body)
	// One stylesheet, the page app's, served as CSS under the same policy.
	if len(seen) != 1 {
		t.Fatalf("stylesheets: %v", seen)
	}
	for href := range seen {
		resp, css := r.tab().do("GET", href, "")
		if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/css") || !strings.Contains(css, ".vk-appshell") ||
			resp.Header.Get("Content-Security-Policy") != contentSecurityPolicy {
			t.Fatalf("%s: %d %q", href, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}
}
