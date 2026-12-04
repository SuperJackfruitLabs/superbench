// Package remoteapi serves benchd's /v2/remote/* socket routes: a writer
// certificate for an operator holding the lease token, remote status for
// operators and readers, and, while remote_watchers is on, watch grants and
// read-only watcher certificates for operators and coordinators, and, while
// remote_watchers or remote_keys is on, the operator's view and reload of the
// remote policy. The service owns peer authentication; this handler
// owns authorization by uid. A lease token read here is passed only to
// remotestate.Grant and never written to a reply, a log or an audit row.
package remoteapi

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteoidc"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

// StatusLimit bounds the audit rows remote status returns.
const StatusLimit = 50

type Handler struct {
	Authority          *remoteca.Authority
	State              func() (remotestate.Manager, error)
	Address            string
	PublicAddress      string // set only while the public listener serves: feature "public"
	Operators, Readers map[uint32]bool
	Extend             func(fingerprint string, c remoteca.Claims, until time.Time) // registry hook
	Now                func() time.Time
	Watchers           bool // remote_watchers is on
	Keys               bool // remote_keys is on
	OIDCOn             bool // remote_oidc is on
	// OIDC verifies the door's tokens: one Verifier for benchd's life, so its
	// replay set survives reloads. JWKS is its key source, which policy_show
	// reports each issuer's key set from.
	OIDC *remoteoidc.Verifier
	JWKS *remoteoidc.Source
	// Reload re-reads the remote policy file for policy_reload; nil refuses it.
	// Reloaded, when set, sees each policy once the state serves it.
	Reload   func() (remotepolicy.Policy, error)
	Reloaded func(remotepolicy.Policy)
	// Caller names a uid's role for the grant and watch routes; nil refuses
	// every uid.
	Caller func(uid uint32) (remotestate.Caller, bool)
	// Web is on: feature "web".
	Web bool
	// WebSessions, set only while web or web_relay is on, lists the open web
	// sessions.
	WebSessions func() []remoteproto.WebSession
	// RelayConns, set only while web_relay is on, lists the open relay
	// connections.
	RelayConns func() []remoteschema.RelayConn
	// WebLogin, set only while web is on, mints a one-time web sign-in link
	// for principal carrying grants, the listed key's read grants; nil is web
	// off for the door's web-login.
	WebLogin func(principal string, grants []remotegrant.Grant) (url string, err error)
}

// Serve routes one request. admit, when set, reserves the connection's normal
// admission after the request is authorized and parsed; a refusal is 503.
func (h Handler) Serve(w http.ResponseWriter, r *http.Request, uid uint32, admit func(*http.Request) error) {
	switch r.URL.Path {
	case "/v2/remote/credentials":
		h.credential(w, r, uid, admit)
	case "/v2/remote/status":
		h.status(w, r, uid, admit)
	case "/v2/remote/grants":
		h.grants(w, r, uid, admit)
	case "/v2/remote/watch":
		h.watch(w, r, uid, admit)
	case "/v2/remote/policy":
		h.policy(w, r, uid, admit)
	default:
		reply(w, "", 404, nil, "not_found", "unknown endpoint")
	}
}

// read checks the method and media type and reads at most MaxBody bytes. It
// replies itself and returns false on a refusal.
func read(w http.ResponseWriter, r *http.Request, operation string) ([]byte, bool) {
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		reply(w, operation, 405, nil, "invalid_request", "POST required")
		return nil, false
	}
	if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/json" {
		reply(w, operation, 415, nil, "invalid_request", "application/json required")
		return nil, false
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, remoteproto.MaxBody))
	if err != nil {
		reply(w, operation, 413, nil, "invalid_request", "request body too large")
		return nil, false
	}
	return raw, true
}

func (h Handler) now() time.Time {
	if h.Now == nil {
		return time.Now().UTC()
	}
	return h.Now().UTC()
}

func (h Handler) state(w http.ResponseWriter, r *http.Request, operation string, admit func(*http.Request) error) (remotestate.Manager, bool) {
	if admit != nil && admit(r) != nil {
		reply(w, operation, 503, nil, "unavailable", "connection limit reached")
		return remotestate.Manager{}, false
	}
	if h.Authority == nil || h.State == nil {
		reply(w, operation, 503, nil, "unavailable", "remote access unavailable")
		return remotestate.Manager{}, false
	}
	m, err := h.State()
	if err != nil {
		reply(w, operation, 503, nil, "unavailable", "remote access unavailable")
		return remotestate.Manager{}, false
	}
	return m, true
}

func (h Handler) credential(w http.ResponseWriter, r *http.Request, uid uint32, admit func(*http.Request) error) {
	const op = remoteproto.OperationCredential
	if !h.Operators[uid] {
		reply(w, op, 403, nil, "forbidden", "operator authority required")
		return
	}
	raw, ok := read(w, r, op)
	if !ok {
		return
	}
	req, err := remoteproto.ParseCredentialRequest(raw)
	if err != nil {
		reply(w, op, 400, nil, "invalid_request", "invalid remote credential request")
		return
	}
	fingerprint, err := remoteca.Fingerprint(req.PublicKey)
	if err != nil {
		reply(w, op, 400, nil, "invalid_request", "public key refused")
		return
	}
	m, ok := h.state(w, r, op, admit)
	if !ok {
		return
	}
	g, err := m.Grant(r.Context(), req.Key, req.LeaseToken)
	if err != nil {
		refuse(w, op, err)
		return
	}
	issued, fail := h.issueWriter(m, g, req.PublicKey, fingerprint)
	if fail != nil {
		reply(w, op, fail.status, nil, fail.code, fail.message)
		return
	}
	c := g.Claims
	// Built field by field: a composite literal of a type named Credential
	// reads as a process credential switch to the architecture pin.
	var out remoteproto.Credential
	out.Certificate, out.User, out.Address, out.PublicAddress = issued.Line, remoteca.Principal(c.BenchID), h.Address, h.PublicAddress
	out.HostKey, out.HostKeyFingerprint = h.Authority.HostKeyLine(), h.Authority.HostFingerprint()
	out.LeaseID, out.Generation, out.ValidBefore = c.LeaseID, c.Generation, stamp(issued.ValidBefore)
	out.WorkingDirectory = g.WorkingDirectory
	reply(w, op, 200, out, "", "")
}

// issueWriter is issueWatch for a lease writer: the socket credential route's
// and the door's. The record names the lease, its holder and, for a listed
// key, the grant and principal.
func (h Handler) issueWriter(m remotestate.Manager, g remotestate.Grant, publicKey, fingerprint string) (remoteca.Issued, *failure) {
	return h.issue(m, h.Authority.IssueWriter, g.Key, g.Holder, publicKey, fingerprint, g.Claims)
}

// refuse maps a grant refusal to a static reply. Anything unrecognised is
// unavailable, never a success.
func refuse(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, bench.ErrNotFound):
		reply(w, op, 404, nil, "not_found", "unknown workspace")
	case errors.Is(err, bench.ErrLease):
		reply(w, op, 403, nil, "forbidden", "lease token does not own the workspace lease")
	case errors.Is(err, remotestate.ErrUnavailable):
		reply(w, op, 503, nil, "unavailable", "remote access unavailable")
	case errors.Is(err, remotestate.ErrConflict):
		reply(w, op, 409, nil, "conflict", "lease is not usable for remote work")
	default:
		reply(w, op, 503, nil, "unavailable", "remote access unavailable")
	}
}

func (h Handler) status(w http.ResponseWriter, r *http.Request, uid uint32, admit func(*http.Request) error) {
	const op = remoteproto.OperationStatus
	if !h.Operators[uid] && !h.Readers[uid] {
		reply(w, op, 403, nil, "forbidden", "Unix peer is not authorized")
		return
	}
	raw, ok := read(w, r, op)
	if !ok {
		return
	}
	req, err := remoteproto.ParseStatusRequest(raw)
	if err != nil {
		reply(w, op, 400, nil, "invalid_request", "invalid remote status request")
		return
	}
	m, ok := h.state(w, r, op, admit)
	if !ok {
		return
	}
	s, err := m.Status(req.Key, StatusLimit)
	if errors.Is(err, bench.ErrNotFound) {
		reply(w, op, 404, nil, "not_found", "unknown workspace")
		return
	}
	if err != nil {
		reply(w, op, 503, nil, "unavailable", "remote status unavailable")
		return
	}
	out := remoteproto.Status{Address: h.Address, PublicAddress: h.PublicAddress, HostKeyFingerprint: h.Authority.HostFingerprint(), Remote: []remoteproto.RemoteExecution{}, Certificates: []remoteproto.Certificate{}, Sessions: []remoteproto.Session{}, Features: []string{"labels"}}
	if h.Keys {
		out.Features = []string{"keys", "labels"}
	}
	if h.OIDCOn {
		out.Features = append(out.Features, "oidc")
	}
	if h.PublicAddress != "" {
		out.Features = append(out.Features, "public")
	}
	if h.Watchers {
		out.Features = append(out.Features, "watchers")
	}
	if h.Web {
		out.Features = append(out.Features, "web")
	}
	if h.WebSessions != nil {
		out.WebSessions = h.WebSessions()
	}
	if h.RelayConns != nil {
		for _, c := range h.RelayConns() {
			out.RelayConnections = append(out.RelayConnections, remoteproto.RelayConnection{Relay: c.Relay, Fingerprint: c.Fingerprint, Source: c.Source, StartedAt: stamp(c.StartedAt), Channels: c.Channels})
		}
	}
	if w := s.Workspace; w != nil {
		out.Workspace = &remoteproto.WorkspaceLabels{Key: w.Key, BenchID: w.BenchID, Labels: w.Labels, LabelsBy: w.LabelsBy}
	}
	for _, e := range s.Remote {
		out.Remote = append(out.Remote, remoteproto.RemoteExecution(e))
	}
	for _, c := range s.Certificates {
		out.Certificates = append(out.Certificates, remoteproto.Certificate{Serial: c.Serial, Key: c.Key, BenchID: c.BenchID, LeaseID: c.LeaseID, Generation: c.Generation, ExecutionID: c.ExecutionID, Holder: c.Holder, Fingerprint: c.Fingerprint, IssuedAt: stamp(c.IssuedAt), ValidBefore: stamp(c.ValidBefore)})
	}
	for _, x := range s.Sessions {
		// A row from before schema 32 is a writer's: M1 and M2 had no other.
		access := x.Access
		if access == "" {
			access = "write"
		}
		out.Sessions = append(out.Sessions, remoteproto.Session{ID: x.ID, Serial: x.Serial, Key: x.Key, BenchID: x.BenchID, Fingerprint: x.Fingerprint, Source: x.Source, Kind: x.Kind, Access: access, GrantID: x.GrantID, Principal: x.Principal, CommandName: x.CommandName, StartedAt: stamp(x.StartedAt), EndedAt: stamp(x.EndedAt), BytesIn: x.BytesIn, BytesOut: x.BytesOut, EndReason: x.EndReason})
	}
	reply(w, op, 200, out, "", "")
}

// stamp is RFC 3339 UTC, or empty for the zero time.
func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// envelope is a reply body. ok is false for a refusal, and for a result that
// does not encode, which is then unavailable.
func envelope(operation string, ok bool, result any, code, message string) ([]byte, bool) {
	response := remoteproto.Response{Version: remoteproto.Version, Operation: operation, OK: ok}
	if ok {
		raw, err := json.Marshal(result)
		response.OK, response.Result, code, message = err == nil, raw, "unavailable", "reply not encoded"
	}
	if !response.OK {
		response.Result, response.Error = nil, &remoteproto.APIError{Code: code, Message: message}
	}
	body, _ := json.Marshal(response)
	return body, response.OK
}

func reply(w http.ResponseWriter, operation string, status int, result any, code, message string) {
	body, ok := envelope(operation, status == 200, result, code, message)
	if !ok && status == 200 {
		status = 503
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Second))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
