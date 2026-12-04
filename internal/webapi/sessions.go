package webapi

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"net/netip"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteoidc"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/websession"
)

const (
	methodOIDC = "oidc"
	methodKey  = "key"
)

// identity is a sign-in's outcome: who, how, and the grants it brought.
type identity struct {
	principal, method string
	grants            []remotegrant.Grant
	until             time.Time // issuer grants' end; zero for a listed key
}

// signIn opens a session, or renews the one the session header names when
// the new sign-in maps to the same principal by the same method. via is the
// path it came through ("socket" or "relay:<name>"): the session is bound to
// it, its audit row records it, and its failures count in via's own limits.
func (h *Handler) signIn(w http.ResponseWriter, r *http.Request, via string, admit func(*http.Request) error) {
	const op = webproto.OperationSession
	raw, ok := body(r)
	if !ok {
		h.refuseSession(w, op, webproto.CodeInvalidRequest)
		return
	}
	req, err := webproto.ParseSessionRequest(raw)
	source := r.Header.Get(webproto.HeaderSource)
	if err != nil || !webproto.ValidSource(source) {
		h.refuseSession(w, op, webproto.CodeInvalidRequest)
		return
	}
	// A source with too many failed sign-ins is refused before anything is
	// verified or redeemed; the contract's reply is unavailable.
	from := netip.MustParseAddr(source)
	if !h.limits.allow(via, from) {
		h.refuseSession(w, op, webproto.CodeUnavailable)
		return
	}
	m, _, _, ok := h.serving()
	if !ok || !admitted(r, admit) || m.Grants == nil {
		h.refuseSession(w, op, webproto.CodeUnavailable)
		return
	}
	var id identity
	code := ""
	switch {
	case req.OIDC != nil:
		id, code = h.oidc(r.Context(), m, *req.OIDC)
	case via != viaSocket:
		// A workspace front signs in with the issuer only. Its key code is
		// refused unredeemed, with the reply an unusable code gets.
		code = webproto.CodeInvalidToken
	default:
		id, code = h.keyLogin(m, req.KeyLogin.Code)
	}
	if code == webproto.CodeInvalidToken {
		h.limits.fail(via, from)
	}
	if code != "" {
		h.refuseSession(w, op, code)
		return
	}
	if handle := r.Header.Get(webproto.HeaderSession); handle != "" {
		if s, live := h.sessions.Get(handle, via); live {
			if s.Principal != id.principal || s.Method != id.method {
				h.refuseSession(w, op, webproto.CodeForbidden)
				return
			}
			if err := h.sessions.Renew(handle, id.grants, id.until); err != nil {
				h.refuseSession(w, op, webproto.CodeNotFound)
				return
			}
			h.replySession(w, op, reply(s, id))
			return
		}
	}
	s, err := h.sessions.Open(websession.Session{Principal: id.principal, Method: id.method, Source: source, Via: via, Grants: id.grants, GrantsUntil: id.until})
	if err != nil {
		h.refuseSession(w, op, webproto.CodeUnavailable)
		return
	}
	row := remoteschema.WebSession{ID: publicID(s.ID), Principal: s.Principal, Method: s.Method, Source: s.Source, Via: via, StartedAt: s.StartedAt}
	if err := m.Prep.Update(func(_ benchstate.Database, tx *sql.Tx) error { return remoteschema.InsertWebSession(tx, row) }); err != nil {
		log.Printf("web: session not audited, not opened: %v", err)
		h.sessions.End(s.ID, "revoked")
		h.refuseSession(w, op, webproto.CodeUnavailable)
		return
	}
	log.Printf("web: session %s opened for %s (%s from %s via %s)", row.ID, s.Principal, s.Method, s.Source, via)
	h.replySession(w, op, reply(s, id))
}

// reply is the session reply: a listed key's grants last the session.
func reply(s websession.Session, id identity) webproto.Session {
	end := s.StartedAt.Add(websession.AbsoluteLimit)
	until := id.until
	if until.IsZero() || until.After(end) {
		until = end
	}
	return webproto.Session{Session: s.ID, Principal: s.Principal, ExpiresAt: end, GrantsUntil: until}
}

// oidc verifies a web ID token for the named issuer and caches the read
// grants its rules earn, each ending one watcher certificate's validity
// after the verification, so the content scopes admit them.
func (h *Handler) oidc(ctx context.Context, m remotestate.Manager, o webproto.OIDCLogin) (identity, string) {
	if h.verifier == nil || !m.OIDC || m.Policy == nil {
		return identity{}, webproto.CodeUnavailable
	}
	p := m.Policy.Load()
	got, err := h.verifier.VerifyWeb(ctx, p, []byte(o.IDToken), o.Nonce)
	var refused remoteoidc.Refusal
	switch {
	case errors.As(err, &refused):
		log.Printf("web: sign-in refused: %s %s", named(refused.Issuer), refused.Class)
		return identity{}, webproto.CodeInvalidToken
	case err != nil:
		return identity{}, webproto.CodeUnavailable
	case got.Issuer != o.Issuer:
		log.Printf("web: sign-in refused: %s names another issuer", named(got.Issuer))
		return identity{}, webproto.CodeInvalidToken
	}
	until := h.now().Add(remoteca.WatcherValidity).Truncate(time.Second)
	var earned []remotegrant.Grant
	for _, g := range got.Grants {
		if g.Mode == remotegrant.ModeRead {
			earned = append(earned, remotegrant.IssuerGrant(g.CreatedBy, got.Principal, g.Mode, g.Scope, until))
		}
	}
	// Cached under the grant lock, only for rules the policy still has.
	cached, err := m.CacheWebGrants(earned)
	if err != nil {
		return identity{}, webproto.CodeUnavailable
	}
	return identity{principal: got.Principal, method: methodOIDC, grants: cached, until: until}, ""
}

// keyLogin redeems a one-time code from the listed-key web login.
func (h *Handler) keyLogin(m remotestate.Manager, code string) (identity, string) {
	if !m.Keys {
		return identity{}, webproto.CodeUnavailable
	}
	principal, grants, ok := h.sessions.RedeemKeyCode(code)
	if !ok {
		return identity{}, webproto.CodeInvalidToken
	}
	return identity{principal: principal, method: methodKey, grants: grants}, ""
}

func named(issuer string) string {
	if issuer == "" {
		return "-"
	}
	return issuer
}

// signOut ends the session the header names, if via opened it.
func (h *Handler) signOut(w http.ResponseWriter, r *http.Request, via string, admit func(*http.Request) error) {
	const op = webproto.OperationSessionEnd
	m, _, _, ok := h.serving()
	if !ok || !admitted(r, admit) {
		h.refuseSession(w, op, webproto.CodeUnavailable)
		return
	}
	s, ok := h.sessions.SignOut(r.Header.Get(webproto.HeaderSession), via)
	if !ok {
		h.refuseSession(w, op, webproto.CodeNotFound)
		return
	}
	h.ended(m, s, "signed_out")
	h.replySession(w, op, struct{}{})
}

// ended finishes a session the store no longer holds, so no new scope can
// open for it: its scopes are closed and fenced, and its audit row ends
// with reason and the bytes it was sent.
func (h *Handler) ended(m remotestate.Manager, s websession.Session, reason string) {
	id := publicID(s.ID)
	h.closeScopes(m, s.ID)
	h.mu.Lock()
	sent := h.bytes[s.ID]
	delete(h.bytes, s.ID)
	delete(h.held, s.ID)
	h.mu.Unlock()
	err := m.Prep.Update(func(_ benchstate.Database, tx *sql.Tx) error {
		return remoteschema.EndWebSession(tx, id, reason, h.now(), sent)
	})
	if err != nil {
		log.Printf("web: session %s end not audited: %v", id, err)
	}
	log.Printf("web: session %s of %s ended: %s", id, s.Principal, reason)
}

// closeScopes closes the content scopes the runner holds for the session and
// fences every scope the state recorded for it.
func (h *Handler) closeScopes(m remotestate.Manager, handle string) {
	id := publicID(handle)
	_, runner, _, _ := h.serving()
	var err error
	if runner != nil {
		err = runner.End(id)
	}
	if err = errors.Join(err, m.FenceWebSession(id)); err != nil {
		log.Printf("web: session %s scopes not fenced: %v", id, err)
	}
}

// Sweep ends the sessions that ran out of idle or absolute time and fences
// the scopes of live sessions that lost a grant since their last call.
func (h *Handler) Sweep() {
	m, _, _, ok := h.serving()
	if !ok {
		return
	}
	for _, e := range h.sessions.Sweep() {
		h.ended(m, e.Session, e.Reason)
	}
	for _, s := range h.sessions.List() {
		h.track(m, s, h.grants(m, s))
	}
}

// grants is what the session's principal holds now: the operator's socket
// grants for it and, for an OIDC session, the issuer grants of its last
// sign-in while their rule is in the policy and cached; for a listed-key
// session, the key list's current grants of the keys it signed in with.
func (h *Handler) grants(m remotestate.Manager, s websession.Session) []remotegrant.Grant {
	if m.Grants == nil {
		return nil
	}
	now := h.now()
	var p remotepolicy.Policy
	if m.Policy != nil {
		p = m.Policy.Load()
	}
	var out []remotegrant.Grant
	keys := map[string]bool{}
	for _, g := range s.Grants {
		if s.Method == methodKey {
			keys[g.CreatedBy] = g.FromKeyList()
			continue
		}
		cached, ok := m.Grants.Get(g.ID)
		if ok && m.OIDC && cached.FromIssuer() && rule(p, g.CreatedBy) && g.Active(now) {
			out = append(out, g)
		}
	}
	for _, g := range m.Grants.All() {
		if g.Principal == s.Principal && g.Active(now) && (remotegrant.ByOperator(g) || s.Method == methodKey && m.Keys && keys[g.CreatedBy]) {
			out = append(out, g)
		}
	}
	return out
}

// rule reports whether createdBy names a rule of an issuer in p.
func rule(p remotepolicy.Policy, createdBy string) bool {
	for _, i := range p.Issuers {
		for _, r := range i.Rules {
			if remotegrant.IssuerCreator(i.Name, r.ID) == createdBy {
				return true
			}
		}
	}
	return false
}

// track records the grants the session holds now and, when one it held at
// its last call is gone, closes and fences its scopes: a scope opened under
// a removed grant is never used again, and the next content read opens a
// fresh one under a grant that still covers.
func (h *Handler) track(m remotestate.Manager, s websession.Session, grants []remotegrant.Grant) {
	now := map[string]bool{}
	for _, g := range grants {
		now[g.ID] = true
	}
	h.mu.Lock()
	lost := false
	for id := range h.held[s.ID] {
		lost = lost || !now[id]
	}
	if h.sessions.Live(s.ID) { // never recreated after ended
		h.held[s.ID] = now
	}
	h.mu.Unlock()
	if lost {
		h.closeScopes(m, s.ID)
	}
}

// Sessions lists the open web sessions for remote status: never a handle.
func (h *Handler) Sessions() []remoteproto.WebSession {
	out := []remoteproto.WebSession{}
	for _, s := range h.sessions.List() {
		out = append(out, remoteproto.WebSession{Principal: s.Principal, Method: s.Method, Source: s.Source, Via: s.Via, StartedAt: webproto.Stamp(s.StartedAt)})
	}
	return out
}
