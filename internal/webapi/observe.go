package webapi

import (
	"log"
	"net/http"
	"slices"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webread"
)

// observe answers one observation for the session the header names (one via
// opened; any other is refused as a dead one), with
// the grants its principal holds at this call. Every reply, a refusal
// included, is encoded by webproto.EncodeObservation; a bench the viewer
// cannot see and one that does not exist share one refusal, byte for byte.
func (h *Handler) observe(w http.ResponseWriter, r *http.Request, via string, admit func(*http.Request) error) {
	raw, ok := body(r)
	if !ok {
		h.refuseObservation(w, "", webproto.Observation{}, webproto.CodeInvalidRequest)
		return
	}
	req, err := webproto.ParseObservation(raw)
	if err != nil {
		h.refuseObservation(w, "", webproto.Observation{}, webproto.CodeInvalidRequest)
		return
	}
	handle := r.Header.Get(webproto.HeaderSession)
	s, live := h.sessions.Get(handle, via)
	if !live {
		h.refuseObservation(w, req.Operation, req, webproto.CodeForbidden)
		return
	}
	m, _, reader, ok := h.serving()
	if !ok || !admitted(r, admit) {
		h.refuseObservation(w, req.Operation, req, webproto.CodeUnavailable)
		return
	}
	grants := h.grants(m, s)
	h.track(m, s, grants)
	v := webread.Viewer{Principal: s.Principal, Grants: grants, Session: publicID(s.ID), HostWide: slices.ContainsFunc(grants, hostWide)}
	result, err := reader.Observe(r.Context(), v, req)
	// A sign-out, sweep or restart that ended the session while this call
	// read may have found no scope yet: close and fence whatever it opened.
	if !h.sessions.Live(handle) {
		h.closeScopes(m, handle)
	}
	var sent []byte
	if err != nil {
		sent = h.refuseObservation(w, req.Operation, req, webread.Code(err))
	} else if sent, err = webproto.EncodeObservation(req, 200, result); err != nil {
		log.Printf("web: %s reply not encoded: %v", req.Operation, err)
		sent = h.refuseObservation(w, req.Operation, req, webproto.CodeUnavailable)
	} else {
		write(w, 200, sent)
	}
	h.mu.Lock()
	if h.sessions.Live(s.ID) { // never recreated after ended
		h.bytes[s.ID] += int64(len(sent))
	}
	h.mu.Unlock()
}

// hostWide is an operator's host grant: what lets a viewer see host totals.
func hostWide(g remotegrant.Grant) bool {
	scope, err := remotegrant.ParseScope(g.Scope)
	return err == nil && scope.Host && remotegrant.ByOperator(g)
}

// config lists the issuers a viewer may sign in with: those with a web
// client, public values only. None while remote_oidc is off.
func (h *Handler) config(w http.ResponseWriter, r *http.Request, admit func(*http.Request) error) {
	const op = webproto.OperationConfig
	if r.Method != "POST" {
		h.refuseSession(w, op, webproto.CodeInvalidRequest)
		return
	}
	m, _, _, ok := h.serving()
	if !ok || !admitted(r, admit) {
		h.refuseSession(w, op, webproto.CodeUnavailable)
		return
	}
	out := webproto.Config{Issuers: []webproto.ConfigIssuer{}}
	if m.OIDC && m.Policy != nil && h.verifier != nil {
		for _, i := range m.Policy.Load().Issuers {
			if len(i.WebClientIDs) > 0 && len(out.Issuers) < 8 {
				out.Issuers = append(out.Issuers, webproto.ConfigIssuer{Name: i.Name, Issuer: i.Issuer, AuthorizationEndpoint: i.AuthorizationEndpoint, TokenEndpoint: i.TokenEndpoint, ClientID: i.WebClientIDs[0]})
			}
		}
	}
	h.replySession(w, op, out)
}
