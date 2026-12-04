package webserver

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webreach"
)

const (
	sessionCookie = "__Host-sb_session"
	loginCookie   = "__Host-sb_login"
	// loginTTL is how long a started sign-in may take, as __Host-sb_login's Max-Age.
	loginTTL = 600 * time.Second
	// quietLead and quietEvery are ruling 3: a quiet re-sign-in from three
	// minutes before an issuer's grants lapse, at most every 12 minutes.
	quietLead  = 3 * time.Minute
	quietEvery = 12 * time.Minute
	// maxViewers and maxSpent bound the in-memory tables; benchd holds at
	// most 64 sessions, so neither fills in normal use.
	maxViewers = 1024
	maxSpent   = 4096
	// maxStartsPerSource sign-ins may start from one source (an IPv4
	// address, an IPv6 /64) in startWindow; maxSources bounds that table.
	maxStartsPerSource = 32
	startWindow        = 10 * time.Minute
	maxSources         = 4096
)

// quietRefusals are the issuer errors that mean "sign in visibly".
var quietRefusals = map[string]bool{"login_required": true, "consent_required": true, "interaction_required": true}

// login is __Host-sb_login's sealed content: one started sign-in.
type login struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Issuer   string `json:"i"`
	Return   string `json:"r"`
	Quiet    bool   `json:"q,omitempty"`
	// Own: the start came from this origin's page or from outside the
	// browser (Sec-Fetch-Site same-origin or none), so the callback may
	// end the browser's session of another principal.
	Own bool  `json:"o,omitempty"`
	At  int64 `json:"t"`
}

// viewer is what bench-web keeps about a session benchd opened: enough to
// apply ruling 3. The cookie holds only the handle.
type viewer struct {
	handle, principal, method, issuer string
	grantsUntil, expiresAt, quietAt   time.Time
}

// Viewer is the signed-in viewer a handler behind requireSession serves.
type Viewer struct{ Handle, Principal string }

type viewerKey struct{}

// viewerFrom is the viewer requireSession admitted.
func viewerFrom(ctx context.Context) (Viewer, bool) {
	v, ok := ctx.Value(viewerKey{}).(Viewer)
	return v, ok
}

// signins holds the sessions this process opened and the states already
// used at /callback, so a replayed callback opens nothing.
type signins struct {
	mu      sync.Mutex
	viewers map[string]viewer
	spent   map[string]time.Time
	order   []string
	starts  map[netip.Prefix]window
}

// window counts one source's sign-in starts since from.
type window struct {
	from time.Time
	n    int
}

func newSignins() *signins {
	return &signins{viewers: map[string]viewer{}, spent: map[string]time.Time{}, starts: map[netip.Prefix]window{}}
}

// source is the viewer's address: the connection's peer, or in proxy mode
// the loopback proxy's right-most X-Forwarded-For entry (webreach.Source).
// A proxied request without one is logged (fixed text: never the header).
func (s *Server) source(r *http.Request) (netip.Addr, bool) {
	a, ok := webreach.Source(r, s.proxy)
	if !ok && s.proxy {
		log.Print("bench-web: proxy mode: request has no usable X-Forwarded-For")
	}
	return a, ok
}

// sourceOf is r's source for the start cap: the viewer's IPv4 address, or
// its IPv6 /64. A request without one shares the zero prefix.
func (s *Server) sourceOf(r *http.Request) netip.Prefix {
	a, ok := s.source(r)
	if !ok {
		return netip.Prefix{}
	}
	bits := 32
	if a.Is6() {
		bits = 64
	}
	p, _ := a.Prefix(bits)
	return p
}

// allowStart counts one sign-in start from src unless it already had
// maxStartsPerSource in its window. A full table drops ended windows, then
// the oldest one.
func (t *signins) allowStart(src netip.Prefix, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	w, ok := t.starts[src]
	if !ok || now.Sub(w.from) >= startWindow {
		if !ok && len(t.starts) >= maxSources {
			var oldest netip.Prefix
			for p, o := range t.starts {
				if now.Sub(o.from) >= startWindow {
					delete(t.starts, p)
				} else if !oldest.IsValid() || o.from.Before(t.starts[oldest].from) {
					oldest = p
				}
			}
			if len(t.starts) >= maxSources {
				delete(t.starts, oldest)
			}
		}
		w = window{from: now}
	}
	if w.n >= maxStartsPerSource {
		return false
	}
	w.n++
	t.starts[src] = w
	return true
}

// prune forgets states spent more than loginTTL ago; t.mu is held.
func (t *signins) prune(now time.Time) {
	for len(t.order) > 0 && now.Sub(t.spent[t.order[0]]) > loginTTL {
		delete(t.spent, t.order[0])
		t.order = t.order[1:]
	}
}

// spend marks state used; false if it already was. A full set forgets its
// oldest state: refusing instead would let one loop of sign-ins lock out
// everyone, and replaying a forgotten state still needs the victim's own
// __Host-sb_login, which the callback cleared. Starts are capped per source.
func (t *signins) spend(state string, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.prune(now)
	if _, used := t.spent[state]; used {
		return false
	}
	if len(t.order) >= maxSpent {
		delete(t.spent, t.order[0])
		t.order = t.order[1:]
	}
	t.spent[state] = now
	t.order = append(t.order, state)
	return true
}

func (t *signins) put(v viewer, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if old, ok := t.viewers[v.handle]; ok {
		v.quietAt = old.quietAt
	}
	if len(t.viewers) >= maxViewers {
		soonest := ""
		for h, o := range t.viewers {
			if !now.Before(o.expiresAt) {
				delete(t.viewers, h)
			} else if soonest == "" || o.expiresAt.Before(t.viewers[soonest].expiresAt) {
				soonest = h
			}
		}
		if len(t.viewers) >= maxViewers {
			delete(t.viewers, soonest)
		}
	}
	t.viewers[v.handle] = v
}

// lapse makes handle's quiet re-sign-in due now.
func (t *signins) lapse(handle string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if v, ok := t.viewers[handle]; ok {
		v.grantsUntil = now
		t.viewers[handle] = v
	}
}

func (t *signins) forget(handle string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.viewers, handle)
}

// get is the live viewer for handle; an ended one is forgotten.
func (t *signins) get(handle string, now time.Time) (viewer, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.viewers[handle]
	if ok && !now.Before(v.expiresAt) {
		delete(t.viewers, handle)
		return viewer{}, false
	}
	return v, ok
}

// quiet reports whether a quiet re-sign-in is due for handle; with claim it
// also records the attempt, so the next is at least quietEvery later.
func (t *signins) quiet(handle string, now time.Time, claim bool) (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.viewers[handle]
	if !ok || v.method != "oidc" || now.Before(v.grantsUntil.Add(-quietLead)) || (!v.quietAt.IsZero() && now.Sub(v.quietAt) < quietEvery) {
		return "", false
	}
	if claim {
		v.quietAt = now
		t.viewers[handle] = v
	}
	return v.issuer, true
}

// quietFree reports whether a quiet re-sign-in could start for handle now
// that one is due: none was tried in the last quietEvery.
func (t *signins) quietFree(handle string, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.viewers[handle]
	return ok && v.method == "oidc" && (v.quietAt.IsZero() || now.Sub(v.quietAt) >= quietEvery)
}

// handle is the request's __Host-sb_session handle, if it has the handle's shape.
func handle(r *http.Request) string {
	c, err := r.Cookie(sessionCookie)
	if err != nil || !webproto.ValidHandle(c.Value) {
		return ""
	}
	return c.Value
}

func setCookie(w http.ResponseWriter, name, value string, maxAge int, same http.SameSite) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, Secure: true, SameSite: same})
}

// requireSession admits a request with a live session to next, carrying the
// Viewer. Without one, a page goes to the sign-in page and an /api/ call is
// 401 {"reauth": …}. When an issuer's grants are about to lapse (ruling 3),
// a page goes to the issuer with prompt=none and an /api/ call gets the
// reauth reply, whose navigation starts that quiet sign-in.
func (s *Server) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api := strings.HasPrefix(r.URL.Path, "/api/")
		back := s.returnFor(r)
		now := s.now()
		h := handle(r)
		v, ok := s.signins.get(h, now)
		if !ok {
			s.reauth(w, r, api, back)
			return
		}
		if _, due := s.signins.quiet(h, now, false); due && api {
			s.reauth(w, r, api, back)
			return
		}
		if issuer, claimed := s.signins.quiet(h, now, true); claimed && !api {
			s.start(w, r, issuer, back, true)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), viewerKey{}, Viewer{Handle: v.handle, Principal: v.principal})))
	})
}

func (s *Server) reauth(w http.ResponseWriter, r *http.Request, api bool, back string) {
	to := "/signin?" + url.Values{"return": {back}}.Encode()
	if api {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"reauth": to})
		return
	}
	w.Header().Set("Location", to)
	w.WriteHeader(http.StatusFound)
}

var benchKey = regexp.MustCompile(`^/api/k/([A-Za-z0-9][A-Za-z0-9_-]{0,79})(?:/|$)`)

var hostBenchKey = regexp.MustCompile(`^/api/h/([a-z0-9-]{1,40})/k/([A-Za-z0-9][A-Za-z0-9_-]{0,79})(?:/|$)`)

// returnFor is where a sign-in started from r comes back to: the page
// itself, or for an /api/ call the bench page it serves (else the list).
func (s *Server) returnFor(r *http.Request) string {
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		return safeReturn(r.URL.RequestURI())
	}
	if m := benchKey.FindStringSubmatch(r.URL.Path); m != nil {
		return "/k/" + m[1]
	}
	if m := hostBenchKey.FindStringSubmatch(r.URL.Path); m != nil && s.front != nil {
		return "/h/" + m[1] + "/k/" + m[2]
	}
	return "/"
}

// safeReturn keeps p only when it is a same-origin path: one leading '/'
// (not "//" or "/\"), no backslash, no scheme or host, only printable
// ASCII, and not a sign-in route. The decoded path is held to the same
// rules (no "//" start, backslash or control character), so an encoded
// %2F%2F, %5C, %09 or %0D%0A is refused too. Anything else is "/".
func safeReturn(p string) string {
	if len(p) == 0 || len(p) > 2048 || p[0] != '/' || strings.HasPrefix(p, "//") || strings.Contains(p, `\`) {
		return "/"
	}
	for i := 0; i < len(p); i++ {
		if p[i] < 0x21 || p[i] > 0x7e {
			return "/"
		}
	}
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Opaque != "" || !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		return "/"
	}
	for i := 0; i < len(u.Path); i++ {
		if c := u.Path[i]; c < 0x20 || c == 0x7f || c == '\\' {
			return "/"
		}
	}
	switch u.Path {
	case "/signin", "/callback", "/key-login", "/signout":
		return "/"
	}
	return p
}

// signin is GET /signin: with ?issuer= it starts the code flow; with a
// session whose quiet re-sign-in is due it starts that; else the page.
func (s *Server) signin(w http.ResponseWriter, r *http.Request) {
	if !allow(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	q := r.URL.Query()
	back := safeReturn(q.Get("return"))
	if name := q.Get("issuer"); name != "" {
		s.start(w, r, name, back, false)
		return
	}
	if issuer, claimed := s.signins.quiet(handle(r), s.now(), true); claimed {
		s.start(w, r, issuer, back, true)
		return
	}
	s.signinPage(w, r, http.StatusOK, back, notes[q.Get("note")])
}

// notes are the sign-in page's fixed messages, chosen by ?note=.
var notes = map[string]string{
	"signed_out": "You are signed out.",
	"key_failed": "That key sign-in link was already used or has expired. Run bench web-login again.",
	"key_other":  "You are signed in as someone else. Sign out first to use this link.",
}

// start begins a sign-in with the named issuer: a fresh state, nonce and
// PKCE verifier sealed in __Host-sb_login, and a redirect to the issuer.
func (s *Server) start(w http.ResponseWriter, r *http.Request, name, back string, quiet bool) {
	if !s.signins.allowStart(s.sourceOf(r), s.now()) {
		page(w, http.StatusTooManyRequests, pageData{Title: "Sign in", Message: "Too many sign-ins from your address. Try again in a few minutes."})
		return
	}
	i, err := s.issuer(r.Context(), name)
	if err != nil {
		s.signinPage(w, r, http.StatusServiceUnavailable, back, "Sign-in with that issuer is not available.")
		return
	}
	site := r.Header.Get("Sec-Fetch-Site")
	l := login{Issuer: name, Return: back, Quiet: quiet, Own: site == "same-origin" || site == "none", At: s.now().Unix()}
	for _, p := range []*string{&l.State, &l.Nonce, &l.Verifier} {
		if *p, err = random(32); err != nil {
			plain(w, http.StatusInternalServerError, "sign-in unavailable\n")
			return
		}
	}
	raw, _ := json.Marshal(l)
	sealed, err := s.seal.seal(loginCookie, raw)
	to, err2 := s.authorizeURL(i, l)
	if err != nil || err2 != nil {
		s.signinPage(w, r, http.StatusServiceUnavailable, back, "Sign-in with that issuer is not available.")
		return
	}
	// Lax: the issuer's redirect to /callback is a cross-site top-level
	// navigation, which carries Lax cookies but never Strict ones. state
	// binds the callback to this browser.
	setCookie(w, loginCookie, sealed, int(loginTTL/time.Second), http.SameSiteLaxMode)
	w.Header().Set("Location", to)
	w.WriteHeader(http.StatusFound)
}

// started is the request's __Host-sb_login, if this process sealed it less than
// loginTTL ago.
func (s *Server) started(r *http.Request) (login, bool) {
	c, err := r.Cookie(loginCookie)
	if err != nil {
		return login{}, false
	}
	raw, ok := s.seal.open(loginCookie, c.Value)
	var l login
	if !ok || json.Unmarshal(raw, &l) != nil || l.State == "" {
		return login{}, false
	}
	age := s.now().Sub(time.Unix(l.At, 0))
	return l, age >= -time.Minute && age <= loginTTL
}

// callback is the issuer's redirect back. __Host-sb_login is cleared whatever the
// outcome; its state must match in constant time and is spent once.
func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	if !allow(w, r, http.MethodGet) {
		return
	}
	setCookie(w, loginCookie, "", -1, http.SameSiteLaxMode)
	q := r.URL.Query()
	l, ok := s.started(r)
	state := q.Get("state")
	if !ok || subtle.ConstantTimeCompare([]byte(state), []byte(l.State)) != 1 || !s.signins.spend(l.State, s.now()) {
		s.signinPage(w, r, http.StatusBadRequest, "/", "That sign-in was not started in this browser, was already used or has expired. Sign in again.")
		return
	}
	if e := q.Get("error"); e != "" {
		if quietRefusals[e] {
			s.signinPage(w, r, http.StatusOK, l.Return, "Your sign-in has ended. Sign in again.")
		} else {
			s.signinPage(w, r, http.StatusForbidden, l.Return, "The issuer did not sign you in.")
		}
		return
	}
	code := q.Get("code")
	if !codeShape.MatchString(code) {
		s.signinPage(w, r, http.StatusBadRequest, l.Return, "The issuer's reply had no usable code. Sign in again.")
		return
	}
	i, err := s.issuer(r.Context(), l.Issuer)
	if err != nil {
		s.signinPage(w, r, http.StatusServiceUnavailable, l.Return, "Sign-in with that issuer is not available.")
		return
	}
	token, err := s.exchange(r.Context(), i, code, l.Verifier)
	if err != nil {
		log.Printf("bench-web: sign-in with %s: %v", l.Issuer, err)
		s.signinPage(w, r, http.StatusBadGateway, l.Return, "The issuer did not complete the sign-in. Sign in again.")
		return
	}
	// Built here: webproto.OIDCLogin refuses to marshal an ID token.
	type oidc struct {
		Issuer  string `json:"issuer"`
		IDToken string `json:"id_token"`
		Nonce   string `json:"nonce"`
	}
	body, _ := json.Marshal(struct {
		Version string `json:"version"`
		OIDC    oidc   `json:"oidc"`
	}{webproto.SessionVersion, oidc{l.Issuer, token, l.Nonce}})
	// Only a sign-in this origin (or the viewer, from outside the browser)
	// started may end the browser's session of another principal.
	h, status := s.open(w, r, body, "oidc", l.Issuer, l.Own)
	if status == http.StatusForbidden && !l.Own {
		s.signinPage(w, r, status, l.Return, "You are signed in as someone else. Sign out first to sign in as another person.")
		return
	}
	if status != http.StatusOK {
		s.signinPage(w, r, status, l.Return, refusedText[status])
		return
	}
	setSession(w, h)
	w.Header().Set("Location", l.Return)
	w.WriteHeader(http.StatusFound)
}

// setSession sets __Host-sb_session: a session cookie (no Max-Age), Lax so a link
// from another site (a card in SuperPipeline) arrives signed in (ruling
// R5). Every route that changes state is a POST with a same-origin check.
func setSession(w http.ResponseWriter, h string) {
	setCookie(w, sessionCookie, h, 0, http.SameSiteLaxMode)
}

// refusedText is the sign-in page's message for open's statuses.
var refusedText = map[int]string{
	http.StatusUnauthorized:       "The sign-in was not accepted.",
	http.StatusForbidden:          "You were signed in as someone else; that session has ended. Sign in again.",
	http.StatusServiceUnavailable: "Sign-in is not available right now. Try again in a few minutes.",
	http.StatusBadGateway:         "Sign-in is not available right now.",
}

// open asks benchd for a session (renewing the current one when its
// principal is the same) and records it. The status is 200 or the class
// of the refusal: 401, 403, 503, or 502 for anything else. On 403 (the
// browser's session is another principal's) the old session is ended and
// its cookie cleared only with replace; without it nothing changes.
func (s *Server) open(w http.ResponseWriter, r *http.Request, body []byte, method, issuer string, replace bool) (string, int) {
	old := handle(r)
	source, _ := s.source(r)
	_, reply, err := s.relay.SignIn(r.Context(), source, old, body)
	if err != nil {
		log.Printf("bench-web: sign-in: %v", err)
		return "", http.StatusBadGateway
	}
	got, err := webproto.ParseSessionReply(reply)
	var refusal *webproto.APIError
	switch {
	case errors.As(err, &refusal) && refusal.Code == webproto.CodeForbidden && old != "":
		if replace {
			setCookie(w, sessionCookie, "", -1, http.SameSiteLaxMode)
			if err := s.end(r.Context(), old); err != nil {
				log.Printf("bench-web: ending the replaced session: %s", errClass(err))
			}
		}
		return "", http.StatusForbidden
	case errors.As(err, &refusal) && (refusal.Code == webproto.CodeInvalidToken || refusal.Code == webproto.CodeUnavailable):
		return "", webproto.SessionStatus(refusal.Code)
	case err != nil:
		return "", http.StatusBadGateway
	}
	sess, ok := got.(*webproto.Session)
	if !ok {
		return "", http.StatusBadGateway
	}
	if old != "" && old != sess.Session {
		s.signins.forget(old)
	}
	s.signins.put(viewer{handle: sess.Session, principal: sess.Principal, method: method, issuer: issuer, grantsUntil: sess.GrantsUntil, expiresAt: sess.ExpiresAt}, s.now())
	return sess.Session, http.StatusOK
}

// errClass names a failure without anything a reply carried beyond its code.
func errClass(err error) string {
	var refusal *webproto.APIError
	if errors.As(err, &refusal) {
		return refusal.Code
	}
	return "relay failed"
}

// end ends a session at benchd and forgets it here.
func (s *Server) end(ctx context.Context, h string) error {
	s.signins.forget(h)
	_, reply, err := s.relay.Do(ctx, http.MethodDelete, "/v2/web/sessions", h, nil)
	if err != nil {
		return err
	}
	var refusal *webproto.APIError
	if _, err := webproto.ParseSessionReply(reply); err != nil && !(errors.As(err, &refusal) && refusal.Code == webproto.CodeNotFound) {
		return err
	}
	return nil
}

// sameOrigin admits a request the browser marks same-origin; without
// Sec-Fetch-Site, its Origin must be this server's.
func (s *Server) sameOrigin(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	return site == "same-origin" || (site == "" && r.Header.Get("Origin") == s.origin())
}

// keyReach reports whether r's viewer may use a key link: only from a
// loopback, private (RFC 1918, unique local), link-local or tailnet address.
// From anywhere else, as for any viewer on a public hostname, sign-in is the
// issuer's alone.
func (s *Server) keyReach(r *http.Request) bool {
	a, ok := s.source(r)
	return ok && (a.IsLoopback() || activation.PrivateAddress(a))
}

// keyLogin is /key-login: GET is the page whose script posts the link's
// fragment; POST {"code": …} (JSON, same origin) redeems it once at benchd.
// From a public source both are the sign-in page with the issuers only.
func (s *Server) keyLogin(w http.ResponseWriter, r *http.Request) {
	if !s.keyReach(r) {
		s.signinPage(w, r, http.StatusForbidden, "/", "Key sign-in links work only from a private network or tailnet address.")
		return
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		// Only a link opened from outside the browser (a terminal, xdg-open,
		// open: Sec-Fetch-Site none) posts at once. Reached from a page, or
		// from a client that does not say, a link someone else minted would
		// sign the viewer in as them, so the viewer must press the button.
		if r.Header.Get("Sec-Fetch-Site") == "none" {
			page(w, http.StatusOK, pageData{Title: "Signing in", Message: "Signing in with your key link…", Script: "/key-login.js"})
			return
		}
		page(w, http.StatusOK, pageData{Title: "Sign in", Message: "Sign in only with a link you made with bench web-login.", Script: "/key-login.js", KeyButton: true})
		return
	}
	if !allow(w, r, http.MethodPost) {
		return
	}
	failed := map[string]string{"reauth": "/signin?note=key_failed"}
	if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/json" || !s.sameOrigin(r) {
		writeJSON(w, http.StatusForbidden, failed)
		return
	}
	var in struct {
		Code string `json:"code"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1024))
	if err != nil || json.Unmarshal(raw, &in) != nil || !webproto.ValidHandle(in.Code) {
		writeJSON(w, http.StatusUnauthorized, failed)
		return
	}
	body, _ := json.Marshal(struct {
		Version  string            `json:"version"`
		KeyLogin map[string]string `json:"key_login"`
	}{webproto.SessionVersion, map[string]string{"code": in.Code}})
	// A key link never ends the browser's session: another principal's
	// code is refused and the session stays (no replace).
	h, status := s.open(w, r, body, "key", "", false)
	if status == http.StatusForbidden {
		writeJSON(w, status, map[string]string{"reauth": "/signin?note=key_other"})
		return
	}
	if status != http.StatusOK {
		writeJSON(w, status, failed)
		return
	}
	setSession(w, h)
	writeJSON(w, http.StatusOK, map[string]string{"next": "/"})
}

// keyLoginScript reads the fragment and drops it from the address bar and
// history; it posts it once, at once or when the button (if the page has
// one) is pressed, and follows the reply.
const keyLoginScript = `"use strict";
(function () {
  var code = location.hash.slice(1);
  history.replaceState(null, "", "/key-login");
  var done = function (to) { location.replace(to || "/signin?note=key_failed"); };
  var post = function () {
    fetch("/key-login", { method: "POST", credentials: "same-origin", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ code: code }) })
      .then(function (r) { return r.json(); })
      .then(function (j) { done(j.next || j.reauth); }, function () { done(); });
  };
  var button = document.getElementById("key-login");
  if (button) {
    button.addEventListener("click", function () { button.disabled = true; post(); }, { once: true });
  } else {
    post();
  }
})();
`

func serveKeyLoginScript(w http.ResponseWriter, r *http.Request) {
	if !allow(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		io.WriteString(w, keyLoginScript)
	}
}

// signout is /signout: GET is a page with the button; POST ends the session
// at benchd, clears the cookie and shows the sign-in page.
func (s *Server) signout(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		page(w, http.StatusOK, pageData{Title: "Sign out", SignOut: true})
		return
	}
	if !allow(w, r, http.MethodPost) {
		return
	}
	if !s.sameOrigin(r) {
		plain(w, http.StatusForbidden, "forbidden\n")
		return
	}
	setCookie(w, sessionCookie, "", -1, http.SameSiteLaxMode)
	if h := handle(r); h != "" {
		if err := s.end(r.Context(), h); err != nil {
			log.Printf("bench-web: sign-out: %s", errClass(err))
			page(w, http.StatusBadGateway, pageData{Title: "Sign out", Message: "This browser is signed out; the session ends on its own after 30 idle minutes."})
			return
		}
	}
	w.Header().Set("Location", "/signin?note=signed_out")
	w.WriteHeader(http.StatusSeeOther)
}

// allow answers 405 unless r's method is one of methods.
func allow(w http.ResponseWriter, r *http.Request, methods ...string) bool {
	for _, m := range methods {
		if r.Method == m {
			return true
		}
	}
	w.Header().Set("Allow", strings.Join(methods, ", "))
	plain(w, http.StatusMethodNotAllowed, "method not allowed\n")
	return false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// link is one sign-in choice on the page.
type link struct{ Href, Name string }

// pageData fills the small server pages; the page app replaces them.
type pageData struct {
	Title, Message string
	Links          []link
	Keys, Choices  bool
	Script         string
	SignOut        bool
	KeyButton      bool
}

var pages = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · SuperBench</title>
{{if .Script}}<script src="{{.Script}}" defer></script>{{end}}</head>
<body><main><h1>{{.Title}}</h1>
{{if .Message}}<p>{{.Message}}</p>{{end}}
{{range .Links}}<p><a href="{{.Href}}">Sign in with {{.Name}}</a></p>{{end}}
{{if .Keys}}<p>With a listed key: run <code>bench web-login</code> on your machine and open the link it prints.</p>{{end}}
{{if and .Choices (not .Links) (not .Keys)}}<p>No way to sign in is set up on this host.</p>{{end}}
{{if .KeyButton}}<p><button id="key-login" type="button">Sign in with this key link</button></p>{{end}}
{{if .SignOut}}<form method="post" action="/signout"><button type="submit">Sign out</button></form>{{end}}
</main></body></html>
`))

func page(w http.ResponseWriter, status int, d pageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	pages.Execute(w, d)
}

// signinPage is the sign-in page: a link per issuer that keeps back, and the
// key-login hint when listed keys are on and the viewer may use a key link.
func (s *Server) signinPage(w http.ResponseWriter, r *http.Request, status int, back, message string) {
	d := pageData{Title: "Sign in", Message: message, Keys: s.keys && s.keyReach(r), Choices: true}
	list, err := s.issuers(r.Context())
	if err != nil && message == "" {
		status, d.Message = http.StatusServiceUnavailable, "Sign-in is not available right now."
	}
	for _, i := range list {
		d.Links = append(d.Links, link{Href: "/signin?" + url.Values{"issuer": {i.Name}, "return": {back}}.Encode(), Name: i.Name})
	}
	page(w, status, d)
}
