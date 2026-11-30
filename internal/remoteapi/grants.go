package remoteapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

// grantOperation is the grant operation raw names, for the reply envelope of
// a refusal before the request is parsed; "" when it names none. It is not
// trusted for anything else.
func grantOperation(raw []byte) string {
	var peek struct{ Operation string }
	_ = json.Unmarshal(raw, &peek)
	switch peek.Operation {
	case remoteproto.OperationGrantAdd, remoteproto.OperationGrantRemove, remoteproto.OperationGrantList:
		return peek.Operation
	}
	return ""
}

// caller admits the grant and watch routes: watchers on, then an operator or
// coordinator uid. It replies itself and returns false on a refusal. Neither
// check opens the state.
func (h Handler) caller(w http.ResponseWriter, uid uint32, op string) (remotestate.Caller, bool) {
	if !h.Watchers {
		reply(w, op, 404, nil, "watchers_off", "remote watchers are off")
		return remotestate.Caller{}, false
	}
	if h.Caller != nil {
		if c, ok := h.Caller(uid); ok {
			return c, true
		}
	}
	reply(w, op, 403, nil, "forbidden", "operator or coordinator authority required")
	return remotestate.Caller{}, false
}

func (h Handler) grants(w http.ResponseWriter, r *http.Request, uid uint32, admit func(*http.Request) error) {
	// The route's operations share one path, so the body is read (bounded)
	// before the caller is checked, to name the operation in a refusal.
	raw, ok := read(w, r, "")
	if !ok {
		return
	}
	op := grantOperation(raw)
	c, ok := h.caller(w, uid, op)
	if !ok {
		return
	}
	req, err := remoteproto.ParseGrantRequest(raw)
	if err != nil {
		reply(w, op, 400, nil, "invalid_request", "invalid remote grant request")
		return
	}
	m, ok := h.state(w, r, op, admit)
	if !ok {
		return
	}
	switch op {
	case remoteproto.OperationGrantAdd:
		var expires time.Time
		if req.ExpiresAt != "" {
			expires, _ = time.Parse(time.RFC3339, req.ExpiresAt) // ParseGrantRequest checked it
		}
		g, err := m.AddGrant(c, req.Principal, req.Scope, req.Key, expires)
		if err != nil {
			refuseGrant(w, op, err)
			return
		}
		reply(w, op, 200, wireGrant(g), "", "")
	case remoteproto.OperationGrantRemove:
		g, err := m.RemoveGrant(c, req.GrantID)
		if err != nil {
			refuseGrant(w, op, err)
			return
		}
		reply(w, op, 200, wireGrant(g), "", "")
	default: // grant_list
		gs, err := m.ListGrants(c, req.Principal, req.Key)
		if err != nil {
			refuseGrant(w, op, err)
			return
		}
		slices.Reverse(gs) // ListGrants is oldest first
		out := remoteproto.GrantList{Grants: []remoteproto.Grant{}}
		for _, g := range gs[:min(len(gs), remoteproto.MaxGrantList)] {
			out.Grants = append(out.Grants, wireGrant(g))
		}
		reply(w, op, 200, out, "", "")
	}
}

func wireGrant(g remotegrant.Grant) remoteproto.Grant {
	return remoteproto.Grant{GrantID: g.ID, Principal: g.Principal, Scope: g.Scope, Mode: g.Mode, CreatedBy: g.CreatedBy,
		CreatedAt: remoteproto.Stamp(g.CreatedAt), ExpiresAt: remoteproto.Stamp(g.ExpiresAt), RemovedAt: remoteproto.Stamp(g.RemovedAt)}
}

// refuseGrant maps a grant or watch refusal to a static reply. An unknown
// workspace and an unknown grant have distinct codes, and neither is
// watchers_off. Anything unrecognised is unavailable, never a success.
func refuseGrant(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, bench.ErrNotFound):
		reply(w, op, 404, nil, "workspace_not_found", "unknown workspace")
	case errors.Is(err, remotegrant.ErrNotFound):
		reply(w, op, 404, nil, "not_found", "unknown grant")
	case errors.Is(err, remotegrant.ErrGrant):
		reply(w, op, 400, nil, "invalid_request", "invalid remote grant")
	case errors.Is(err, remotestate.ErrForbidden):
		reply(w, op, 403, nil, "forbidden", "grant not permitted for this caller")
	case errors.Is(err, remotestate.ErrConflict):
		reply(w, op, 409, nil, "conflict", "workspace is not watchable")
	default:
		reply(w, op, 503, nil, "unavailable", "remote access unavailable")
	}
}
