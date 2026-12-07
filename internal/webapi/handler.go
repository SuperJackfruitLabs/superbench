// Package webapi serves benchd's /v2/web/* socket routes for the web front
// end's relay: web sign-in and sign-out, the issuers a viewer may use, and
// read observations of benches, and the long-poll over a bench's terminal
// mirror (stream.go). Only the configured relay uid may call them
// on the socket, and a workspace front only over the relay subsystem
// (ServeRelay). Neither holds grants of its own: every call is decided for
// the principal bound to the web session it names, against that principal's
// grants at the time of the call. remoteaccess builds a Handler only while
// activation turns web or web_relay on, starts it once its state manager
// serves, routes /v2/web/ to it and hands it the relay subsystem's requests;
// a nil Handler is web off.
package webapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"io"
	"log"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteoidc"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotessh"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/termmirror"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webread"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/websession"
)

// SweepInterval is how often Start's sweep ends idle and expired sessions and
// fences the scopes of sessions whose grants went.
const SweepInterval = time.Minute

// Config is what New builds the routes from.
type Config struct {
	Store bench.Store
	// RelayUID is the only peer uid the routes answer.
	RelayUID uint32
	// NoSocketRelay (web off, web_relay on) makes the socket routes refuse
	// every uid: RelayUID is ignored and nothing may act as the socket relay.
	NoSocketRelay bool
	// Verifier verifies web ID tokens; nil (remote_oidc off) refuses OIDC
	// sign-ins.
	Verifier *remoteoidc.Verifier
	// Now is the clock of sessions, grants and audit rows; nil is time.Now.
	Now func() time.Time
	// Address is web_address, and TLS whether web_tls_cert is set: the
	// listener a key sign-in link names (WebLogin) when PublicURL, the
	// activation file's web_public_url, is empty.
	Address   netip.AddrPort
	TLS       bool
	PublicURL string
	// Mirror is the host's terminal mirror the stream reads and now
	// measures; nil is an empty one of the routes' own.
	Mirror *termmirror.Hub
}

// Handler is the web routes. Use it by pointer; until Start, and after its
// stop, every relay call is unavailable.
type Handler struct {
	relay    uint32
	noSocket bool // no uid is the socket relay
	store    bench.Store
	verifier *remoteoidc.Verifier
	now      func() time.Time
	sessions *websession.Store
	limits   *limits // failed sign-ins per opener and source
	address  netip.AddrPort
	tls      bool
	public   string
	mirror   *termmirror.Hub
	streams  chan struct{} // one slot per held stream request (wait_ms over 0)

	mu     sync.Mutex
	state  *remotestate.Manager
	runner *webread.ScopeRunner
	reader webread.Reader
	held   map[string]map[string]bool // handle → grant IDs its last call held
	bytes  map[string]int64           // handle → reply bytes sent
	minted map[string][]time.Time     // principal → its key sign-in links in the last minute
}

// New builds the routes; it opens nothing.
func New(c Config) *Handler {
	now := c.Now
	if now == nil {
		now = time.Now
	}
	clock := func() time.Time { return now().UTC() }
	mirror := c.Mirror
	if mirror == nil {
		mirror = termmirror.New(time.Now)
	}
	return &Handler{relay: c.RelayUID, noSocket: c.NoSocketRelay, store: c.Store, verifier: c.Verifier, now: clock, sessions: websession.New(clock), limits: newLimits(clock),
		address: c.Address, tls: c.TLS, public: c.PublicURL, mirror: mirror, streams: make(chan struct{}, MaxStreams),
		held: map[string]map[string]bool{}, bytes: map[string]int64{}, minted: map[string][]time.Time{}}
}

// Start serves the routes with m, the state manager remote access serves
// (after it fenced every leftover watch scope): it ends, as "restart", every
// web session row an earlier process left open, then sweeps every
// SweepInterval until ctx ends or stop is called. Content reads run through
// launcher as the payload user. stop returns once the sweep has stopped.
func (h *Handler) Start(ctx context.Context, m remotestate.Manager, launcher remotessh.Launcher) (stop func(), err error) {
	var ended int
	err = m.Prep.Update(func(_ benchstate.Database, tx *sql.Tx) error {
		var e error
		ended, e = remoteschema.EndLeftoverWebSessions(tx, h.now())
		return e
	})
	if err != nil {
		return nil, err
	}
	if ended > 0 {
		log.Printf("web: ended %d web sessions left by an earlier start", ended)
	}
	policy := func() remotepolicy.Policy {
		if m.Policy == nil {
			return remotepolicy.Policy{}
		}
		return m.Policy.Load()
	}
	runner := &webread.ScopeRunner{Scopes: m, Launcher: launcher, Policy: policy, Now: h.now}
	h.mu.Lock()
	h.state, h.runner = &m, runner
	h.reader = webread.Reader{Store: h.store, Policy: policy, Now: h.now, Content: webread.PayloadContent{Store: h.store, Run: runner, Policy: policy}, Terminal: h.mirror}
	h.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(SweepInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				h.Sweep()
			}
		}
	}()
	return func() {
		cancel()
		<-done
		h.mu.Lock()
		h.state = nil
		h.mu.Unlock()
	}, nil
}

// serving is the state manager, runner and reader while Start serves.
func (h *Handler) serving() (remotestate.Manager, *webread.ScopeRunner, webread.Reader, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.state == nil {
		return remotestate.Manager{}, nil, webread.Reader{}, false
	}
	return *h.state, h.runner, h.reader, true
}

// publicID is a session's public identifier, in audit rows and watch scopes:
// a one-way digest of its handle, which never leaves memory.
func publicID(handle string) string {
	sum := sha256.Sum256([]byte("superbench.web-session.id.v1\x00" + handle))
	return hex.EncodeToString(sum[:16])
}

// offBody is /v2/web/'s reply while web is off: the service's unknown
// endpoint, or its refusal of a peer it does not know.
var offBody = map[int][]byte{
	404: []byte(`{"ok":false,"error":{"code":"not_found","message":"unknown endpoint"}}`),
	403: []byte(`{"ok":false,"error":{"code":"forbidden","message":"Unix peer is not authorized"}}`),
	503: []byte(`{"ok":false,"error":{"code":"unavailable","message":"reply not encoded"}}`),
}

// Route serves /v2/web/*. A nil h is web off: 404 for a peer the service
// knows (peer), 403 for any other. With web on, any uid but the relay's is
// refused 403 first, on every path, before the body is read.
func (h *Handler) Route(w http.ResponseWriter, r *http.Request, uid uint32, peer bool, admit func(*http.Request) error) {
	if h == nil {
		status := 404
		if !peer {
			status = 403
		}
		write(w, status, offBody[status])
		return
	}
	if h.noSocket || uid != h.relay {
		h.forbid(w, r)
		return
	}
	h.route(w, r, viaSocket, admit)
}

// ServeRelay answers one request a workspace front sent over the relay
// subsystem, as relay (the relay's name): the routes Route serves the socket
// relay, without its uid check, so the same request gets the same reply.
// The relay holds no grants: every call is decided for the web session it
// names, and only a session this relay opened. The request's path, method
// and headers were checked by webproto.ReadRelayRequest. It runs without the
// socket's connection admission: relay concurrency is bounded by remoterelay
// (4 connections of at most 16 channels each).
func (h *Handler) ServeRelay(ctx context.Context, relay string, req webproto.RelayRequest) webproto.RelayReply {
	r, err := http.NewRequestWithContext(ctx, req.Method, req.Path, bytes.NewReader(req.Body))
	if h == nil || err != nil {
		return webproto.RelayReply{Status: 503, Body: offBody[503]}
	}
	for name, value := range map[string]string{webproto.HeaderSession: req.Session, webproto.HeaderSource: req.Source} {
		if value != "" {
			r.Header.Set(name, value)
		}
	}
	w := &relayWriter{header: http.Header{}}
	h.route(w, r, "relay:"+relay, nil)
	if w.status == 0 {
		return webproto.RelayReply{Status: 500, Body: offBody[503]}
	}
	return webproto.RelayReply{Status: w.status, Body: w.body.Bytes()}
}

// relayWriter keeps the reply a route writes for ServeRelay.
type relayWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *relayWriter) Header() http.Header { return w.header }
func (w *relayWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *relayWriter) Write(p []byte) (int, error) {
	w.WriteHeader(200)
	return w.body.Write(p)
}

// route serves /v2/web/* for a caller already let through: the socket relay
// (via "socket") or a workspace front (via "relay:<name>"). A session is
// usable only through the via that opened it, and each via has its own
// sign-in limits.
func (h *Handler) route(w http.ResponseWriter, r *http.Request, via string, admit func(*http.Request) error) {
	switch r.URL.Path {
	case "/v2/web/sessions":
		if r.Method == "DELETE" {
			h.signOut(w, r, via, admit)
			return
		}
		h.signIn(w, r, via, admit)
	case "/v2/web/observe":
		h.observe(w, r, via, admit)
	case "/v2/web/stream":
		h.stream(w, r, via, admit)
	case "/v2/web/config":
		h.config(w, r, admit)
	default:
		write(w, 404, offBody[404])
	}
}

// forbid refuses a peer that is not the relay, on any path, in the path's
// own reply shape; nothing of the request is read.
func (h *Handler) forbid(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/v2/web/sessions" && r.Method == "DELETE":
		h.refuseSession(w, webproto.OperationSessionEnd, webproto.CodeForbidden)
	case r.URL.Path == "/v2/web/sessions":
		h.refuseSession(w, webproto.OperationSession, webproto.CodeForbidden)
	case r.URL.Path == "/v2/web/config":
		h.refuseSession(w, webproto.OperationConfig, webproto.CodeForbidden)
	case r.URL.Path == "/v2/web/observe":
		h.refuseObservation(w, "", webproto.Observation{}, webproto.CodeForbidden)
	case r.URL.Path == "/v2/web/stream":
		h.refuseStream(w, webproto.CodeForbidden)
	default:
		write(w, 403, offBody[403])
	}
}

// body reads a POST body of at most webproto.MaxBody bytes; ok is false for
// another method or a larger body.
func body(r *http.Request) ([]byte, bool) {
	if r.Method != "POST" {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, webproto.MaxBody+1))
	return raw, err == nil && len(raw) <= webproto.MaxBody
}

// admitted reserves the connection's normal admission; false is unavailable.
func admitted(r *http.Request, admit func(*http.Request) error) bool {
	return admit == nil || admit(r) == nil
}

// messages are the static messages of session refusals.
var messages = map[string]string{
	webproto.CodeInvalidRequest: "invalid web request",
	webproto.CodeInvalidToken:   "token not accepted",
	webproto.CodeForbidden:      "not allowed",
	webproto.CodeNotFound:       "no such session",
	webproto.CodeUnavailable:    "web sessions unavailable",
}

// replySession sends a session or config result; one that does not encode
// is unavailable.
func (h *Handler) replySession(w http.ResponseWriter, op string, result any) []byte {
	raw, err := webproto.EncodeSessionReply(webproto.Envelope{Version: webproto.SessionVersion, Operation: op, OK: true, Result: result})
	if err != nil {
		log.Printf("web: %s reply not encoded: %v", op, err)
		h.refuseSession(w, op, webproto.CodeUnavailable)
		return nil
	}
	write(w, 200, raw)
	return raw
}

func (h *Handler) refuseSession(w http.ResponseWriter, op, code string) {
	raw, err := webproto.EncodeSessionReply(webproto.Envelope{Version: webproto.SessionVersion, Operation: op, Error: &webproto.APIError{Code: code, Message: messages[code]}})
	if err != nil {
		write(w, 503, offBody[503])
		return
	}
	write(w, webproto.SessionStatus(code), raw)
}

// refuseObservation sends the one refusal every observation of code gets:
// the same bytes whatever the cause.
func (h *Handler) refuseObservation(w http.ResponseWriter, op string, req webproto.Observation, code string) []byte {
	status := webproto.ObservationStatus(code)
	raw, err := webproto.EncodeObservation(req, status, webproto.Refuse(op, code))
	if err != nil {
		log.Printf("web: refusal not encoded: %v", err)
		status, raw = 503, offBody[503]
	}
	write(w, status, raw)
	return raw
}

func write(w http.ResponseWriter, status int, raw []byte) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Second))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
