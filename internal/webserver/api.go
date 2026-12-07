package webserver

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// The page app's URLs and data routes. bench-web decides no access: a bench
// key resolves to its bench ID only through the viewer's own inventory at
// benchd, and every read is benchd's answer for the viewer's session.

// maxInventoryPages bounds the inventory read that resolves one key (100
// benches a page).
const maxInventoryPages = 20

// statusSignIn is observe's and resolve's status for ErrSignInAgain (never sent).
const statusSignIn = -1

// fileChunk is the bytes one file or log read asks for (the contract's
// largest length).
const fileChunk = 65536

var (
	benchKeyShape = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,79}$`)
	// pageShape: /k/<key> and the bench page's tabs.
	pageShape = regexp.MustCompile(`^/k/([^/]+)(/(?:changes|timeline|files(?:/.*)?|logs(?:/[a-f0-9]{32})?|terminal))?$`)
	// apiShape: /api/k/<key>/<read>, and /logs/<run id>.
	apiShape = regexp.MustCompile(`^/api/k/([^/]+)/(now|changes|diff|tree|file|timeline|logs)(?:/([a-f0-9]{32}))?$`)
)

// app serves the pages and /api/* behind requireSession. In workspace mode
// /h/<host>/… and /api/h/<host>/… are the standalone paths on that host.
func (s *Server) app(w http.ResponseWriter, r *http.Request) {
	v, _ := viewerFrom(r.Context())
	p, prefix := r.URL.Path, ""
	if host, rest := hostPath(p); s.front != nil && host != "" {
		switch {
		case s.front.Known(host):
		case strings.HasPrefix(p, "/api/"):
			s.refusal(w, v, http.StatusNotFound)
			return
		default:
			s.index(w, http.StatusNotFound) // not in the config: no access, nothing sent
			return
		}
		r = r.WithContext(WithHost(r.Context(), host))
		p, prefix = rest, "/h/"+host
	}
	if strings.HasPrefix(p, "/api/") {
		s.api(w, r, v, p)
		return
	}
	if !allow(w, r, http.MethodGet, http.MethodHead) {
		return
	}
	if r.URL.Path == "/" {
		s.index(w, http.StatusOK)
		return
	}
	m := pageShape.FindStringSubmatch(p)
	if m == nil {
		notFound(w, r)
		return
	}
	if s.front != nil && prefix == "" {
		s.search(w, r, v, m[1])
		return
	}
	switch _, status := s.resolve(r.Context(), v, m[1]); {
	case status == statusSignIn:
		s.reauth(w, r, false, s.returnFor(r))
	case status == http.StatusUnauthorized:
		s.sessionEnded(w, r, v)
	case status != http.StatusOK:
		s.index(w, status)
	case m[2] == "":
		w.Header().Set("Location", prefix+"/k/"+m[1]+"/changes")
		w.WriteHeader(http.StatusFound)
	default:
		s.index(w, http.StatusOK)
	}
}

// hostPath splits /h/<host>/rest into host and /rest, and /api/h/<host>/rest
// into host and /api/rest; any other path has no host.
func hostPath(p string) (string, string) {
	api := strings.HasPrefix(p, "/api/h/")
	rest, ok := strings.CutPrefix(strings.TrimPrefix(p, "/api"), "/h/")
	host, tail, found := strings.Cut(rest, "/")
	if !ok || !found || host == "" {
		return "", p
	}
	if api {
		return host, "/api/" + tail
	}
	return host, "/" + tail
}

// search is workspace mode's /k/<key>…: a 302 to the same page on the first
// host, in config order, whose inventory for the viewer holds key, else the
// no-access page, the same reply whether no host has key or none lets the
// viewer see it. A host that cannot be read is skipped, and so is one that
// needs a sign-in while a quiet re-sign-in cannot start.
func (s *Server) search(w http.ResponseWriter, r *http.Request, v Viewer, key string) {
	host, err := "", error(nil)
	if benchKeyShape.MatchString(key) {
		host, err = s.front.Find(r.Context(), v.Handle, key)
	}
	switch {
	case errors.Is(err, ErrSomeSignInAgain) && !s.signins.quietFree(v.Handle, s.now()):
		s.index(w, http.StatusNotFound)
	case errors.Is(err, ErrSignInAgain):
		s.signInAgain(w, r, v)
	case host == "":
		s.index(w, http.StatusNotFound)
	default:
		to := "/h/" + host + r.URL.EscapedPath()
		if r.URL.RawQuery != "" {
			to += "?" + r.URL.RawQuery
		}
		w.Header().Set("Location", to)
		w.WriteHeader(http.StatusFound)
	}
}

// benches is workspace mode's /api/benches: every host's inventory, merged.
// A host needing a sign-in while others were read starts a quiet re-sign-in
// only when one can start; else it is listed unreachable.
func (s *Server) benches(w http.ResponseWriter, r *http.Request, v Viewer) {
	reply, err := s.front.Benches(r.Context(), v.Handle)
	switch {
	case errors.Is(err, ErrSomeSignInAgain) && !s.signins.quietFree(v.Handle, s.now()):
		writeReply(w, http.StatusOK, reply)
	case errors.Is(err, ErrSignInAgain):
		s.signInAgain(w, r, v)
	case err != nil:
		s.refusal(w, v, http.StatusBadGateway)
	default:
		writeReply(w, http.StatusOK, reply)
	}
}

// signInAgain answers ErrSignInAgain: the session stays and its quiet
// re-sign-in is due now.
func (s *Server) signInAgain(w http.ResponseWriter, r *http.Request, v Viewer) {
	s.signins.lapse(v.Handle, s.now())
	s.reauth(w, r, strings.HasPrefix(r.URL.Path, "/api/"), s.returnFor(r))
}

// index is the page app's one HTML file. A bench the viewer cannot see is
// the same file with 404: the app renders the no-access page from its data.
func (s *Server) index(w http.ResponseWriter, status int) {
	if s.static == nil {
		plain(w, http.StatusNotFound, "not found\n")
		return
	}
	raw, err := fs.ReadFile(s.static, "index.html")
	if err != nil {
		plain(w, http.StatusNotFound, "not found\n")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(raw)
}

// api answers one GET at p with one observation of benchd's.
func (s *Server) api(w http.ResponseWriter, r *http.Request, v Viewer, p string) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return
	}
	q := r.URL.Query()
	switch p {
	case "/api/me":
		writeJSON(w, http.StatusOK, map[string]string{"principal": v.Principal})
		return
	case "/api/benches":
		if s.front != nil && HostOf(r.Context()) == "" {
			s.benches(w, r, v)
			return
		}
		s.relayObservation(w, r, v, webproto.Observation{Operation: webproto.OpInventory, Cursor: q.Get("cursor"), Snapshot: q.Get("snapshot")})
		return
	case "/api/host":
		s.relayObservation(w, r, v, webproto.Observation{Operation: webproto.OpHost})
		return
	}
	m := apiShape.FindStringSubmatch(p)
	if m == nil || m[3] != "" && m[2] != "logs" {
		notFound(w, r)
		return
	}
	id, status := s.resolve(r.Context(), v, m[1])
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized:
		s.sessionEnded(w, r, v)
		return
	case statusSignIn:
		s.reauth(w, r, true, s.returnFor(r))
		return
	default:
		s.refusal(w, v, status)
		return
	}
	o, ok := benchRead(m[2], m[3], q)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": webproto.CodeInvalidRequest})
		return
	}
	o.Key, o.BenchID = m[1], id
	s.relayObservation(w, r, v, o)
}

// benchRead is the observation one bench route asks for, from its query.
// The page passes the snapshot of the bench's now reply for content reads.
func benchRead(route, id string, q url.Values) (webproto.Observation, bool) {
	o := webproto.Observation{Snapshot: q.Get("snapshot")}
	offset := func() bool {
		raw := q.Get("offset")
		if raw == "" {
			return true
		}
		n, err := strconv.ParseUint(raw, 10, 64)
		o.Offset = n
		return err == nil
	}
	switch route {
	case "now":
		o = webproto.Observation{Operation: webproto.OpNow}
	case "changes", "diff":
		o.Operation, o.Compare, o.BaseCheckpoint, o.Cursor = webproto.OpDiff, q.Get("compare"), q.Get("checkpoint"), q.Get("cursor")
		if route == "diff" {
			o.Member, o.Path = q.Get("member"), q.Get("path")
			if o.Path == "" {
				return o, false
			}
		}
	case "tree":
		o.Operation, o.Member, o.Path, o.Cursor = webproto.OpTree, q.Get("member"), q.Get("path"), q.Get("cursor")
	case "file":
		o.Operation, o.Member, o.Path, o.Length = webproto.OpFile, q.Get("member"), q.Get("path"), fileChunk
		if !offset() {
			return o, false
		}
	case "timeline", "logs":
		o.Operation, o.Cursor = webproto.OpTimeline, q.Get("before")
		if id != "" {
			o = webproto.Observation{Operation: webproto.OpLog, Snapshot: o.Snapshot, RunID: id, Length: fileChunk}
			if !offset() {
				return o, false
			}
		}
	}
	return o, true
}

// relayObservation sends o and answers with benchd's reply as it came, once
// it holds to the contract. Not found is the no-access reply; forbidden (a
// session benchd no longer has) is sign-in.
func (s *Server) relayObservation(w http.ResponseWriter, r *http.Request, v Viewer, o webproto.Observation) {
	raw, err := json.Marshal(o)
	if err == nil {
		_, err = webproto.ParseObservation(raw)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": webproto.CodeInvalidRequest})
		return
	}
	_, reply, status, code := s.observe(r.Context(), v, o, raw)
	if status == statusSignIn {
		s.reauth(w, r, strings.HasPrefix(r.URL.Path, "/api/"), s.returnFor(r))
		return
	}
	switch code {
	case "":
		writeReply(w, http.StatusOK, reply)
	case webproto.CodeNotFound:
		s.refusal(w, v, http.StatusNotFound)
	case webproto.CodeForbidden:
		s.sessionEnded(w, r, v)
	case webproto.CodeUnavailable:
		if reply == nil {
			s.refusal(w, v, http.StatusBadGateway)
			return
		}
		fallthrough
	default:
		writeReply(w, status, reply)
	}
}

// sessionEnded answers benchd's forbidden, which means the session itself
// is not live there (ruling R9): the cookie is cleared, this process forgets
// the handle, and the viewer goes to sign-in as requireSession sends one
// without a session (a page 302, an /api/ call 401 with its reauth path).
func (s *Server) sessionEnded(w http.ResponseWriter, r *http.Request, v Viewer) {
	s.signins.forget(v.Handle)
	setCookie(w, sessionCookie, "", -1, http.SameSiteLaxMode)
	s.reauth(w, r, strings.HasPrefix(r.URL.Path, "/api/"), s.returnFor(r))
}

// refusal is the no-access reply (404), the same bytes for a bench that
// does not exist and one outside the grants, or the unavailable one.
func (s *Server) refusal(w http.ResponseWriter, v Viewer, status int) {
	if status == http.StatusNotFound {
		writeJSON(w, status, map[string]string{"error": webproto.CodeNotFound, "principal": v.Principal})
		return
	}
	writeJSON(w, http.StatusBadGateway, map[string]string{"error": webproto.CodeUnavailable})
}

func writeReply(w http.ResponseWriter, status int, reply []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(reply)
}

// observe makes one observation call and checks the reply against the
// contract and the request. code is "" for a success, the refusal's code,
// or unavailable with a nil reply when benchd is unreachable or answered
// off the contract (status statusSignIn for ErrSignInAgain).
func (s *Server) observe(ctx context.Context, v Viewer, o webproto.Observation, raw []byte) (webproto.Observed, []byte, int, string) {
	if s.front != nil && !s.front.Known(HostOf(ctx)) {
		// No host, or one not in the config: no access, nothing sent.
		return webproto.Observed{}, nil, http.StatusNotFound, webproto.CodeNotFound
	}
	status, reply, err := s.relay.Do(ctx, http.MethodPost, "/v2/web/observe", v.Handle, raw)
	if errors.Is(err, ErrSignInAgain) {
		s.signins.lapse(v.Handle, s.now())
		return webproto.Observed{}, nil, statusSignIn, webproto.CodeUnavailable
	}
	if err != nil {
		log.Printf("web: %s: benchd unreachable", o.Operation)
		return webproto.Observed{}, nil, 0, webproto.CodeUnavailable
	}
	got, err := webproto.ParseReply(reply, status, o)
	var refused *webproto.APIError
	switch {
	case err == nil:
		return got, reply, status, ""
	case errors.As(err, &refused):
		return got, reply, status, refused.Code
	}
	log.Printf("web: %s: benchd's reply is off the contract", o.Operation)
	return webproto.Observed{}, nil, 0, webproto.CodeUnavailable
}

// ViewerOf is the live viewer r's session cookie names, for a handler
// outside the routes (a quiet re-sign-in due is left to the page's calls).
func (s *Server) ViewerOf(r *http.Request) (Viewer, bool) {
	v, ok := s.signins.get(handle(r), s.now())
	return Viewer{Handle: v.handle, Principal: v.principal}, ok
}

// Resolve is resolve for such a handler, on the host WithHost names; a
// negative status means sign in again.
func (s *Server) Resolve(ctx context.Context, v Viewer, key string) (string, int) {
	return s.resolve(ctx, v, key)
}

// resolve finds key's bench ID in the viewer's inventory: 200 and the ID,
// 404 when the viewer sees no bench of that key (or the key is malformed),
// 401 when benchd says the session is not live, or 502 when benchd cannot
// answer.
func (s *Server) resolve(ctx context.Context, v Viewer, key string) (string, int) {
	if !benchKeyShape.MatchString(key) {
		return "", http.StatusNotFound
	}
	o := webproto.Observation{Operation: webproto.OpInventory}
	for range maxInventoryPages {
		raw, err := json.Marshal(o)
		if err != nil {
			return "", http.StatusBadGateway
		}
		got, _, status, code := s.observe(ctx, v, o, raw)
		if status == statusSignIn {
			return "", statusSignIn
		}
		switch code {
		case "":
		case webproto.CodeNotFound:
			return "", http.StatusNotFound
		case webproto.CodeForbidden:
			return "", http.StatusUnauthorized
		default:
			return "", http.StatusBadGateway
		}
		list := got.Result.(*webproto.InventoryResult)
		for _, item := range list.Items {
			if item.Key == key {
				return item.BenchID, http.StatusOK
			}
		}
		if list.Complete || list.NextCursor == "" {
			break
		}
		o.Cursor, o.Snapshot = list.NextCursor, got.Snapshot
	}
	return "", http.StatusNotFound
}
