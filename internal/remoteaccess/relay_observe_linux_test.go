package remoteaccess

import (
	"bytes"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// relayAsk sends req on its own subsystem channel, as a workspace front does.
func relayAsk(c *ssh.Client, req webproto.RelayRequest) (webproto.RelayReply, error) {
	ch, reqs, err := c.OpenChannel("session", nil)
	if err != nil {
		return webproto.RelayReply{}, err
	}
	defer ch.Close()
	go ssh.DiscardRequests(reqs)
	if ok, err := ch.SendRequest("subsystem", true, ssh.Marshal(struct{ Name string }{webproto.RelaySubsystem})); !ok || err != nil {
		return webproto.RelayReply{}, errors.Join(errors.New("subsystem refused"), err)
	}
	if err := errors.Join(webproto.WriteRelayRequest(ch, req), ch.CloseWrite()); err != nil {
		return webproto.RelayReply{}, err
	}
	return webproto.ReadRelayReply(ch)
}

// socketAsk sends req to Access.Route as the socket relay (uid 0).
func (f *fixture) socketAsk(req webproto.RelayRequest) webproto.RelayReply {
	r := httptest.NewRequest(req.Method, "http://local"+req.Path, bytes.NewReader(req.Body))
	for name, value := range map[string]string{webproto.HeaderSession: req.Session, webproto.HeaderSource: req.Source} {
		if value != "" {
			r.Header.Set(name, value)
		}
	}
	w := httptest.NewRecorder()
	f.access.Route(w, r, 0, nil)
	return webproto.RelayReply{Status: w.Code, Body: w.Body.Bytes()}
}

// webLogin is a sign-in body with a fresh acme web token for sub.
func (a *acme) webLogin(sub string) []byte {
	a.n++
	now, nonce := time.Now().Unix(), "0123456789abcdefghij"
	claims, _ := json.Marshal(map[string]any{"iss": "https://id.example", "aud": "web", "sub": sub, "iat": now, "exp": now + 300, "jti": "web-" + strconv.Itoa(a.n), "nonce": nonce})
	input := b64([]byte(`{"alg":"EdDSA","kid":"k1"}`)) + "." + b64(claims)
	return []byte(`{"version":"superbench.web-session.v1","oidc":{"issuer":"acme","id_token":"` + input + "." + b64(ed25519.Sign(a.priv, []byte(input))) + `","nonce":"` + nonce + `"}}`)
}

// A relay key reaches benchd's web routes through the real door: carol,
// signed in through the front with an acme token, observes the bench her
// rule covers; dave, whose rule covers another board, gets the not_found a
// bench that does not exist gets, byte for byte, through the front and on
// the socket (each path naming a session it opened). A session the front
// opened is unknown on the socket (forbidden, as a dead one), and one the
// socket opened is unknown to the front. Each session row carries the source
// its path reported.
func TestRelayServesObservations(t *testing.T) {
	a, front := newAcme(t), newClient(t)
	x := b64(a.priv.Public().(ed25519.PublicKey))
	acme := `{"name":"acme","issuer":"https://id.example","audience":"https://h.example","web_client_id":"web","authorization_endpoint":"https://id.example/a","token_endpoint":"https://id.example/t",` +
		`"jwks":{"keys":[{"kty":"OKP","crv":"Ed25519","x":"` + x + `","kid":"k1"}]},"rules":[` +
		`{"match":{"sub":"carol"},"grants":[{"mode":"read","scope":"label:board=brd_1"}]},{"match":{"sub":"dave"},"grants":[{"mode":"read","scope":"label:board=brd_2"}]}]}`
	on := relayOn
	on.Web = true // the socket relay too, to compare
	f := relayFixture(t, on, front, acme)
	f.serve(t)
	m, err := remotestate.ForStore(f.ops.Store, f.scopes)
	if err != nil {
		t.Fatal(err)
	}
	var benchID string
	if err := m.Prep.Update(func(rows benchstate.Database, _ *sql.Tx) error { benchID = rows["card"].Workspace.ID; return nil }); err != nil || benchID == "" {
		t.Fatal("bench", err)
	}
	c, err := f.relayDial(front)
	if err != nil {
		t.Fatal("relay key", err)
	}
	defer c.Close()
	relay := func(req webproto.RelayRequest) webproto.RelayReply {
		t.Helper()
		reply, err := relayAsk(c, req)
		if err != nil {
			t.Fatal(req.Path, err)
		}
		return reply
	}
	signIn := func(reply webproto.RelayReply) string {
		t.Helper()
		got, err := webproto.ParseSessionReply(reply.Body)
		s, ok := got.(*webproto.Session)
		if reply.Status != 200 || err != nil || !ok {
			t.Fatal("sign-in", reply.Status, string(reply.Body), err)
		}
		return s.Session
	}
	carol := signIn(relay(webproto.RelayRequest{Method: "POST", Path: "/v2/web/sessions", Source: "203.0.113.9", Body: a.webLogin("carol")}))
	dave := signIn(relay(webproto.RelayRequest{Method: "POST", Path: "/v2/web/sessions", Source: "203.0.113.9", Body: a.webLogin("dave")}))
	carolS := signIn(f.socketAsk(webproto.RelayRequest{Method: "POST", Path: "/v2/web/sessions", Source: "192.0.2.7", Body: a.webLogin("carol")}))
	daveS := signIn(f.socketAsk(webproto.RelayRequest{Method: "POST", Path: "/v2/web/sessions", Source: "192.0.2.7", Body: a.webLogin("dave")}))

	observe := func(handle, key, id string) webproto.RelayRequest {
		body := `{"version":"` + webproto.ObservationVersion + `","operation":"now","key":"` + key + `","bench_id":"` + id + `"}`
		return webproto.RelayRequest{Method: "POST", Path: "/v2/web/observe", Session: handle, Body: []byte(body)}
	}
	for name, reply := range map[string]webproto.RelayReply{"relay": relay(observe(carol, "card", benchID)), "socket": f.socketAsk(observe(carolS, "card", benchID))} {
		if reply.Status != 200 || !strings.Contains(string(reply.Body), benchID) {
			t.Fatal("granted via", name, reply.Status, string(reply.Body))
		}
	}
	missing := strings.Repeat("0", 32)
	var notFound []webproto.RelayReply
	for _, c := range [][2]webproto.RelayRequest{
		{observe(dave, "card", benchID), observe(daveS, "card", benchID)},
		{observe(carol, "card", missing), observe(carolS, "card", missing)},
		{observe(dave, "nope", benchID), observe(daveS, "nope", benchID)},
	} {
		notFound = append(notFound, relay(c[0]), f.socketAsk(c[1]))
	}
	for _, reply := range notFound {
		if reply.Status != 404 || !bytes.Equal(reply.Body, notFound[0].Body) || !strings.Contains(string(reply.Body), `"not_found"`) {
			t.Fatalf("not_found replies differ: %d %s / %s", reply.Status, reply.Body, notFound[0].Body)
		}
	}
	dead := relay(observe(strings.Repeat("h", 43), "card", benchID))
	for name, reply := range map[string]webproto.RelayReply{"front's on the socket": f.socketAsk(observe(carol, "card", benchID)), "socket's through the front": relay(observe(carolS, "card", benchID))} {
		if reply.Status != 403 || !bytes.Equal(reply.Body, dead.Body) {
			t.Fatal(name, reply.Status, string(reply.Body))
		}
	}
	s, _ := f.status(t, "")
	sources := map[string]int{}
	for _, w := range s.WebSessions {
		sources[w.Source]++
	}
	if len(s.WebSessions) != 4 || sources["203.0.113.9"] != 2 || sources["192.0.2.7"] != 2 {
		t.Fatalf("web sessions %+v", s.WebSessions)
	}
}
