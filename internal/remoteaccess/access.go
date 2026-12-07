// Package remoteaccess composes benchd's remote access: the CA and host key,
// the fleet SSH listener (with remote_public on, also the public one) and
// the /v2/remote/* socket routes. It exists only when activation enables
// remote_access; New opens nothing, and the CA, the host key and the
// listeners are opened by Serve alone.
package remoteaccess

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/output"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteapi"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotehost"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotelimit"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteoidc"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoterelay"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotesession"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotessh"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/termmirror"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webapi"
)

var (
	// ErrOff is a New without remote access fully enabled.
	ErrOff = errors.New("remote access is not enabled")
	// ErrServing is a second Serve on the same Access.
	ErrServing = errors.New("remote access is already serving")
	// ErrHost is a host that lacks what a remote session needs. Serve refuses
	// it before it opens the CA, the host key or the listener.
	ErrHost = remotehost.ErrHost
)

// policyPath is the remote policy New reads when remote_watchers,
// remote_keys or remote_oidc is on (F8), and policy_reload re-reads; tests
// point it elsewhere.
var policyPath = remotepolicy.FixedPath

// loadPolicy reads the policy with the installed file's checks; only
// unprivileged tests, which cannot own a root file, replace it.
var loadPolicy = remotepolicy.LoadFrom

// Access satisfies service.Remote. Its authority and state manager exist only
// while Serve runs; until then, and after it returns, the routes answer 503.
type Access struct {
	store              bench.Store
	address            netip.AddrPort
	publicAddress      netip.AddrPort // valid only with remote_public on
	operators, readers map[uint32]bool
	watchers           bool                // remote_watchers
	keys               bool                // remote_keys
	oidc               bool                // remote_oidc
	policy             remotepolicy.Policy // read by New only when watchers, keys or oidc is on
	registry           *remotessh.Registry
	launcher           remotessh.Launcher
	scopes             remotestate.Scopes // nil means the host's cgroups
	listener           net.Listener       // tests only: a pre-bound listener
	now                func() time.Time   // tests only: the certificate clock
	limitNow           func() time.Time   // tests only: the public source table's clock
	host               *remotehost.Host   // tests only: nil means the installed host
	// verifier and jwks exist only with remote_oidc on: one of each for the
	// process's life, so a reload keeps the replay set and the fetched keys.
	verifier *remoteoidc.Verifier
	jwks     *remoteoidc.Source
	web      *webapi.Handler     // nil unless web or web_relay is on
	webOn    bool                // web (the socket relay and its sign-in link) is on
	relayOn  bool                // web_relay with remote_keys: relay keys reach the door's relay path
	relay    *remoterelay.Server // the relay path, only with relayOn; Serve gives it the state
	// mirror is the benches' terminal mirror: writer sessions and supervised
	// runs write to it, attach and web watchers read it. One per process.
	mirror *termmirror.Hub

	mu        sync.Mutex
	serving   bool
	public    string // the public address while its listener serves
	authority *remoteca.Authority
	state     remotestate.Manager
}

// New binds remote access to the store and the fleet address. It refuses
// unless activation enables remote_access with fresh_payload and an address.
// With remote_watchers, remote_keys or remote_oidc on it reads the remote
// policy, and refuses one that does not load or whose inline key set does not
// parse; otherwise it opens no file, and never a key or socket. With
// remote_oidc on it makes the token verifier, which fetches nothing yet. With
// web on it builds the /v2/web/ routes for the relay uid alone; with only
// web_relay on it builds them for relay keys, and no socket uid is the relay.
func New(store bench.Store, s activation.Switches, operators, readers map[uint32]bool, relay uint32) (*Access, error) {
	switch {
	case !s.RemoteAccess:
		return nil, ErrOff
	case !s.FreshPayload:
		return nil, errors.Join(ErrOff, errors.New("remote_access requires fresh_payload"))
	case !s.RemoteFleetAddress.IsValid():
		return nil, errors.Join(ErrOff, errors.New("remote_access requires remote_fleet_address"))
	}
	a := &Access{store: store, address: s.RemoteFleetAddress, operators: operators, readers: readers, watchers: s.RemoteWatchers, keys: s.RemoteKeys, oidc: s.RemoteOIDC, registry: remotessh.NewRegistry(), launcher: remotesession.Installed{}, mirror: termmirror.New(time.Now)}
	if s.RemotePublic {
		a.publicAddress = s.RemotePublicAddress
	}
	if a.watchers || a.keys || a.oidc {
		p, err := readPolicy()
		if err != nil {
			return nil, err
		}
		a.policy = p
	}
	if a.oidc {
		a.jwks = &remoteoidc.Source{}
		a.jwks.Retain(a.policy)
		a.verifier = remoteoidc.NewVerifier(a.jwks, nil)
	}
	if s.Web || s.WebRelay {
		a.webOn, a.relayOn = s.Web, s.WebRelay && s.RemoteKeys
		a.web = webapi.New(webapi.Config{Store: store, RelayUID: relay, NoSocketRelay: !s.Web, Verifier: a.verifier, Address: s.WebAddress, TLS: s.WebTLSCert != "", PublicURL: s.WebPublicURL, Mirror: a.mirror})
		if a.relayOn {
			a.relay = &remoterelay.Server{Handler: a.web} // never a typed nil Handler
		}
	}
	return a, nil
}

// readPolicy loads the policy file and checks its inline key sets.
func readPolicy() (remotepolicy.Policy, error) {
	p, err := loadPolicy(policyPath)
	if err == nil {
		err = remoteoidc.CheckPolicy(p)
	}
	if err != nil {
		return remotepolicy.Policy{}, err
	}
	return p, nil
}

// Serve opens the CA and host key under <state>/remote, fences every watch
// scope a previous process left, listens on the fleet address and, with
// remote_public on, the public address, and serves SSH on both until ctx
// ends. Both listeners share the CA, host key, handler and connection
// registry, so a certificate from either works on both and a fence reaches
// sessions on both. A public listener that fails to bind, or stops, is
// logged and dropped: the fleet listener and benchd keep serving, without
// feature "public", until a restart. It refuses, before it opens anything,
// a host that misses a deploy requirement (ErrHost), and it refuses state no
// earlier start migrated, a grant store it cannot load and leftover scopes
// it cannot fence.
// Read certificates are accepted only with remote_watchers on, and only on a
// host where no other mount exposes the data root: otherwise it logs why and
// serves writers alone. It returns only after every connection it served
// has closed.
func (a *Access) Serve(ctx context.Context) error {
	a.mu.Lock()
	if a.serving {
		a.mu.Unlock()
		return ErrServing
	}
	a.serving = true
	a.mu.Unlock()
	l := a.listener
	closeListener := func() {
		if l != nil {
			_ = l.Close()
		}
	}
	h := remotehost.Installed()
	if a.host != nil {
		h = *a.host
	}
	if err := h.Check(a.store); err != nil {
		closeListener()
		return err
	}
	if a.watchers {
		if why := h.Watchable(a.store.Data); why != "" {
			log.Printf("remote access: watchers refused, writers still served: %s", why)
			a.mu.Lock()
			a.watchers = false // The routes answer watchers_off; no read certificate is accepted.
			a.mu.Unlock()
		}
	}
	if err := a.store.RequireOperationState(); err != nil {
		closeListener()
		return err
	}
	authority, err := remoteca.Open(filepath.Join(a.store.State, "remote"))
	if err != nil {
		closeListener()
		return err
	}
	state, err := remotestate.ForStore(a.store, a.scopes)
	if err != nil {
		closeListener()
		return err
	}
	if err := a.watch(&state, authority); err != nil {
		closeListener()
		return err
	}
	// Before listening: no watcher of an earlier process keeps a process.
	if err := state.FenceWatchers(""); err != nil {
		closeListener()
		return err
	}
	// Their scopes are gone, so their session rows end too (N2); relay rows end "restart".
	if err := errors.Join(state.EndLeftoverWatchSessions(), state.EndLeftoverRelayConns()); err != nil {
		closeListener()
		return err
	}
	if a.web != nil {
		stop, err := a.web.Start(ctx, state, a.launcher)
		if err != nil {
			closeListener()
			return err
		}
		defer stop()
	}
	if l == nil {
		if l, err = remotehost.ListenOn(ctx, a.address); err != nil {
			return err
		}
	}
	var public net.Listener
	if a.publicAddress.IsValid() {
		if public, err = remotehost.ListenOn(ctx, a.publicAddress); err != nil {
			log.Printf("remote access: public listener stopped: %v", err)
		}
	}
	a.mu.Lock()
	a.authority, a.state = authority, state
	if public != nil {
		a.public = a.publicAddress.String()
	}
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.authority, a.state, a.public = nil, remotestate.Manager{}, ""
		a.mu.Unlock()
	}()
	log.Printf("remote access: listening on %s, host key %s", l.Addr(), authority.HostFingerprint())
	if public != nil {
		log.Printf("remote access: public listener on %s, host key %s", public.Addr(), authority.HostFingerprint())
	}
	cfg := remotessh.Config{Authority: authority, Admit: admit(state), Launcher: a.launcher, Audit: state, Registry: a.registry, Mirror: a.mirror}
	if a.watchers {
		cfg.Watch = state
	}
	if a.keys {
		log.Printf("remote access: key list on, %d keys", len(a.policy.Keys))
	}
	if a.oidc {
		log.Printf("remote access: OIDC on, %d issuers", len(a.policy.Issuers))
	}
	if a.keys || a.oidc {
		cfg.Credential = door{state, a}
	}
	if a.relay != nil {
		a.relay.Policy, a.relay.Audit = state.Policy.Load, state
		cfg.Relay = a.relay
	}
	if public == nil {
		return remotessh.Serve(ctx, l, cfg)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Once shutdown begins, status stops advertising public.
	defer context.AfterFunc(ctx, func() {
		a.mu.Lock()
		a.public = ""
		a.mu.Unlock()
	})()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		pub := cfg
		// The fleet Serve sweeps the shared Registry, public connections included.
		pub.Public, pub.Sources, pub.NoSweep = true, remotelimit.New(a.limitNow), true
		pub.Relay = nil // Relay keys reach the relay path on the fleet listener only.
		if err := remotessh.Serve(ctx, public, pub); err != nil {
			a.mu.Lock()
			a.public = ""
			a.mu.Unlock()
			log.Printf("remote access: public listener stopped: %v", err)
		}
	}()
	err = remotessh.Serve(ctx, l, cfg)
	cancel()
	wg.Wait()
	return err
}

// TapRuns sets output.Tap to mirror supervised runs into the access's
// terminal mirror. benchd calls it once, before serving; a run starts
// mirroring only while Serve runs.
func (a *Access) TapRuns() { output.Tap = a.tap }

// tap is output.Tap: the mirror writer of the bench whose current lease runs
// the supervised execution logging to logPath ("run-<id>.log"), named as that
// lease's holder and open until the run's output ends. A log that names no
// current lease's run, or any log while Serve is not running, gets none.
func (a *Access) tap(logPath string) io.Writer {
	id, run := strings.CutPrefix(filepath.Base(logPath), "run-")
	id, logName := strings.CutSuffix(id, ".log")
	if !run || !logName || id == "" || a.mirror == nil {
		return nil
	}
	a.mu.Lock()
	read := a.state.Prep.Read
	a.mu.Unlock()
	if read == nil {
		return nil
	}
	var benchID, holder string
	err := read(func(rows benchstate.Database) error {
		for _, b := range rows {
			if b.Workspace != nil && b.Lease != nil && b.Lease.Execution != nil && b.Lease.Execution.ID == id {
				benchID, holder = b.Workspace.ID, b.Lease.Holder
			}
		}
		return nil
	})
	if err != nil || benchID == "" {
		return nil
	}
	// R5: name the holder before its tap.
	a.mirror.Lease(benchID, holder)
	return runTap{a.mirror.Writer(benchID), a.mirror.Open(benchID)}
}

// runTap is a run's mirror writer; Close ends the run's live mark.
type runTap struct {
	io.Writer
	done func()
}

func (r runTap) Close() error { r.done(); return nil }

// door is the credential user's key list and answer: the state manager's
// Lookup names listed keys, and the socket routes' handler, as it is at each
// answer, Answers.
type door struct {
	remotestate.Manager
	a *Access
}

func (d door) api() remoteapi.Handler {
	d.a.mu.Lock()
	defer d.a.mu.Unlock()
	return d.a.handler()
}

func (d door) Answer(ctx context.Context, c remotestate.Caller, publicKey, command string) ([]byte, uint32) {
	return d.api().Answer(ctx, c, publicKey, command)
}

func (d door) AnswerOIDC(ctx context.Context, publicKey string, cmd remoteproto.DoorCommand, token []byte) ([]byte, uint32) {
	return d.api().AnswerOIDC(ctx, publicKey, cmd, token)
}

// OIDC is whether the door takes tokens now: remote_oidc on and the live
// policy naming at least one issuer.
func (d door) OIDC() bool {
	return d.Manager.OIDC && d.a.verifier != nil && d.Policy != nil && len(d.Policy.Load().Issuers) > 0
}

// watch sets the watchers, keys and OIDC switches on the authority and the
// state, as handler sets them on the routes, with the policy New read and,
// when any is on, the grant cache loaded from the store's active grants and,
// with keys on, the key list's grants.
func (a *Access) watch(m *remotestate.Manager, authority *remoteca.Authority) error {
	authority.AllowWatchers(a.watchers)
	m.Policy, m.Watchers, m.Keys, m.OIDC = remotepolicy.NewLive(a.policy), a.watchers, a.keys, a.oidc
	if !a.watchers && !a.keys && !a.oidc {
		return nil
	}
	grants, err := m.ActiveGrants()
	if err != nil {
		return err
	}
	m.Grants = remotegrant.NewCache(grants)
	if a.keys {
		m.Grants.ReplaceKeyList(remotegrant.KeyListGrants(a.policy, time.Now()))
	}
	return nil
}

// admit is the lease check of every connection, channel and sweep: the
// claims must name the live lease and remote execution, and that
// execution's scope must still exist. A scope a benchd restart or a reboot
// removed refuses its certificates before any session reaches the launcher.
// A watcher's claims are checked against their grant and bench instead: its
// scope is its connection's own, opened later.
func admit(m remotestate.Manager) func(remoteca.Claims) (remotestate.Admission, error) {
	return func(c remoteca.Claims) (remotestate.Admission, error) {
		a, err := m.Admit(c)
		if err != nil {
			return remotestate.Admission{}, err
		}
		if c.Mode == remotegrant.ModeRead {
			return a, nil
		}
		present, err := m.Scopes.Present(&a.Execution)
		if err != nil {
			return remotestate.Admission{}, errors.Join(remotestate.ErrUnavailable, err)
		}
		if !present {
			return remotestate.Admission{}, remotestate.ErrRevoked
		}
		return a, nil
	}
}

// Route serves /v2/remote/* and /v2/web/*. Before Serve has opened the authority, and
// after it returns, every authorized request is 503.
func (a *Access) Route(w http.ResponseWriter, r *http.Request, uid uint32, admit func(*http.Request) error) {
	if strings.HasPrefix(r.URL.Path, "/v2/web/") {
		a.web.Route(w, r, uid, a.operators[uid] || a.readers[uid], admit)
		return
	}
	a.mu.Lock()
	h := a.handler()
	a.mu.Unlock()
	h.Serve(w, r, uid, admit)
}

// handler is the routes' handler, which also answers the credential user.
// Its policy_reload re-reads the policy file; a file refused keeps the
// running policy and key caches, and once the state serves an accepted one
// the key source keeps the caches of issuers whose source is unchanged.
// a.mu is held.
func (a *Access) handler() remoteapi.Handler {
	h := remoteapi.Handler{Address: a.address.String(), PublicAddress: a.public, Operators: a.operators, Readers: a.readers, Watchers: a.watchers, Keys: a.keys, OIDCOn: a.oidc, OIDC: a.verifier, JWKS: a.jwks, Extend: a.registry.Extend, Now: a.now}
	h.Reload = readPolicy
	if a.web != nil {
		h.WebSessions = a.web.Sessions
	}
	if a.relay != nil {
		h.RelayConns = a.relay.Connections
	}
	if a.webOn {
		h.Web, h.WebLogin = true, a.web.WebLogin
	}
	if a.jwks != nil {
		h.Reloaded = a.jwks.Retain
	}
	if a.authority != nil {
		state, operators := a.state, a.operators
		h.Authority, h.State = a.authority, func() (remotestate.Manager, error) { return state, nil }
		h.Caller = func(uid uint32) (remotestate.Caller, bool) { return state.CallerFor(uid, operators) }
	}
	return h
}
