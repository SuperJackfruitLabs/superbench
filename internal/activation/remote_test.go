package activation

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
)

const remoteHead = `{"version":"superbench.activation.v1","fresh_payload":true,"cancellation":true`

func okCheck() error { return nil }

func TestRemoteAccessParses(t *testing.T) {
	s, err := Parse([]byte(remoteHead + `,"remote_access":true,"remote_fleet_address":"100.64.0.7:2222"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !s.RemoteAccess || s.RemoteFleetAddress != netip.MustParseAddrPort("100.64.0.7:2222") || !s.Any() {
		t.Fatalf("%+v", s)
	}
	if err := s.Check(okCheck, okCheck); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(s.String(), " remote_access=true remote_fleet_address=100.64.0.7:2222 remote_watchers=false remote_keys=false remote_oidc=false remote_access_public=false remote_public_address=- web_relay=false web=false web_address=- web_tls_cert=- web_tls_key=- web_public_url=- web_acme=false web_acme_email=-") {
		t.Fatal(s.String())
	}
	only, err := Parse([]byte(`{"version":"superbench.activation.v1","remote_access":true}`))
	if err != nil || !only.Any() {
		t.Fatal(only, err)
	}
}

func TestRemoteFleetAddressRefusals(t *testing.T) {
	for _, value := range []string{`"0.0.0.0:2222"`, `"[::]:2222"`, `"[::ffff:0.0.0.0]:2222"`, `"host:2222"`, `"100.64.0.7:0"`,
		`"100.64.0.7"`, `2222`, `null`, `"[fe80::1%eth0]:22"`, `""`, `true`} {
		_, err := Parse([]byte(remoteHead + `,"remote_access":true,"remote_fleet_address":` + value + `}`))
		if !errors.Is(err, ErrActivation) {
			t.Errorf("%s: %v", value, err)
		}
	}
}

func TestRemoteAccessRequiresFreshPayload(t *testing.T) {
	s, err := Parse([]byte(`{"version":"superbench.activation.v1","remote_access":true,"remote_fleet_address":"100.64.0.7:2222"}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Check(okCheck, okCheck); err == nil || !strings.Contains(err.Error(), "remote_access requires fresh_payload") {
		t.Fatal(err)
	}
}

func TestRemoteAccessRequiresAddress(t *testing.T) {
	s, err := Parse([]byte(remoteHead + `,"remote_access":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Check(okCheck, okCheck); err == nil || !strings.Contains(err.Error(), "remote_access requires remote_fleet_address") {
		t.Fatal(err)
	}
}

func TestAddressRequiresRemoteAccess(t *testing.T) {
	s, err := Parse([]byte(remoteHead + `,"remote_fleet_address":"100.64.0.7:2222"}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Check(okCheck, okCheck); err == nil || !strings.Contains(err.Error(), "remote_fleet_address requires remote_access") {
		t.Fatal(err)
	}
}

func publicCheck(t *testing.T, body string) error {
	t.Helper()
	s, err := Parse([]byte(remoteHead + "," + body + "}"))
	if err != nil {
		return err
	}
	return s.Check(okCheck, okCheck)
}

func TestPublicNeedsRemoteAccess(t *testing.T) {
	err := publicCheck(t, `"remote_access_public":true,"remote_public_address":"203.0.113.5:2222"`)
	if err == nil || !strings.Contains(err.Error(), "remote_access_public requires remote_access") {
		t.Fatal(err)
	}
}

func TestPublicNeedsAddress(t *testing.T) {
	err := publicCheck(t, `"remote_access_public":true,"remote_access":true,"remote_fleet_address":"100.64.0.7:2222"`)
	if err == nil || !strings.Contains(err.Error(), "remote_access_public requires remote_public_address") {
		t.Fatal(err)
	}
}

func TestPublicAddressNeedsPublic(t *testing.T) {
	err := publicCheck(t, `"remote_public_address":"203.0.113.5:2222","remote_access":true,"remote_fleet_address":"100.64.0.7:2222"`)
	if err == nil || !strings.Contains(err.Error(), "remote_public_address requires remote_access_public") {
		t.Fatal(err)
	}
}

func TestPublicAddressValidated(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:2222", "[::]:2222", "1.2.3.4:0", "fe80::1%eth0:22", "[fe80::1%eth0]:22", "[::ffff:0.0.0.0]:2222", "host:22"} {
		_, err := Parse([]byte(remoteHead + `,"remote_public_address":"` + addr + `"}`))
		if !errors.Is(err, ErrActivation) || !strings.Contains(err.Error(), "remote_public_address must be an ip:port string with a nonzero port, no zone and a specific address") {
			t.Errorf("%s: %v", addr, err)
		}
	}
}

func TestPublicAddressDiffersFromFleet(t *testing.T) {
	err := publicCheck(t, `"remote_access_public":true,"remote_public_address":"100.64.0.7:2222","remote_access":true,"remote_fleet_address":"100.64.0.7:2222"`)
	if err == nil || !strings.Contains(err.Error(), "remote_public_address must differ from remote_fleet_address") {
		t.Fatal(err)
	}
}

func TestPublicAddressDiffersAfterUnmap(t *testing.T) {
	for _, pair := range [][2]string{{"[::ffff:100.64.0.7]:2222", "100.64.0.7:2222"}, {"100.64.0.7:2222", "[::ffff:100.64.0.7]:2222"}} {
		err := publicCheck(t, `"remote_access_public":true,"remote_public_address":"`+pair[0]+`","remote_access":true,"remote_fleet_address":"`+pair[1]+`"`)
		if err == nil || !strings.Contains(err.Error(), "remote_public_address must differ from remote_fleet_address") {
			t.Errorf("%v: %v", pair, err)
		}
	}
}

func TestPublicAddressNotAString(t *testing.T) {
	for _, v := range []string{"true", "1", "null"} {
		_, err := Parse([]byte(remoteHead + `,"remote_public_address":` + v + `}`))
		if !errors.Is(err, ErrActivation) || !strings.Contains(err.Error(), "remote_public_address must be an ip:port string with a nonzero port, no zone and a specific address") {
			t.Errorf("%s: %v", v, err)
		}
	}
}

func TestPublicParses(t *testing.T) {
	s, err := Parse([]byte(remoteHead + `,"remote_access_public":true,"remote_public_address":"203.0.113.5:2222","remote_access":true,"remote_fleet_address":"100.64.0.7:2222"}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Check(okCheck, okCheck); err != nil {
		t.Fatal(err)
	}
	if !s.RemotePublic || s.RemotePublicAddress.String() != "203.0.113.5:2222" || !s.Any() || !strings.Contains(s.String(), "remote_access_public=true") {
		t.Fatalf("%+v %s", s, s)
	}
}

func TestDefaultsKeepRemoteOff(t *testing.T) {
	for _, raw := range []string{`{"version":"superbench.activation.v1"}`,
		`{"version":"superbench.activation.v1","remote_access":false}`} {
		s, err := Parse([]byte(raw))
		if err != nil || s.RemoteAccess || s.RemoteFleetAddress.IsValid() || s.Any() {
			t.Errorf("%s: %+v %v", raw, s, err)
		}
	}
	var zero Switches
	if zero.RemoteAccess || zero.RemoteFleetAddress.IsValid() {
		t.Fatal(zero)
	}
}
