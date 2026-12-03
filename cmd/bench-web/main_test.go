package main

import (
	"bytes"
	"errors"
	"net/netip"
	"os/user"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/activation"
)

func noService(name string) (*user.User, error) { return nil, user.UnknownUserError(name) }

func loaded(s activation.Switches, err error) func() (activation.Switches, error) {
	return func() (activation.Switches, error) { return s, err }
}

func TestWebOffExitsZero(t *testing.T) {
	var stderr bytes.Buffer
	e := env{uid: 1000, euid: 1000, lookup: noService, load: loaded(activation.Switches{FreshPayload: true, Cancellation: true}, nil), stderr: &stderr}
	if code := run([]string{"bench-web"}, e); code != 0 || !strings.Contains(stderr.String(), "web is off") {
		t.Fatalf("web off: exit %d, %q; want 0 and \"web is off\"", code, stderr.String())
	}
}

func TestRefusesPlainHTTPOffLoopbackAtStart(t *testing.T) {
	s := activation.Switches{FreshPayload: true, Cancellation: true, RemoteAccess: true,
		RemoteFleetAddress: netip.MustParseAddrPort("100.64.0.7:2222"), RemoteWatchers: true, RemoteKeys: true,
		Web: true, WebAddress: netip.MustParseAddrPort("100.64.0.9:8443")}
	var stderr bytes.Buffer
	code := run([]string{"bench-web"}, env{uid: 1000, euid: 1000, lookup: noService, load: loaded(s, nil), stderr: &stderr})
	if code != 1 || !strings.Contains(stderr.String(), "web_address off loopback requires web_tls_cert and web_tls_key") {
		t.Fatalf("exit %d, %q", code, stderr.String())
	}
}

func TestStartRefusals(t *testing.T) {
	service := func(string) (*user.User, error) { return &user.User{Uid: "991", Username: "superbench"}, nil }
	off := loaded(activation.Switches{}, nil)
	for _, tc := range []struct {
		name string
		args []string
		e    env
		code int
		want string
	}{
		{"root", []string{"bench-web"}, env{uid: 0, euid: 0, lookup: noService, load: off}, 1, "root"},
		{"service user", []string{"bench-web"}, env{uid: 991, euid: 991, lookup: service, load: off}, 1, "superbench"},
		{"bad activation", []string{"bench-web"}, env{uid: 1000, euid: 1000, lookup: noService, load: loaded(activation.Switches{}, errors.New("unsafe file"))}, 1, "unsafe file"},
		{"argument", []string{"bench-web", "extra"}, env{uid: 1000, euid: 1000, lookup: noService, load: off}, 2, "unexpected"},
		{"unknown flag", []string{"bench-web", "--listen", "x"}, env{uid: 1000, euid: 1000, lookup: noService, load: off}, 2, ""},
		{"relative socket", []string{"bench-web", "--socket", "benchd.sock"}, env{uid: 1000, euid: 1000, lookup: noService, load: off}, 2, "absolute"},
	} {
		var stderr bytes.Buffer
		tc.e.stderr = &stderr
		if code := run(tc.args, tc.e); code != tc.code || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%s: exit %d, %q; want %d with %q", tc.name, code, stderr.String(), tc.code, tc.want)
		}
	}
}
