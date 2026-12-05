package webui

import (
	"html/template"
	"io"
)

// Link is one sign-in choice on a page.
type Link struct{ Href, Name string }

// Page fills one of bench-web's own small pages (sign-in, sign-out, the key
// link); the page app replaces them once signed in.
type Page struct {
	Title, Message string
	Heading        string // the page head's h1, when it is not the title
	Links          []Link
	Keys, Choices  bool
	Script         string
	SignOut        bool
	KeyButton      bool
	Style          string // the page app's stylesheet (Stylesheet)
	Error          bool   // the message reports a failure
}

// SignInHeading is the sign-in pages' h1.
const SignInHeading = "Sign in to SuperBench"

// WritePage writes p in the page app's signed-out frame.
func WritePage(w io.Writer, p Page) error { return frame.Execute(w, p) }

// The suite's signed-out frame, as vibekit's Daylight AppShell draws it for
// the page app (rail with the mark and no destinations, the account "not
// signed in", the masthead, a page head): the server's pages read as the
// app's. It needs no script; the app's stylesheet draws it.
var frame = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en" data-product="superbench" data-vibe="daylight" data-theme="light" data-accent="cyan" data-time="strong" data-phase="noon"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · SuperBench</title>
{{if .Style}}<link rel="stylesheet" href="{{.Style}}">{{end}}
{{if .Script}}<script src="{{.Script}}" defer></script>{{end}}</head>
<body><div class="sh-root sh-root--server"><div class="vk-appshell vk-appshell--daylight" data-product="superbench"><a class="vk-appshell__skip vk-visually-hidden-focusable" href="#main">Skip to content</a>
<div class="vk-appshell__nav"><nav class="vk-appnav vk-appnav--daylight" aria-label="SuperBench"><a class="vk-appnav__mark" href="/" aria-label="SuperBench home">` + markSVG + `</a><ul class="vk-appnav__list"></ul><div class="vk-appnav__foot"><a class="vk-appnav__account" href="/signin" aria-label="Account: not signed in"><span class="vk-appnav__who">?</span></a></div></nav></div>
<div class="vk-appshell__top"><div class="sh-top"><div class="vk-masthead vk-masthead--daylight"><header class="vk-masthead__bar"><div class="vk-masthead__head"><p class="vk-masthead__eyebrow vk-visually-hidden">SuperBench · {{.Title}}</p><p class="vk-masthead__h1 vk-masthead__h1--sm"><span class="vk-masthead__title">{{.Title}}</span></p></div></header></div><div class="sh-signature" data-signature><div class="sig-sky" aria-hidden="true"><div class="vk-sky" data-phase="noon"><span class="vk-sky__sun" aria-hidden="true"></span></div></div></div></div></div>
<main id="main" class="vk-appshell__main" tabindex="-1"><div class="page sb-page sb-narrow sb-signin">
<div class="vk-pagehead vk-pagehead--daylight"><div class="vk-pagehead__row"><div class="vk-pagehead__text"><p class="vk-pagehead__eyebrow">SuperBench</p><h1 class="vk-pagehead__title">{{or .Heading .Title}}</h1>{{if .Choices}}<p class="vk-pagehead__lede">See the benches your watch grants cover: what changed, and what is happening now. Read-only.</p>{{end}}</div></div></div>
{{if .Message}}<div class="vk-notice vk-notice--{{if .Error}}error" role="alert{{else}}info" role="note{{end}}"><span class="vk-notice__icon">{{if .Error}}` + errorIcon + `{{else}}` + infoIcon + `{{end}}</span><div class="vk-notice__body"><p class="sb-tight">{{.Message}}</p></div></div>{{end}}
{{if .Links}}<div class="sb-actions">{{range .Links}}<a class="vk-button vk-button--primary" href="{{.Href}}">Sign in with {{.Name}}</a>{{end}}</div>{{end}}
{{if .Keys}}<div class="sb-hint"><p class="sb-tight">With a listed key: run <code class="sb-inline">bench web-login</code> on your machine and open the link it prints.</p></div>{{end}}
{{if and .Choices (not .Links) (not .Keys)}}<p>No way to sign in is set up on this host.</p>{{end}}
{{if .KeyButton}}<p><button id="key-login" type="button">Sign in with this key link</button></p>{{end}}
{{if .SignOut}}<form method="post" action="/signout"><button type="submit">Sign out</button></form>{{end}}
</div></main>
<div class="vk-appshell__status"><footer class="vk-statusline vk-statusline--daylight"><span class="vk-statusline__item" data-tone="plain">read-only</span></footer></div>
</div></div></body></html>
`))

// The SuperBench mark (translucent-v2 fold, its compact one-colour form) and vibekit's notice icons.
const (
	markSVG   = `<svg class="brandmark sh-mark" width="28" height="28" viewBox="0 0 256 256" aria-hidden="true" focusable="false"><path d="M123.25 125.34L123.25 64.50L193.60 111.75L193.60 172.59Z" fill="currentColor"></path><path d="M31.00 177.00L31.00 99.00L101.35 146.25L101.35 224.25Z" fill="currentColor"></path><path d="M0 0H145V93Q145 100 138 100H130Q123 100 123 93V30Q123 22 115 22H30Q22 22 22 30V93Q22 100 15 100H7Q0 100 0 93Z" transform="matrix(.75 -.42 0 .78 101.35 146.25)" fill="currentColor"></path><path d="M31.00 99.00L139.75 38.10L210.10 85.35L101.35 146.25Z" fill="currentColor"></path></svg>`
	iconOpen  = `<svg class="vk-icon" width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false"><circle cx="12" cy="12" r="9"></circle>`
	errorIcon = iconOpen + `<path d="m9 9 6 6"></path><path d="m15 9-6 6"></path></svg>`
	infoIcon  = iconOpen + `<path d="M12 11v6"></path><path d="M12 7h.01"></path></svg>`
)
