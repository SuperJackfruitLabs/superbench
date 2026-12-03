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
var relayPaths = map[string]bool{"/v2/web/sessions": true, "/v2/web/observe": true, "/v2/web/config": true}

// Relay calls benchd's /v2/web/* routes over its Unix socket. A request
// carries only what the relay sets: the session handle, the JSON body and,
// on sign-in, the source address taken from the browser's connection. No
// browser header or cookie is ever copied.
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

// SignIn is POST /v2/web/sessions for the browser request it answers. The
// Superbench-Web-Source header is the browser connection's IP, never a
// header the browser sent; a renewal passes the current session handle.
func (r Relay) SignIn(ctx context.Context, browser *http.Request, session string, body []byte) (status int, reply []byte, err error) {
	source, ok := Source(browser)
	if !ok {
		return 0, nil, errors.New("web relay: the browser connection has no IP address")
	}
	return r.do(ctx, http.MethodPost, "/v2/web/sessions", session, source, body)
}

// Source is the IP literal of the request's connection, from RemoteAddr
// only: no zone, IPv4 written dotted.
func Source(r *http.Request) (string, bool) {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return "", false
	}
	s := ap.Addr().Unmap().WithZone("").String()
	return s, webproto.ValidSource(s)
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
