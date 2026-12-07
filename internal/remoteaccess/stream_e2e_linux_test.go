package remoteaccess

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webserver"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webstream"
)

// relayer is a workspace front's transport, one channel per call; no sign-in.
type relayer struct {
	webserver.Relayer
	c *ssh.Client
}

func (r relayer) Do(_ context.Context, method, path, session string, body []byte) (int, []byte, error) {
	reply, err := relayAsk(r.c, webproto.RelayRequest{Method: method, Path: path, Session: session, Body: body})
	return reply.Status, reply.Body, err
}

// signedIn stands in for webserver's accessor: one viewer, one bench.
type signedIn struct{ handle, bench string }

func (v signedIn) ViewerOf(*http.Request) (webserver.Viewer, bool) {
	return webserver.Viewer{Handle: v.handle}, true
}
func (v signedIn) Resolve(context.Context, webserver.Viewer, string) (string, int) {
	return v.bench, 200
}

// A writer session prints a counter through the real door; a viewer of
// bench-web's stream handler sees it live (from a second out event, which
// only the poller's long-poll sends) within 2 s, over benchd's socket
// (standalone) and over a relay connection (a stub front: one channel per call).
func TestStreamEndToEnd(t *testing.T) {
	requireSSH(t)
	a, front := newAcme(t), newClient(t)
	acme := `{"name":"acme","issuer":"https://id.example","audience":"https://h.example","web_client_id":"web","authorization_endpoint":"https://id.example/a","token_endpoint":"https://id.example/t",` +
		`"jwks":{"keys":[{"kty":"OKP","crv":"Ed25519","x":"` + b64(a.priv.Public().(ed25519.PublicKey)) + `","kid":"k1"}]},"rules":[{"match":{"sub":"carol"},"grants":[{"mode":"read","scope":"label:board=brd_1"}]}]}`
	on := relayOn
	on.Web = true
	f := relayFixture(t, on, front, acme)
	f.serve(t)
	writer := newClient(t)
	cred, _ := f.credential(t, "card", writer)
	benchID := strings.TrimPrefix(cred.User, "b-") // remoteca.Principal
	f.stock(t, writer, cred).start(t, cred.User, nil, "echo started; i=0; while :; do i=$((i+1)); echo tick$i; sleep 0.1; done")
	socket := filepath.Join(t.TempDir(), "b.sock")
	ln, err := net.Listen("unix", socket)
	door, derr := f.relayDial(front)
	if err != nil || derr != nil {
		t.Fatal(err, derr)
	}
	defer door.Close()
	benchd := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.access.Route(w, r, 0, nil) })}
	go benchd.Serve(ln)
	defer benchd.Close()
	session := func(reply webproto.RelayReply, err error) string {
		got, perr := webproto.ParseSessionReply(reply.Body)
		if s, ok := got.(*webproto.Session); ok && err == nil && perr == nil {
			return s.Session
		}
		t.Fatal("sign-in", reply.Status, string(reply.Body), err, perr)
		return ""
	}
	login := func(source string) webproto.RelayRequest {
		return webproto.RelayRequest{Method: "POST", Path: "/v2/web/sessions", Source: source, Body: a.webLogin("carol")}
	}
	handles := map[string]string{"socket": session(f.socketAsk(login("192.0.2.7")), nil), "relay": session(relayAsk(door, login("203.0.113.9")))}
	tick := regexp.MustCompile(`tick[0-9]+\n`)
	for name, relay := range map[string]webserver.Relayer{"socket": webserver.NewRelay(socket), "relay": relayer{c: door}} {
		streams := webstream.New(relay, signedIn{handles[name], benchID}, nil, nil)
		web := httptest.NewServer(streams)
		resp, err := (&http.Client{Timeout: 2 * time.Second}).Get(web.URL + "/api/k/card/stream")
		if err != nil {
			t.Fatal(name, err)
		}
		n, last := 0, []byte(nil) // out events so far; the latest's bytes
		for lines := bufio.NewScanner(resp.Body); (n < 2 || !tick.Match(last)) && lines.Scan(); {
			if raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(lines.Text(), "data: ")); err == nil && len(raw) > 0 {
				n, last = n+1, raw
			}
		}
		if n < 2 || !tick.Match(last) { // the connect call makes one; the long-poll the rest
			t.Fatalf("%s: no live counter within 2 s (%d out events): %q", name, n, last)
		}
		streams.Close()
		resp.Body.Close()
		web.Close()
	}
}
