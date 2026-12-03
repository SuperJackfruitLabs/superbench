package webserver

import (
	"context"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// signInAgain is the socket relay answering observations ErrSignInAgain
// while on is set, as a workspace front does when a host needs a fresh ID
// token.
type signInAgain struct {
	Relay
	on atomic.Bool
}

func (r *signInAgain) Do(ctx context.Context, method, path, session string, body []byte) (int, []byte, error) {
	if path == "/v2/web/observe" && r.on.Load() {
		return 0, nil, ErrSignInAgain
	}
	return r.Relay.Do(ctx, method, path, session, body)
}

// TestSignInAgainIsQuietResignIn: a relay's ErrSignInAgain keeps the
// session and its cookie, sends a page to /signin and an /api/ call its
// reauth path, and /signin starts a quiet sign-in that renews the session.
func TestSignInAgainIsQuietResignIn(t *testing.T) {
	o := &observer{benches: map[string]string{"b1": benchB1}}
	r, b := pageRig(t, o)
	relay := &signInAgain{Relay: r.s.relay.(Relay)}
	r.s.relay = relay
	cookie := b.jar[sessionCookie].Value
	relay.on.Store(true)
	resp, _ := b.do("GET", "/k/b1/changes", "")
	if loc := resp.Header.Get("Location"); resp.StatusCode != 302 || loc != "/signin?return=%2Fk%2Fb1%2Fchanges" || setCookieLine(resp, sessionCookie) != "" {
		t.Fatalf("page: %d %q %q", resp.StatusCode, loc, setCookieLine(resp, sessionCookie))
	}
	resp, _ = b.do("GET", "/signin?return=%2Fk%2Fb1%2Fchanges", "")
	code, state, _ := r.iss.authorize(t, r.s, resp.Header.Get("Location"), true)
	relay.on.Store(false)
	resp, _ = b.do("GET", "/callback?"+url.Values{"code": {code}, "state": {state}}.Encode(), "")
	if resp.StatusCode != 302 || b.jar[sessionCookie].Value != cookie {
		t.Fatalf("quiet callback: %d, handle kept %v", resp.StatusCode, b.jar[sessionCookie].Value == cookie)
	}
	relay.on.Store(true)
	resp, body := b.do("GET", "/api/benches", "")
	if resp.StatusCode != 401 || strings.TrimSpace(body) != `{"reauth":"/signin?return=%2F"}` || setCookieLine(resp, sessionCookie) != "" {
		t.Fatalf("api: %d %q", resp.StatusCode, body)
	}
	if _, ok := r.s.signins.get(cookie, r.clk.now()); !ok {
		t.Fatal("the session was forgotten")
	}
}

// TestConfigRelayReplacesTheSocket: Config.Relay is the server's relay.
func TestConfigRelayReplacesTheSocket(t *testing.T) {
	relay := &signInAgain{}
	s, err := New(Config{Socket: "/nonexistent.sock", Switches: webOn("127.0.0.1:0"), Relay: relay})
	if err != nil {
		t.Fatal(err)
	}
	defer s.ln.Close()
	if s.relay != Relayer(relay) {
		t.Fatal("Config.Relay not used")
	}
}
