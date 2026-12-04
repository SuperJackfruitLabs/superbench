// Package websession holds web sessions and one-time key login codes in
// memory. Nothing here is persisted: a restart ends every session.
package websession

import (
	"cmp"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
)

const (
	IdleLimit     = 30 * time.Minute
	AbsoluteLimit = 8 * time.Hour
	KeyCodeTTL    = 60 * time.Second

	maxSessions     = 64
	maxPerPrincipal = 8
	maxKeyCodes     = 256
)

// ErrFull is returned when a session or key-code cap is reached.
var ErrFull = errors.New("websession: too many sessions or codes")

// ErrGone is returned when a session is unknown, idle-expired or past its
// absolute limit.
var ErrGone = errors.New("websession: session gone")

// Session is one signed-in browser. Via names the path that opened it (the
// socket relay or one workspace front); only that path may use it.
type Session struct {
	ID, Principal, Method, Source string
	Via                           string
	Grants                        []remotegrant.Grant
	GrantsUntil                   time.Time
	StartedAt, LastSeen           time.Time
}

// Ended is a session removed by Sweep, with the audit end reason ("idle" or
// "expired").
type Ended struct {
	Session Session
	Reason  string
}

type keyCode struct {
	principal string
	grants    []remotegrant.Grant
	expires   time.Time
}

// Store is safe for concurrent use. The zero value is unusable; use New.
type Store struct {
	mu       sync.Mutex
	now      func() time.Time
	sessions map[string]*Session
	codes    map[string]keyCode
}

func New(now func() time.Time) *Store {
	return &Store{now: now, sessions: map[string]*Session{}, codes: map[string]keyCode{}}
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// reason reports why s is no longer usable at t, or "" if it is alive.
func reason(s *Session, t time.Time) string {
	if t.Sub(s.StartedAt) > AbsoluteLimit {
		return "expired"
	}
	if t.Sub(s.LastSeen) > IdleLimit {
		return "idle"
	}
	return ""
}

func copyGrants(g []remotegrant.Grant) []remotegrant.Grant {
	if g == nil {
		return nil
	}
	return append([]remotegrant.Grant(nil), g...)
}

func (s *Session) snapshot() Session {
	c := *s
	c.Grants = copyGrants(s.Grants)
	return c
}

// Open starts a session for s.Principal. Dead sessions not yet swept do not
// count against the caps.
func (st *Store) Open(s Session) (Session, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	t := st.now()
	total, per := 0, 0
	for _, o := range st.sessions {
		if reason(o, t) != "" {
			continue
		}
		total++
		if o.Principal == s.Principal {
			per++
		}
	}
	if total >= maxSessions || per >= maxPerPrincipal {
		return Session{}, ErrFull
	}
	id, err := randomToken()
	if err != nil {
		return Session{}, err
	}
	s.ID = id
	s.Grants = copyGrants(s.Grants)
	s.StartedAt, s.LastSeen = t, t
	st.sessions[id] = &s
	return s.snapshot(), nil
}

// Get returns the live session opened through via and refreshes its
// LastSeen. A session opened through another path is reported absent, as an
// unknown one, and is not refreshed. A dead session is reported absent but
// stays until Sweep, so the audit sees it end.
func (st *Store) Get(id, via string) (Session, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	s, ok := st.sessions[id]
	if !ok || s.Via != via {
		return Session{}, false
	}
	t := st.now()
	if reason(s, t) != "" {
		return Session{}, false
	}
	s.LastSeen = t
	return s.snapshot(), true
}

// List returns the live sessions, oldest first. It refreshes no LastSeen.
func (st *Store) List() []Session {
	st.mu.Lock()
	defer st.mu.Unlock()
	t := st.now()
	var out []Session
	for _, s := range st.sessions {
		if reason(s, t) == "" {
			out = append(out, s.snapshot())
		}
	}
	slices.SortFunc(out, func(a, b Session) int {
		return cmp.Or(a.StartedAt.Compare(b.StartedAt), strings.Compare(a.ID, b.ID))
	})
	return out
}

// Live reports whether id is a live session, refreshing nothing.
func (st *Store) Live(id string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	s, ok := st.sessions[id]
	return ok && reason(s, st.now()) == ""
}

// Renew replaces a live session's grants in place. It never extends the
// absolute limit and does not count against the caps.
func (st *Store) Renew(id string, grants []remotegrant.Grant, until time.Time) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	s, ok := st.sessions[id]
	t := st.now()
	if !ok || reason(s, t) != "" {
		return ErrGone
	}
	s.Grants = copyGrants(grants)
	s.GrantsUntil = until
	s.LastSeen = t
	return nil
}

// End removes a session. reason is the audit end reason.
func (st *Store) End(id, reason string) (Session, bool) {
	switch reason {
	case "signed_out", "idle", "expired", "revoked", "restart":
	default:
		return Session{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	s, ok := st.sessions[id]
	if !ok {
		return Session{}, false
	}
	delete(st.sessions, id)
	return s.snapshot(), true
}

// SignOut ends ("signed_out") the session opened through via; one opened
// through another path is unknown here and stays.
func (st *Store) SignOut(id, via string) (Session, bool) {
	st.mu.Lock()
	s, ok := st.sessions[id]
	ok = ok && s.Via == via
	st.mu.Unlock()
	if !ok {
		return Session{}, false
	}
	return st.End(id, "signed_out")
}

// Sweep removes sessions that ran out of idle time or absolute time.
func (st *Store) Sweep() []Ended {
	st.mu.Lock()
	defer st.mu.Unlock()
	t := st.now()
	var out []Ended
	for id, s := range st.sessions {
		if r := reason(s, t); r != "" {
			out = append(out, Ended{Session: s.snapshot(), Reason: r})
			delete(st.sessions, id)
		}
	}
	return out
}

// MintKeyCode makes a single-use login code valid for 60 seconds.
func (st *Store) MintKeyCode(principal string, grants []remotegrant.Grant) (string, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	t := st.now()
	for c, k := range st.codes {
		if !t.Before(k.expires) {
			delete(st.codes, c)
		}
	}
	if len(st.codes) >= maxKeyCodes {
		return "", ErrFull
	}
	code, err := randomToken()
	if err != nil {
		return "", err
	}
	st.codes[code] = keyCode{principal: principal, grants: copyGrants(grants), expires: t.Add(KeyCodeTTL)}
	return code, nil
}

// RedeemKeyCode consumes a code; a second redeem, or one after 60 seconds,
// fails.
func (st *Store) RedeemKeyCode(code string) (string, []remotegrant.Grant, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	k, ok := st.codes[code]
	if !ok {
		return "", nil, false
	}
	delete(st.codes, code)
	if !st.now().Before(k.expires) {
		return "", nil, false
	}
	return k.principal, k.grants, true
}
