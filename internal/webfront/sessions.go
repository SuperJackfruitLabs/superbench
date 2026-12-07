package webfront

// Host sessions (decision 3). The browser's __Host-sb_session is the
// front's own handle, random and held only in memory, standing for the
// viewer: the principal, the current ID token with its nonce and lifetime,
// and a session handle per host. A host's session is opened the first time
// the viewer needs that host; a quiet re-sign-in renews every host opened.
// An ID token is handed to each host at most once, and never past its
// lifetime: a host that needs one the front can no longer give answers
// webserver.ErrSignInAgain, which starts a quiet re-sign-in. A call that
// presents a token or ends a host session runs to its end (the door's own
// timeout bounds it) even when the viewer leaves, so a reload does not
// spend a token unheard. Host handles,
// tokens and nonces are never logged and never reach the browser.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webdoor"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webserver"
)

const (
	// maxViewers bounds the table, as bench-web bounds its own.
	maxViewers = 1024
	// tokenMargin: a token this close to its expiry is no longer presented,
	// so it cannot lapse on the way to a host.
	tokenMargin  = 30 * time.Second
	pathSessions = "/v2/web/sessions"
	pathObserve  = "/v2/web/observe"
	pathConfig   = "/v2/web/config"
	pathStream   = "/v2/web/stream"
)

// ErrHostRefused is a host that refused to open, renew or end a session
// (its refusal code follows). A refusal of the viewer's token with any code
// but unavailable is also a webserver.ErrRefused: the viewer's streams from
// that host end until the viewer signs in again. Any refusal of a reopen,
// unavailable included, is remembered against the current token, so later
// calls with that token fail the same way until the next token.
var ErrHostRefused = errors.New("webfront: host refused the session")

// refusal is ErrHostRefused for host's code, and webserver.ErrRefused too
// unless the code is unavailable (a host busy or off the contract).
func refusal(host, code string) error {
	if code == webproto.CodeUnavailable {
		return fmt.Errorf("%w: %s: %s", ErrHostRefused, host, code)
	}
	return fmt.Errorf("%w: %s: %s (%w)", ErrHostRefused, host, code, webserver.ErrRefused)
}

// Door reaches the hosts: webdoor's Pool in a running front.
type Door interface {
	Do(ctx context.Context, host string, req webproto.RelayRequest) (webproto.RelayReply, error)
}

// Sessions is a workspace front's viewers and their host sessions. It is
// the webserver.Relayer of workspace mode: bench-web signs in, observes and
// signs out through it as through benchd's socket.
type Sessions struct {
	door   Door
	issuer Issuer
	hosts  []Host
	byName map[string]Host
	now    func() time.Time

	mu      sync.Mutex
	viewers map[string]*viewer

	healthMu sync.Mutex
	health   map[string]string // host → why it was last unreadable ("" readable)

	flightMu sync.Mutex
	flights  map[string]*flight // front handle → its merged read in flight
	reads    chan struct{}      // a slot per merged read in flight (maxMergedReads)
}

var _ webserver.Relayer = (*Sessions)(nil)

// NewSessions is the front's sessions for c's hosts, reached through door.
func NewSessions(c Config, door Door, now func() time.Time) *Sessions {
	s := &Sessions{door: door, issuer: c.Issuer, hosts: c.Hosts, byName: map[string]Host{}, now: now, viewers: map[string]*viewer{}, health: map[string]string{},
		flights: map[string]*flight{}, reads: make(chan struct{}, maxMergedReads)}
	for _, h := range c.Hosts {
		s.byName[h.Name] = h
	}
	return s
}

// idToken is one ID token from the issuer, with its nonce, the end of its
// lifetime and the hosts it was handed to.
type idToken struct {
	raw, nonce string
	until      time.Time
	presented  map[string]bool
}

// viewer is one front session. mu guards the fields; a slot's own lock is
// taken before mu, never while holding it.
type viewer struct {
	mu        sync.Mutex
	principal string
	source    string
	expiresAt time.Time
	token     idToken
	slots     map[string]*slot
	ended     bool
}

// slot is the viewer's session on one host. mu is held across a call that
// opens or renews it, so one call at a time presents a token there.
type slot struct {
	mu        sync.Mutex
	handle    string // "" while none is open
	principal string // the host's name for the viewer, once known
	refused   string // the last token this host refused (it answered: not spent unheard)
	code      string // its refusal code
}

// claim hands out the current token for host unless it already went there,
// is (nearly) past its lifetime, or the session ended.
func (v *viewer) claim(host string, now time.Time) (idToken, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	t := v.token
	if v.ended || t.raw == "" || t.presented[host] || !now.Before(t.until.Add(-tokenMargin)) {
		return idToken{}, false
	}
	t.presented[host] = true
	return t, true
}

// unclaim is for a call that provably sent nothing (the host's key did not
// match its pin, or the host is unknown to the door).
func (v *viewer) unclaim(host string, t idToken, err error) {
	if !errors.Is(err, webdoor.ErrHostKey) && !errors.Is(err, webdoor.ErrUnknownHost) {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.token.raw == t.raw {
		delete(v.token.presented, host)
	}
}

// beforeSlotLock is a test seam: fallback calls it between finding a slot
// and locking it.
var beforeSlotLock = func(host string) {}

// slot is the viewer's slot for host, made on first use; nil once ended.
func (v *viewer) slot(host string) *slot {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ended {
		return nil
	}
	sl := v.slots[host]
	if sl == nil {
		sl = &slot{}
		v.slots[host] = sl
	}
	return sl
}

// refusedHere reports whether host refused the current token.
func (v *viewer) refusedHere(sl *slot) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return sl.refused != "" && sl.refused == v.token.raw
}

func (v *viewer) isEnded() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.ended
}

// SignIn opens a front session, or renews the one named session, with the
// ID token in body (bench-web's callback). It answers as benchd's
// /v2/web/sessions does, with the front's handle in place of a host's.
func (s *Sessions) SignIn(ctx context.Context, source netip.Addr, session string, body []byte) (int, []byte, error) {
	src := source.Unmap().WithZone("").String()
	if !source.IsValid() || !webproto.ValidSource(src) {
		return 0, nil, errors.New("web relay: the viewer has no IP address")
	}
	req, err := webproto.ParseSessionRequest(body)
	if err != nil {
		return reply(webproto.OperationSession, nil, webproto.CodeInvalidRequest)
	}
	// A front signs in with its issuer only, never with a key link.
	if req.OIDC == nil || req.OIDC.Issuer != s.issuer.Name {
		return reply(webproto.OperationSession, nil, webproto.CodeInvalidToken)
	}
	until, ok := tokenUntil(req.OIDC.IDToken)
	now := s.now()
	if !ok || !now.Before(until.Add(-tokenMargin)) {
		return reply(webproto.OperationSession, nil, webproto.CodeInvalidToken)
	}
	t := idToken{raw: req.OIDC.IDToken, nonce: req.OIDC.Nonce, until: until, presented: map[string]bool{}}
	var (
		got  webproto.Session
		code string
	)
	if v := s.get(session, now); v != nil {
		got, code = s.renew(ctx, v, session, src, t)
	} else {
		got, code = s.open(ctx, src, t)
	}
	if code != "" {
		return reply(webproto.OperationSession, nil, code)
	}
	return reply(webproto.OperationSession, got, "")
}

// open is a new front session: the hosts in config order are asked to open
// one with t until one does, whose principal names the viewer.
func (s *Sessions) open(ctx context.Context, source string, t idToken) (webproto.Session, string) {
	handle, err := random()
	if err != nil {
		return webproto.Session{}, webproto.CodeUnavailable
	}
	failed := webproto.CodeInvalidToken
	slots := map[string]*slot{}
	for _, h := range s.hosts {
		t.presented[h.Name] = true
		got, code, err := s.present(ctx, h, "", source, t)
		if errors.Is(err, webdoor.ErrHostKey) {
			delete(t.presented, h.Name)
		}
		if code != "" {
			slots[h.Name] = &slot{refused: t.raw, code: code}
		}
		if err != nil || code != "" {
			if err != nil || code == webproto.CodeUnavailable {
				failed = webproto.CodeUnavailable
			}
			continue
		}
		slots[h.Name] = &slot{handle: got.Session, principal: got.Principal}
		v := &viewer{principal: got.Principal, source: source, expiresAt: got.ExpiresAt, token: t, slots: slots}
		s.put(handle, v)
		return webproto.Session{Session: handle, Principal: v.principal, ExpiresAt: v.expiresAt, GrantsUntil: got.GrantsUntil}, ""
	}
	return webproto.Session{}, failed
}

// renew presents t to every host v has opened, each with its handle. A host
// that answers forbidden, or names another principal, makes it forbidden
// (another person's token) and t is not kept; else one renewed host keeps t
// as the current token. When no opened host could be reached, t may renew
// the viewer through an unopened host instead (fallback).
func (s *Sessions) renew(ctx context.Context, v *viewer, handle, source string, t idToken) (webproto.Session, string) {
	ctx = context.WithoutCancel(ctx)
	v.mu.Lock()
	slots := make(map[string]*slot, len(v.slots))
	for name, sl := range v.slots {
		slots[name] = sl
	}
	v.mu.Unlock()
	type outcome struct {
		host  string
		until time.Time
		code  string // "" renewed; a refusal code, or unavailable
		sent  bool
		// reached: the host answered (a door error is not an answer).
		reached bool
	}
	out := make(chan outcome, len(slots))
	var wg sync.WaitGroup
	for name, sl := range slots {
		wg.Go(func() {
			sl.mu.Lock()
			defer sl.mu.Unlock()
			if v.isEnded() || sl.principal == "" {
				out <- outcome{host: name, code: webproto.CodeUnavailable}
				return
			}
			got, code, err := s.present(ctx, s.byName[name], sl.handle, source, t)
			o := outcome{host: name, code: code, sent: !errors.Is(err, webdoor.ErrHostKey), reached: err == nil}
			switch {
			case err != nil:
				o.code = webproto.CodeUnavailable
			case code == webproto.CodeForbidden:
			case code != "":
				sl.refused, sl.code = t.raw, code
			case got.Principal != sl.principal:
				// The old session had ended and the host opened one for the
				// token's principal, who is someone else: end it.
				s.endHost(ctx, name, got.Session)
				sl.handle, o.code = "", webproto.CodeForbidden
			default:
				sl.handle, o.until = got.Session, got.GrantsUntil
			}
			out <- o
		})
	}
	wg.Wait()
	close(out)
	var until time.Time
	code := webproto.CodeInvalidToken
	renewed, forbidden, reached := false, false, false
	for o := range out {
		if o.sent {
			t.presented[o.host] = true
		}
		reached = reached || o.reached
		switch o.code {
		case "":
			renewed = true
			if until.IsZero() || o.until.Before(until) {
				until = o.until
			}
		case webproto.CodeForbidden:
			forbidden = true
		case webproto.CodeUnavailable:
			code = webproto.CodeUnavailable
		}
	}
	switch {
	case forbidden:
		return webproto.Session{}, webproto.CodeForbidden
	case !renewed && !reached:
		var ok bool
		if until, ok = s.fallback(ctx, v, source, t); !ok {
			return webproto.Session{}, webproto.CodeUnavailable
		}
	case !renewed:
		return webproto.Session{}, code
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.token, v.source = t, source
	return webproto.Session{Session: handle, Principal: v.principal, ExpiresAt: v.expiresAt, GrantsUntil: until}, ""
}

// fallback renews v with t through the first unopened host, in config
// order, that opens a session with it, when v already holds a principal
// under that host's issuer name: that principal must be the one the host
// names, else the host's session is ended and the renewal fails. It answers
// the session's grants end.
func (s *Sessions) fallback(ctx context.Context, v *viewer, source string, t idToken) (time.Time, bool) {
	v.mu.Lock()
	slots := maps.Clone(v.slots)
	v.mu.Unlock()
	held := map[string]string{}   // issuer name → the viewer's principal there
	for name, sl := range slots { // slot locks are never taken under v.mu
		sl.mu.Lock()
		if sl.principal != "" {
			held[s.byName[name].IssuerName] = sl.principal
		}
		sl.mu.Unlock()
	}
	for _, h := range s.hosts {
		want, ok := held[h.IssuerName]
		if !ok || t.presented[h.Name] {
			continue
		}
		sl := v.slot(h.Name)
		if sl == nil {
			return time.Time{}, false
		}
		beforeSlotLock(h.Name)
		sl.mu.Lock()
		// The viewer may have signed out meanwhile: its sign-out ended
		// this slot's host session before this lock was taken.
		if v.isEnded() {
			sl.mu.Unlock()
			return time.Time{}, false
		}
		if sl.principal != "" {
			sl.mu.Unlock()
			continue
		}
		t.presented[h.Name] = true
		got, code, err := s.present(ctx, h, "", source, t)
		switch {
		case errors.Is(err, webdoor.ErrHostKey):
			delete(t.presented, h.Name)
		case code != "":
			sl.refused, sl.code = t.raw, code
		case err != nil:
		case got.Principal != want:
			s.endHost(ctx, h.Name, got.Session)
			sl.mu.Unlock()
			return time.Time{}, false
		default:
			sl.handle, sl.principal = got.Session, got.Principal
			sl.mu.Unlock()
			return got.GrantsUntil, true
		}
		sl.mu.Unlock()
	}
	return time.Time{}, false
}

// Do answers bench-web's other calls: the front's config (the workspace
// issuer), the end of a front session, and an observation or a stream call
// on the host webserver.WithHost named.
func (s *Sessions) Do(ctx context.Context, method, path, session string, body []byte) (int, []byte, error) {
	switch {
	case method == http.MethodPost && path == pathConfig:
		i := s.issuer
		return reply(webproto.OperationConfig, webproto.Config{Issuers: []webproto.ConfigIssuer{{Name: i.Name, Issuer: i.Issuer,
			AuthorizationEndpoint: i.AuthorizationEndpoint, TokenEndpoint: i.TokenEndpoint, ClientID: i.ClientID}}}, "")
	case method == http.MethodDelete && path == pathSessions:
		return s.end(ctx, session)
	case method == http.MethodPost && (path == pathObserve || path == pathStream):
		host := webserver.HostOf(ctx)
		if host == "" {
			return 0, nil, errors.New("web relay: an observation names no host")
		}
		r, err := s.observe(ctx, session, host, path, body)
		return r.Status, r.Body, err
	}
	return 0, nil, fmt.Errorf("web relay: %s %q is not a front route", method, path)
}

// observe sends one observation (or stream call, at path) to host with the
// viewer's session there, opening it first if needed. A host's forbidden (its session is not live)
// reopens it once; a second, or a reopen that needs a token the front
// cannot give, is ErrSignInAgain.
func (s *Sessions) observe(ctx context.Context, handle, name, path string, body []byte) (webproto.RelayReply, error) {
	host, ok := s.byName[name]
	if !ok {
		return webproto.RelayReply{}, webdoor.ErrUnknownHost
	}
	v := s.get(handle, s.now())
	if v == nil {
		return webproto.RelayReply{}, webserver.ErrSignInAgain
	}
	dead := ""
	for range 2 {
		h, err := s.hostSession(ctx, v, host, dead)
		if err != nil {
			return webproto.RelayReply{}, err
		}
		r, err := s.door.Do(ctx, name, webproto.RelayRequest{Method: http.MethodPost, Path: path, Session: h, Body: body})
		if err != nil || r.Status != http.StatusForbidden {
			return r, err
		}
		dead = h
	}
	if sl := v.slot(name); sl != nil {
		sl.mu.Lock()
		if sl.handle == dead {
			sl.handle = ""
		}
		sl.mu.Unlock()
	}
	return webproto.RelayReply{}, webserver.ErrSignInAgain
}

// hostSession is v's handle on host, opening a session with the current
// token when there is none. dead, a handle the host just refused, is
// dropped first unless another call already replaced it.
func (s *Sessions) hostSession(ctx context.Context, v *viewer, host Host, dead string) (string, error) {
	sl := v.slot(host.Name)
	if sl == nil {
		return "", webserver.ErrSignInAgain
	}
	sl.mu.Lock()
	defer sl.mu.Unlock()
	if v.isEnded() { // signed out after the slot was found
		return "", webserver.ErrSignInAgain
	}
	if dead != "" && sl.handle == dead {
		sl.handle = ""
	}
	if sl.handle != "" {
		return sl.handle, nil
	}
	t, ok := v.claim(host.Name, s.now())
	if !ok {
		// A host that refused the current token stays refused until the
		// next token; one the front can no longer open is unreachable
		// while its door is (a config call carries no session or token);
		// once it answers, the viewer signs in again.
		if v.refusedHere(sl) {
			return "", refusal(host.Name, sl.code)
		}
		if _, err := s.door.Do(ctx, host.Name, webproto.RelayRequest{Method: http.MethodPost, Path: pathConfig}); err != nil {
			return "", err
		}
		return "", webserver.ErrSignInAgain
	}
	v.mu.Lock()
	source := v.source
	v.mu.Unlock()
	got, code, err := s.present(ctx, host, "", source, t)
	switch {
	case err != nil:
		v.unclaim(host.Name, t, err)
		return "", err
	case code != "":
		sl.refused, sl.code = t.raw, code
		return "", refusal(host.Name, code)
	case sl.principal != "" && got.Principal != sl.principal:
		s.endHost(context.WithoutCancel(ctx), host.Name, got.Session)
		return "", webserver.ErrSignInAgain
	}
	sl.handle, sl.principal = got.Session, got.Principal
	return sl.handle, nil
}

// present is POST /v2/web/sessions on host with t, under the host's own
// name for the issuer, renewing handle when it is not empty. It returns the
// session, or the host's refusal code, or the door's error.
func (s *Sessions) present(ctx context.Context, host Host, handle, source string, t idToken) (webproto.Session, string, error) {
	ctx = context.WithoutCancel(ctx)
	// Built here: webproto.OIDCLogin refuses to marshal an ID token.
	type oidc struct {
		Issuer  string `json:"issuer"`
		IDToken string `json:"id_token"`
		Nonce   string `json:"nonce"`
	}
	body, err := json.Marshal(struct {
		Version string `json:"version"`
		OIDC    oidc   `json:"oidc"`
	}{webproto.SessionVersion, oidc{host.IssuerName, t.raw, t.nonce}})
	if err != nil {
		return webproto.Session{}, "", err
	}
	r, err := s.door.Do(ctx, host.Name, webproto.RelayRequest{Method: http.MethodPost, Path: pathSessions, Session: handle, Source: source, Body: body})
	if err != nil {
		s.note(host.Name, unreachable(err))
		return webproto.Session{}, "", err
	}
	s.note(host.Name, "")
	got, err := webproto.ParseSessionReply(r.Body)
	var refusal *webproto.APIError
	switch {
	case errors.As(err, &refusal):
		return webproto.Session{}, refusal.Code, nil
	case err != nil:
		return webproto.Session{}, webproto.CodeUnavailable, nil
	}
	sess, ok := got.(*webproto.Session)
	if !ok {
		return webproto.Session{}, webproto.CodeUnavailable, nil
	}
	return *sess, "", nil
}

// end ends the front session: the front forgets it first, then every host
// session it opened is ended (DELETE to each, all of them even when one
// fails). A host that does not end its session fails the sign-out; it ends
// there on its own when idle.
func (s *Sessions) end(ctx context.Context, handle string) (int, []byte, error) {
	s.mu.Lock()
	v := s.viewers[handle]
	delete(s.viewers, handle)
	s.mu.Unlock()
	if v == nil {
		return reply(webproto.OperationSessionEnd, nil, webproto.CodeNotFound)
	}
	if err := s.endViewer(context.WithoutCancel(ctx), v); err != nil {
		return 0, nil, err
	}
	return reply(webproto.OperationSessionEnd, struct{}{}, "")
}

// endViewer marks v ended and ends every host session it opened, all at
// once; the first host that did not end its session is the error.
func (s *Sessions) endViewer(ctx context.Context, v *viewer) error {
	v.mu.Lock()
	v.ended = true
	slots := v.slots
	v.mu.Unlock()
	errs := make(chan error, len(slots))
	var wg sync.WaitGroup
	for _, host := range s.hosts {
		name, sl := host.Name, slots[host.Name]
		if sl == nil {
			continue
		}
		wg.Go(func() {
			sl.mu.Lock()
			h := sl.handle
			sl.handle = ""
			sl.mu.Unlock()
			if h != "" {
				errs <- s.endHost(ctx, name, h)
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// EndWithin bounds EndAll at bench-web's shutdown.
const EndWithin = 3 * time.Second

// EndAll ends every viewer's host sessions at once, as bench-web stops, so
// the hosts do not hold them until they idle out. It returns when all are
// ended or ctx is done, whichever is first.
func (s *Sessions) EndAll(ctx context.Context) {
	s.mu.Lock()
	viewers := s.viewers
	s.viewers = map[string]*viewer{}
	s.mu.Unlock()
	var wg sync.WaitGroup
	for _, v := range viewers {
		wg.Go(func() { s.endViewer(ctx, v) })
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// endHost ends one host session; one the host no longer has is ended.
func (s *Sessions) endHost(ctx context.Context, host, handle string) error {
	r, err := s.door.Do(ctx, host, webproto.RelayRequest{Method: http.MethodDelete, Path: pathSessions, Session: handle})
	if err != nil {
		return err
	}
	var refusal *webproto.APIError
	if _, err := webproto.ParseSessionReply(r.Body); err != nil && !(errors.As(err, &refusal) && refusal.Code == webproto.CodeNotFound) {
		return fmt.Errorf("%w: %s did not end its session", ErrHostRefused, host)
	}
	return nil
}

// get is the live front session for handle; an ended one is forgotten.
func (s *Sessions) get(handle string, now time.Time) *viewer {
	if !webproto.ValidHandle(handle) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.viewers[handle]
	if v != nil && !now.Before(v.expiresAt) {
		delete(s.viewers, handle)
		return nil
	}
	return v
}

// put records v; a full table drops expired sessions, then the one ending
// soonest, whose host sessions are ended in the background (an expired
// one's end there on their own).
func (s *Sessions) put(handle string, v *viewer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.viewers) >= maxViewers {
		now, soonest := s.now(), ""
		for h, o := range s.viewers {
			if !now.Before(o.expiresAt) {
				delete(s.viewers, h)
			} else if soonest == "" || o.expiresAt.Before(s.viewers[soonest].expiresAt) {
				soonest = h
			}
		}
		if len(s.viewers) >= maxViewers {
			old := s.viewers[soonest]
			delete(s.viewers, soonest)
			go s.endViewer(context.Background(), old)
		}
	}
	s.viewers[handle] = v
}

// tokenUntil is the end of an ID token's lifetime, its exp claim. The front
// verifies nothing (each host does); it reads exp only to stop presenting a
// token, so a token without one is never presented.
func tokenUntil(raw string) (time.Time, bool) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp *int64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Exp == nil || *claims.Exp <= 0 {
		return time.Time{}, false
	}
	return time.Unix(*claims.Exp, 0), true
}

// random is a front session handle: 32 random bytes, base64url.
func random() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// messages are the refusals' fixed texts.
var messages = map[string]string{
	webproto.CodeInvalidRequest: "The sign-in request is malformed.",
	webproto.CodeInvalidToken:   "The sign-in was not accepted.",
	webproto.CodeForbidden:      "This browser's session belongs to someone else.",
	webproto.CodeNotFound:       "No such session.",
	webproto.CodeUnavailable:    "No host could take the sign-in.",
}

// reply is a web session or config reply as benchd encodes one.
func reply(op string, result any, code string) (int, []byte, error) {
	e := webproto.Envelope{Version: webproto.SessionVersion, Operation: op, OK: code == "", Result: result}
	status := http.StatusOK
	if code != "" {
		e.Result, e.Error, status = nil, &webproto.APIError{Code: code, Message: messages[code]}, webproto.SessionStatus(code)
	}
	raw, err := webproto.EncodeSessionReply(e)
	if err != nil {
		return 0, nil, err
	}
	return status, raw, nil
}
