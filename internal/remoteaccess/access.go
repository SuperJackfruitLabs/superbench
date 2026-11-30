// Package remoteaccess composes benchd's remote access: the CA and host key,
// the fleet SSH listener and the /v2/remote/* socket routes. It exists only
// when activation enables remote_access; New opens nothing, and the CA, the
// host key and the listener are opened by Serve alone.
package remoteaccess

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"sync"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/bench"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteapi"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotesession"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotessh"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

var (
	// ErrOff is a New without remote access fully enabled.
	ErrOff = errors.New("remote access is not enabled")
	// ErrServing is a second Serve on the same Access.
	ErrServing = errors.New("remote access is already serving")
)

// policyPath is the remote policy New reads when remote_watchers or
// remote_keys is on (F8), and policy_reload re-reads; tests point it
// elsewhere.
var policyPath = remotepolicy.FixedPath

// loadPolicy reads the policy with the installed file's checks; only
// unprivileged tests, which cannot own a root file, replace it.
var loadPolicy = remotepolicy.LoadFrom

// Access satisfies service.Remote. Its authority and state manager exist only
// while Serve runs; until then, and after it returns, the routes answer 503.
type Access struct {
	store              bench.Store
	address            netip.AddrPort
	operators, readers map[uint32]bool
	watchers           bool                // remote_watchers
	keys               bool                // remote_keys
	policy             remotepolicy.Policy // read by New only when watchers or keys is on
	registry           *remotessh.Registry
	launcher           remotessh.Launcher
	scopes             remotestate.Scopes // nil means the host's cgroups
	listener           net.Listener       // tests only: a pre-bound listener
	now                func() time.Time   // tests only: the certificate clock
	host               *host              // tests only: nil means the installed host

	mu        sync.Mutex
	serving   bool
	authority *remoteca.Authority
	state     remotestate.Manager
}

// New binds remote access to the store and the fleet address. It refuses
// unless activation enables remote_access with fresh_payload and an address.
// With remote_watchers or remote_keys on it reads the remote policy, and
// refuses one that does not load; otherwise it opens no file, and never a
// key or socket.
func New(store bench.Store, s activation.Switches, operators, readers map[uint32]bool) (*Access, error) {
	switch {
	case !s.RemoteAccess:
		return nil, ErrOff
	case !s.FreshPayload:
		return nil, errors.Join(ErrOff, errors.New("remote_access requires fresh_payload"))
	case !s.RemoteFleetAddress.IsValid():
		return nil, errors.Join(ErrOff, errors.New("remote_access requires remote_fleet_address"))
	}
	a := &Access{store: store, address: s.RemoteFleetAddress, operators: operators, readers: readers, watchers: s.RemoteWatchers, keys: s.RemoteKeys, registry: remotessh.NewRegistry(), launcher: remotesession.Installed{}}
	if a.watchers || a.keys {
		p, err := loadPolicy(policyPath)
		if err != nil {
			return nil, err
		}
		a.policy = p
	}
	return a, nil
}

// Serve opens the CA and host key under <state>/remote, fences every watch
// scope a previous process left, listens on the fleet address and serves SSH
// until ctx ends. It refuses, before it opens anything, a host that misses a
// deploy requirement (ErrHost), and it refuses state no earlier start
// migrated, a grant store it cannot load and leftover scopes it cannot fence.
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
	h := installedHost
	if a.host != nil {
		h = *a.host
	}
	if err := h.check(a.store); err != nil {
		closeListener()
		return err
	}
	if a.watchers {
		if why := h.watchable(a.store.Data); why != "" {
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
	// Their scopes are gone, so their session rows end too (N2).
	if err := state.EndLeftoverWatchSessions(); err != nil {
		closeListener()
		return err
	}
	if l == nil {
		if l, err = listenFleet(ctx, a.address); err != nil {
			return err
		}
	}
	a.mu.Lock()
	a.authority, a.state = authority, state
	api := a.handler()
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.authority, a.state = nil, remotestate.Manager{}
		a.mu.Unlock()
	}()
	log.Printf("remote access: listening on %s, host key %s", l.Addr(), authority.HostFingerprint())
	cfg := remotessh.Config{Authority: authority, Admit: admit(state), Launcher: a.launcher, Audit: state, Registry: a.registry}
	if a.watchers {
		cfg.Watch = state
	}
	if a.keys {
		cfg.Credential = door{state, api}
		log.Printf("remote access: key list on, %d keys", len(a.policy.Keys))
	}
	return remotessh.Serve(ctx, l, cfg)
}

// door is the credential user's key list and answer: the state manager's
// Lookup names listed keys, and the socket routes' handler Answers.
type door struct {
	remotestate.Manager
	remoteapi.Handler
}

// watch sets the watchers and keys switches on the authority and the state,
// with the policy New read and, when either is on, the grant cache loaded
// from the store's active grants and, with keys on, the key list's grants.
func (a *Access) watch(m *remotestate.Manager, authority *remoteca.Authority) error {
	authority.AllowWatchers(a.watchers)
	m.Policy, m.Watchers, m.Keys = remotepolicy.NewLive(a.policy), a.watchers, a.keys
	if !a.watchers && !a.keys {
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

// Route serves /v2/remote/*. Before Serve has opened the authority, and
// after it returns, every authorized request is 503.
func (a *Access) Route(w http.ResponseWriter, r *http.Request, uid uint32, admit func(*http.Request) error) {
	a.mu.Lock()
	h := a.handler()
	a.mu.Unlock()
	h.Serve(w, r, uid, admit)
}

// handler is the routes' handler, which also answers the credential user.
// Its policy_reload re-reads the policy file. a.mu is held.
func (a *Access) handler() remoteapi.Handler {
	h := remoteapi.Handler{Address: a.address.String(), Operators: a.operators, Readers: a.readers, Watchers: a.watchers, Keys: a.keys, Extend: a.registry.Extend, Now: a.now}
	h.Reload = func() (remotepolicy.Policy, error) { return loadPolicy(policyPath) }
	if a.authority != nil {
		state, operators := a.state, a.operators
		h.Authority, h.State = a.authority, func() (remotestate.Manager, error) { return state, nil }
		h.Caller = func(uid uint32) (remotestate.Caller, bool) { return state.CallerFor(uid, operators) }
	}
	return h
}
