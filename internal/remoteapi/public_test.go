package remoteapi

import (
	"bytes"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
)

const publicAddress = "203.0.113.7:2222"

// publicIn requires body to carry public_address exactly when on, and then
// with the public address.
func publicIn(t *testing.T, what string, body []byte, on bool) {
	t.Helper()
	has, named := bytes.Contains(body, []byte(`"public_address"`)), bytes.Contains(body, []byte(`"public_address":"`+publicAddress+`"`))
	if has != on || named != on {
		t.Fatalf("%s with public %v: %s", what, on, body)
	}
}

func TestStatusPublicAddress(t *testing.T) {
	f := newFixture(t)
	for _, c := range []struct {
		public, watchers bool
		features         string
	}{{false, false, "labels"}, {true, false, "labels,public"}, {true, true, "labels,public,watchers"}} {
		f.h.PublicAddress, f.h.Watchers = "", c.watchers
		if c.public {
			f.h.PublicAddress = publicAddress
		}
		status, body := f.status(t, "")
		var st remoteproto.Status
		decoded(t, status, body, "remote_status", &st)
		publicIn(t, "status", body, c.public)
		if strings.Join(st.Features, ",") != c.features || bytes.Contains(body, []byte(`"public"`)) != c.public {
			t.Fatalf("features %v, want %s: %s", st.Features, c.features, body)
		}
	}
}

// Every certificate reply (writer, watcher, key list and OIDC) names the
// public address while it is set, and never otherwise.
func TestCertificateReplyPublicAddress(t *testing.T) {
	replies := map[string]func(t *testing.T) (*fixture, func() []byte){
		"writer": func(t *testing.T) (*fixture, func() []byte) {
			f := newFixture(t)
			return f, func() []byte { _, body := f.credential(t, operator, ed25519Line(t)); return body }
		},
		"watcher": func(t *testing.T) (*fixture, func() []byte) {
			f := newFixture(t)
			watching(t, f)
			f.added(t, operator, "principal", "alice", "key", "card")
			return f, func() []byte { _, body := f.watch(t, operator, "card", "alice", ed25519Line(t)); return body }
		},
		"key": func(t *testing.T) (*fixture, func() []byte) {
			f, keys := doorFixture(t)
			return f, func() []byte { body, _ := f.ask(t, keys["wk"], "read card"); return body }
		},
		"oidc": func(t *testing.T) (*fixture, func() []byte) {
			o := oidcDoor(t)
			return o.fixture, func() []byte { body, _ := o.answer(t, ed25519Line(t), "oidc read card", o.jwt("alice")); return body }
		},
	}
	for name, setup := range replies {
		t.Run(name, func(t *testing.T) {
			f, reply := setup(t)
			for _, on := range []bool{false, true, false} {
				f.h.PublicAddress = ""
				if on {
					f.h.PublicAddress = publicAddress
				}
				body := reply()
				if !bytes.Contains(body, []byte(`"ok":true`)) {
					t.Fatalf("%s refused: %s", name, body)
				}
				publicIn(t, name, body, on)
			}
		})
	}
}
