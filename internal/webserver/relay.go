package webserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// callTimeout bounds one non-stream call to benchd; tests shorten it.
var callTimeout = 10 * time.Second

// relayPaths are the only routes the relay calls.
var relayPaths = map[string]bool{"/v2/web/sessions": true, "/v2/web/observe": true, "/v2/web/config": true, "/v2/web/stream": true}

// Relayer carries the calls to /v2/web/*: Relay to benchd's socket, or in
// workspace mode the front's host sessions (an observation may be ErrSignInAgain).
type Relayer interface {
	Do(ctx context.Context, method, path, session string, body []byte) (status int, reply []byte, err error)
	SignIn(ctx context.Context, source netip.Addr, session string, body []byte) (status int, reply []byte, err error)
}

// ErrSignInAgain: a host needs an ID token the front no longer holds. The
// session stays and its quiet re-sign-in is due at once.
var ErrSignInAgain = errors.New("web relay: sign in again")

// ErrSomeSignInAgain: some hosts need a fresh ID token while others were
// read. Their quiet re-sign-in starts only if one can start now; else the
// others are shown (Benches' reply lists those hosts unreachable).
var ErrSomeSignInAgain = fmt.Errorf("%w: some hosts", ErrSignInAgain)

// ErrRefused: a host refused the viewer's session until its next sign-in.
var ErrRefused = errors.New("web relay: the host refused the session")

// Front is workspace mode's view across hosts (webfront's Sessions): the
// host names of its config, and the reads that span them. Its errors are
// ErrSignInAgain or ErrSomeSignInAgain (or the request's end); a host it
// cannot read is skipped or listed unreachable.
type Front interface {
	Relayer
	// Known reports whether name is one of the workspace's hosts.
	Known(name string) bool
	// Find is the first host, in config order, whose inventory for the
	// session holds key, or "".
	Find(ctx context.Context, session, key string) (string, error)
	// Benches is the merged inventory of every host for the session.
	Benches(ctx context.Context, session string) ([]byte, error)
}

type hostKey struct{}

// WithHost names the workspace host a relayed call is for; Relay ignores it.
func WithHost(ctx context.Context, host string) context.Context {
	return context.WithValue(ctx, hostKey{}, host)
}

// HostOf is the host WithHost named, or "".
func HostOf(ctx context.Context) string { h, _ := ctx.Value(hostKey{}).(string); return h }

// Relay calls benchd's /v2/web/* routes over its Unix socket. A request
// carries only what the relay sets: the session handle, the JSON body and,
// on sign-in, the viewer's source address. No browser header or cookie is
// ever copied.
type Relay struct {
	client *http.Client
}

// NewRelay is a relay to the socket at path.
func NewRelay(socket string) Relay {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: callTimeout}).DialContext(ctx, "unix", socket)
		},
		DisableCompression: true,
		MaxIdleConns:       16,
		IdleConnTimeout:    time.Minute,
	}
	return Relay{client: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// Do makes one call: method on path (one of the /v2/web/* routes), with the
// session handle in Superbench-Web-Session when session is not empty. The
// reply is at most webproto.MaxReply bytes and the call at most 10 seconds.
func (r Relay) Do(ctx context.Context, method, path, session string, body []byte) (status int, reply []byte, err error) {
	return r.do(ctx, method, path, session, "", body)
}

// SignIn is POST /v2/web/sessions for a viewer at source, the address
// webreach.Source resolved from the browser's connection (in proxy mode, the
// loopback proxy's X-Forwarded-For), sent as Superbench-Web-Source; a
// renewal passes the current session handle.
func (r Relay) SignIn(ctx context.Context, source netip.Addr, session string, body []byte) (status int, reply []byte, err error) {
	s := source.Unmap().WithZone("").String()
	if !source.IsValid() || !webproto.ValidSource(s) {
		return 0, nil, errors.New("web relay: the viewer has no IP address")
	}
	return r.do(ctx, http.MethodPost, "/v2/web/sessions", session, s, body)
}

func (r Relay) do(ctx context.Context, method, path, session, source string, body []byte) (int, []byte, error) {
	if !relayPaths[path] {
		return 0, nil, fmt.Errorf("web relay: %q is not a web route", path)
	}
	if session != "" && !webproto.ValidHandle(session) {
		return 0, nil, errors.New("web relay: malformed session handle")
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://benchd.local"+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	// Only the headers set here: an empty User-Agent sends none.
	req.Header = http.Header{"User-Agent": {""}}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if session != "" {
		req.Header.Set(webproto.HeaderSession, session)
	}
	if source != "" {
		req.Header.Set(webproto.HeaderSource, source)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("web relay: %w", err)
	}
	defer resp.Body.Close()
	reply, err := io.ReadAll(io.LimitReader(resp.Body, webproto.MaxReply+1))
	switch {
	case err != nil:
		return 0, nil, fmt.Errorf("web relay: %w", err)
	case len(reply) > webproto.MaxReply:
		return 0, nil, errors.New("web relay: reply over 1 MiB")
	}
	return resp.StatusCode, reply, nil
}
