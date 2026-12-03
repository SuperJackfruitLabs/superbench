package remoteaccess

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotessh"
)

// acme is a token issuer with an inline Ed25519 key set: no network.
type acme struct {
	priv ed25519.PrivateKey
	n    int
}

func newAcme(t *testing.T) *acme {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &acme{priv: priv}
}

var b64 = base64.RawURLEncoding.EncodeToString

// issuer is acme's policy entry: one rule per sub, each reading and writing
// board=brd_1.
func (a *acme) issuer(subs ...string) string {
	rules := []string{}
	for _, sub := range subs {
		rules = append(rules, `{"match":{"sub":"`+sub+`"},"grants":[{"mode":"read","scope":"label:board=brd_1"},{"mode":"write","scope":"label:board=brd_1"}]}`)
	}
	x := b64(a.priv.Public().(ed25519.PublicKey))
	return `{"name":"acme","issuer":"https://id.example","audience":"https://h.example","jwks":{"keys":[{"kty":"OKP","crv":"Ed25519","x":"` + x + `","kid":"k1"}]},"rules":[` + strings.Join(rules, ",") + `]}`
}

// token is a fresh acme token for sub, valid five minutes.
func (a *acme) token(sub string) []byte {
	a.n++
	now := time.Now().Unix()
	claims, _ := json.Marshal(map[string]any{"iss": "https://id.example", "aud": "https://h.example", "sub": sub, "iat": now, "exp": now + 300, "jti": strconv.Itoa(a.n)})
	input := b64([]byte(`{"alg":"EdDSA","kid":"k1"}`)) + "." + b64(claims)
	return []byte(input + "." + b64(ed25519.Sign(a.priv, []byte(input))))
}

var oidcOn = activation.Switches{RemoteWatchers: true, RemoteKeys: true, RemoteOIDC: true}

// oidcFixture serves card with every remote switch on, alice and bob
// listed, and acme trusted for carol.
func oidcFixture(t *testing.T) (*fixture, map[string]client, string, *acme) {
	t.Helper()
	a := newAcme(t)
	f, keys, path := policyFixture(t, oidcOn, a.issuer("carol"), "card")
	return f, keys, path, a
}

// oidc asks the door as stock ssh does, the token on stdin: stdout and the
// client's error.
func (s *stock) oidc(t *testing.T, mode, key string, token []byte) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := s.command(ctx, remotessh.CredentialUser, nil, "oidc "+mode+" "+key)
	var out, errOut bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(append(token, '\n')), &out, &errOut
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("door oidc %s %s timed out: %s", mode, key, errOut.String())
	}
	return out.String(), err
}

// askOIDC is ask for an OIDC caller.
func (s *stock) askOIDC(t *testing.T, mode, key string, token []byte) remoteproto.KeyCredential {
	t.Helper()
	out, err := s.oidc(t, mode, key, token)
	if err != nil {
		t.Fatalf("door oidc %s %s: %v %q", mode, key, err, out)
	}
	var k remoteproto.KeyCredential
	result(t, http.StatusOK, []byte(out), &k)
	s.certificate(t, k.Certificate)
	return k
}

// Review Focus 5: with remote_oidc off, or on with no issuer, an unlisted key
// is refused at authentication and a listed key's oidc command is M4's
// invalid_request. Off, no verifier or key source exists.
func TestUnlistedKeyRefusedWhenOIDCOff(t *testing.T) {
	a := newAcme(t)
	for name, c := range map[string]struct {
		on      activation.Switches
		issuers string
	}{"remote_oidc off": {keysOn, a.issuer("carol")}, "no issuer": {oidcOn, ""}} {
		t.Run(name, func(t *testing.T) {
			f, keys, _ := policyFixture(t, c.on, c.issuers, "card")
			f.door(t, newClient(t)).refused(t, remotessh.CredentialUser, name)
			alice := f.door(t, keys["alice"])
			if out, err := alice.oidc(t, "read", "card", a.token("carol")); err == nil || !strings.Contains(out, `"invalid_request"`) {
				t.Fatalf("a listed key's oidc command: %v %q", err, out)
			}
			alice.ask(t, "read", "card")
			if s, _ := f.status(t, "card"); slices.Contains(s.Features, "oidc") != c.on.RemoteOIDC || (f.access.verifier == nil) == c.on.RemoteOIDC || (f.access.jwks == nil) == c.on.RemoteOIDC {
				t.Fatalf("features %v, verifier %v, key source %v", s.Features, f.access.verifier != nil, f.access.jwks != nil)
			}
		})
	}
}

// Review Focus 5 with stock ssh: an unlisted key gets nothing but oidc.
func TestUnlistedKeyOnlyOIDCWithStockSSH(t *testing.T) {
	f, _, _, _ := oidcFixture(t)
	s := f.door(t, newClient(t))
	scopes := func() int { f.scopes.mu.Lock(); defer f.scopes.mu.Unlock(); return len(f.scopes.created) }
	created := scopes()
	for _, c := range []struct {
		extra  []string
		remote string
	}{
		{nil, "read card"}, {nil, "write card"}, {nil, ""}, {[]string{"-tt"}, ""}, {[]string{"-s"}, "sftp"},
		{[]string{"-A"}, "read card"}, {[]string{"-o", "SendEnv=LANG"}, "read card"},
		{[]string{"-o", "ExitOnForwardFailure=yes", "-R", "0:127.0.0.1:9"}, "read card"},
	} {
		var remote []string
		if c.remote != "" {
			remote = []string{c.remote}
		}
		out, errOut, err := s.run(t, remotessh.CredentialUser, c.extra, remote...)
		if err == nil || strings.Contains(out, `"ok":true`) || strings.HasSuffix(c.remote, " card") && !strings.Contains(out, `"forbidden"`) && !slices.Contains(c.extra, "-R") {
			t.Fatalf("%v %q: %v %q %s", c.extra, c.remote, err, out, errOut)
		}
	}
	if st, _ := f.status(t, "card"); len(st.Sessions) != 0 || len(st.Certificates) != 0 || scopes() != created {
		t.Fatalf("sessions %+v, certificates %+v, scopes %d -> %d", st.Sessions, st.Certificates, created, scopes())
	}
}

// Stock ssh is the whole client: a token on stdin certifies the key that
// logged in, listed or not, and the certificate reaches the bench.
func TestOIDCOpenSSHReadAndWatch(t *testing.T) {
	f, keys, _, a := oidcFixture(t)
	s := f.door(t, newClient(t))
	k := s.askOIDC(t, "read", "card", a.token("carol"))
	if k.Principal != "acme:carol" || k.Mode != "read" || !strings.HasPrefix(k.User, "b-") || k.Address != f.addr {
		t.Fatalf("read credential %+v", k)
	}
	if out, errOut, err := s.run(t, k.User, nil, "git -C api log -1 --format=%s; pwd"); err != nil || out != "base\n"+k.WorkingDirectory+"\n" {
		t.Fatalf("OIDC watcher: %q %v %s", out, err, errOut)
	}
	if listed := f.door(t, keys["alice"]).askOIDC(t, "read", "card", a.token("carol")); listed.Principal != "acme:carol" {
		t.Fatalf("a listed key's oidc read: %+v", listed)
	}
	if out, err := s.oidc(t, "write", "card", a.token("carol")); err == nil || !strings.Contains(out, `"not_holder"`) {
		t.Fatalf("write while worker holds the lease: %v %q", err, out)
	}
	f.holdFor(t, "card", "acme:carol")
	w := s.askOIDC(t, "write", "card", a.token("carol"))
	out, errOut, err := s.run(t, w.User, nil, "echo x > f")
	if raw, rerr := os.ReadFile(filepath.Join(w.WorkingDirectory, "f")); err != nil || rerr != nil || string(raw) != "x\n" {
		t.Fatalf("OIDC writer: %q %v %s; file %q %v", out, err, errOut, raw, rerr)
	}
	if st, _ := f.status(t, "card"); !slices.Contains(st.Features, "oidc") {
		t.Fatalf("features %v", st.Features)
	}
}

// remote_oidc without remote_keys: the door takes tokens, and a key the
// policy lists is only another unlisted key.
func TestOIDCWithoutKeys(t *testing.T) {
	a := newAcme(t)
	f, keys, _ := policyFixture(t, activation.Switches{RemoteWatchers: true, RemoteOIDC: true}, a.issuer("carol"), "card")
	alice := f.door(t, keys["alice"])
	if out, _, err := alice.run(t, remotessh.CredentialUser, nil, "read card"); err == nil || !strings.Contains(out, `"forbidden"`) {
		t.Fatalf("a listed key with remote_keys off: %v %q", err, out)
	}
	if k := alice.askOIDC(t, "read", "card", a.token("carol")); k.Principal != "acme:carol" {
		t.Fatalf("read credential %+v", k)
	}
}

// Review Focus 4: a reload without carol's rule, or without her issuer,
// closes her watcher, writer and idle ssh -N within 2 s and refuses her
// certificates; a key-list session stays up.
func TestReloadCutsIssuerSessions(t *testing.T) {
	for _, removed := range []string{"rule", "issuer"} {
		t.Run(removed, func(t *testing.T) {
			f, keys, path, a := oidcFixture(t)
			f.holdFor(t, "card", "acme:carol")
			c := newClient(t)
			read, write := f.door(t, c), f.door(t, c)
			r, w := read.askOIDC(t, "read", "card", a.token("carol")), write.askOIDC(t, "write", "card", a.token("carol"))
			ls := []*live{read.start(t, r.User, nil, "echo started; exec sleep 30"), write.start(t, w.User, nil, "echo started; exec sleep 30"), write.start(t, w.User, nil)}
			bob := f.door(t, keys["bob"])
			kept := bob.start(t, bob.ask(t, "read", "card").User, nil, "echo started; exec sleep 30")

			issuers := map[string]string{"rule": a.issuer("dave"), "issuer": ""}[removed]
			writePolicy(t, path, keys, issuers, "alice", "bob")
			reloaded := time.Now()
			f.reload(t, http.StatusOK)
			for i, l := range ls {
				l.exitedBy(t, reloaded.Add(2*time.Second), []string{"watcher", "writer", "idle"}[i])
			}
			read.refused(t, r.User, "removed "+removed+"'s watcher certificate")
			write.refused(t, w.User, "removed "+removed+"'s writer certificate")
			out, err := read.oidc(t, "read", "card", a.token("carol"))
			if err == nil || removed == "rule" && !strings.Contains(out, `"forbidden"`) || removed == "issuer" && out != "" {
				t.Fatalf("carol after her %s went: %v %q", removed, err, out)
			}
			if !kept.running() {
				t.Fatalf("a key-list watcher was cut by the reload: %s", kept.stderr.String())
			}
		})
	}
}

// One verifier for the process: a token spent before a reload stays spent.
// A key set that does not parse refuses the reload (keeping the running
// policy) and refuses New.
func TestReloadKeepsReplaySet(t *testing.T) {
	f, keys, path, a := oidcFixture(t)
	s := f.door(t, newClient(t))
	token := a.token("carol")
	s.askOIDC(t, "read", "card", token)
	f.reload(t, http.StatusOK)
	if out, err := s.oidc(t, "read", "card", token); err == nil || !strings.Contains(out, `"invalid_token"`) {
		t.Fatalf("a token replayed after a reload: %v %q", err, out)
	}
	writePolicy(t, path, keys, strings.Replace(a.issuer("carol"), `"x":"`, `"x":"AAAA`, 1), "alice", "bob")
	if _, err := loadPolicy(path); err != nil {
		t.Fatal("the parser alone refused the bad key set:", err)
	}
	if body := f.reload(t, http.StatusBadRequest); !strings.Contains(body, `"invalid_policy"`) {
		t.Fatalf("reload of a bad key set: %s", body)
	}
	s.askOIDC(t, "read", "card", a.token("carol"))
	on := oidcOn
	on.FreshPayload, on.RemoteAccess, on.RemoteFleetAddress = true, true, netip.MustParseAddrPort(f.addr)
	if _, err := New(f.ops.Store, on, nil, nil, 0); err == nil {
		t.Fatal("New accepted a key set that does not parse")
	}
}

// Web on, relay uid 0: Serve starts the web routes, Route hands them /v2/web/,
// the relay signs carol in and remote status lists her web session.
func TestWebServedThroughAccess(t *testing.T) {
	a, on := newAcme(t), oidcOn
	on.Web = true
	f, _, _ := policyFixture(t, on, strings.Replace(a.issuer("carol"), `"audience"`, `"web_client_id":"web","authorization_endpoint":"https://id.example/a","token_endpoint":"https://id.example/t","audience"`, 1), "card")
	now, nonce := time.Now().Unix(), "0123456789abcdefghij"
	claims, _ := json.Marshal(map[string]any{"iss": "https://id.example", "aud": "web", "sub": "carol", "iat": now, "exp": now + 300, "jti": "web", "nonce": nonce})
	input := b64([]byte(`{"alg":"EdDSA","kid":"k1"}`)) + "." + b64(claims)
	login := json.RawMessage(`{"version":"superbench.web-session.v1","oidc":{"issuer":"acme","id_token":"` + input + "." + b64(ed25519.Sign(a.priv, []byte(input))) + `","nonce":"` + nonce + `"}}`)
	code, body := f.route(t, 0, "/v2/web/sessions", login)
	if s, _ := f.status(t, ""); code != 200 || len(s.WebSessions) != 1 || s.WebSessions[0].Principal != "acme:carol" || !slices.Contains(s.Features, "web") {
		t.Fatal(code, string(body), s.WebSessions, s.Features)
	}
}
