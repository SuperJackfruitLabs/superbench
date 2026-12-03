package remoteaccess

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteschema"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/webproto"
)

// relayFixture serves on's switches with a policy whose only key entry is
// the relay "front" for c, and issuers.
func relayFixture(t *testing.T, on activation.Switches, c client, issuers ...string) *fixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "remote-policy.json")
	raw := `{"version":"superbench.remote-policy.v1","coordinators":[],"issuers":[` + strings.Join(issuers, ",") + `],"keys":[{"kind":"relay","name":"front","public_key":"` + c.authorized + `"}]}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	usePolicy(t, path)
	real := loadPolicy
	loadPolicy = func(path string) (remotepolicy.Policy, error) {
		raw, _ := os.ReadFile(path)
		return remotepolicy.Parse(raw)
	}
	t.Cleanup(func() { loadPolicy = real })
	return buildFixture(t, on, "card") // a bench, so the operation state exists
}

func (f *fixture) relayDial(c client) (*ssh.Client, error) {
	return ssh.Dial("tcp", f.addr, &ssh.ClientConfig{User: remoteproto.DoorUser, Auth: []ssh.AuthMethod{ssh.PublicKeys(c.signer)}, HostKeyCallback: ssh.FixedHostKey(f.access.authority.HostSigner().PublicKey()), Timeout: 5 * time.Second})
}

// relayRows reads every relay connection row, oldest first.
func relayRows(t *testing.T, m remotestate.Manager) []remoteschema.RelayConn {
	t.Helper()
	var out []remoteschema.RelayConn
	err := m.Prep.Update(func(_ benchstate.Database, tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT relay,fingerprint,source,end_reason,channels FROM remote_relay_connections ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r remoteschema.RelayConn
			if err := rows.Scan(&r.Relay, &r.Fingerprint, &r.Source, &r.EndReason, &r.Channels); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

var relayOn = activation.Switches{RemoteWatchers: true, RemoteKeys: true, RemoteOIDC: true, WebRelay: true}

// OIDC stays off in the refused cases (the fixture names no issuer), so the
// door has no unlisted-key path. With web_relay off (web on or not), or
// remote_keys off, a relay key is refused like an
// unlisted key and writes no row. With both on, it reaches the relay path:
// one row per connection in the store, ended "closed", and a row an earlier
// process left open is ended "restart" when Serve starts.
func TestWebRelayOffNoRelay(t *testing.T) {
	front := newClient(t)
	for name, on := range map[string]activation.Switches{
		"web_relay off":   {RemoteWatchers: true, RemoteKeys: true},
		"web on alone":    {RemoteWatchers: true, RemoteKeys: true, Web: true},
		"remote_keys off": {RemoteWatchers: true, WebRelay: true},
	} {
		f := relayFixture(t, on, front)
		f.serve(t)
		if c, err := f.relayDial(front); err == nil {
			_ = c.Close()
			t.Fatal(name, "relay key authenticated")
		}
		m, err := remotestate.ForStore(f.ops.Store, f.scopes)
		if err != nil {
			t.Fatal(err)
		}
		if rows := relayRows(t, m); len(rows) != 0 {
			t.Fatal(name, "rows", rows)
		}
	}
	f := relayFixture(t, relayOn, front)
	m, err := remotestate.ForStore(f.ops.Store, f.scopes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.RelayStarted(remoteschema.RelayConn{Relay: "front", Fingerprint: "SHA256:left", Source: "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	f.serve(t)
	c, err := f.relayDial(front)
	if err != nil {
		t.Fatal("relay key with web_relay on", err)
	}
	ch, reqs, err := c.OpenChannel("session", nil)
	if err != nil {
		t.Fatal(err)
	}
	go ssh.DiscardRequests(reqs)
	if ok, err := ch.SendRequest("subsystem", true, ssh.Marshal(struct{ Name string }{webproto.RelaySubsystem})); !ok || err != nil {
		t.Fatal("subsystem", ok, err)
	}
	if err := errors.Join(webproto.WriteRelayRequest(ch, webproto.RelayRequest{Method: "POST", Path: "/v2/web/config"}), ch.CloseWrite()); err != nil {
		t.Fatal(err)
	}
	if reply, err := webproto.ReadRelayReply(ch); err != nil || reply.Status == 0 {
		t.Fatal("reply", reply, err)
	}
	_ = c.Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		rows := relayRows(t, m)
		fp := ssh.FingerprintSHA256(front.signer.PublicKey())
		if len(rows) == 2 && rows[0].EndReason == "restart" && rows[1] == (remoteschema.RelayConn{Relay: "front", Fingerprint: fp, Source: "127.0.0.1", EndReason: "closed", Channels: 1}) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("rows %+v", rows)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
