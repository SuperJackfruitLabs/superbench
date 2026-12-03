package activation

import (
	"strings"
	"testing"
)

const keysOn = remoteHead + `,"remote_access":true,"remote_fleet_address":"100.64.0.7:2222","remote_keys":true}`

func TestRemoteKeysParses(t *testing.T) {
	s, err := Parse([]byte(keysOn))
	if err != nil || !s.RemoteKeys || !s.RemoteAccess || !s.Any() {
		t.Fatalf("%+v %v", s, err)
	}
	if err := s.Check(okCheck, okCheck); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(s.String(), " remote_watchers=false remote_keys=true remote_oidc=false remote_access_public=false remote_public_address=- web_relay=false web=false web_address=- web_tls_cert=- web_tls_key=- web_public_url=- web_acme=false web_acme_email=-") {
		t.Fatal(s.String())
	}
	alone, err := Parse([]byte(`{"version":"superbench.activation.v1","remote_keys":true}`))
	if err != nil || !alone.Any() {
		t.Fatalf("remote_keys alone is a path: %+v %v", alone, err)
	}
}

func TestRemoteKeysRequiresRemoteAccess(t *testing.T) {
	for _, raw := range []string{remoteHead + `,"remote_keys":true}`, `{"version":"superbench.activation.v1","remote_keys":true}`} {
		s, err := Parse([]byte(raw))
		if err != nil || !s.RemoteKeys {
			t.Fatalf("%s: %+v %v", raw, s, err)
		}
		if err := s.Check(okCheck, okCheck); err == nil || !strings.Contains(err.Error(), "remote_keys requires remote_access") {
			t.Errorf("%s: %v", raw, err)
		}
	}
	for _, value := range []string{`1`, `"true"`, `null`} {
		if _, err := Parse([]byte(`{"version":"superbench.activation.v1","remote_keys":` + value + `}`)); err == nil {
			t.Errorf("remote_keys %s accepted", value)
		}
	}
}

func TestDefaultsKeepKeysOff(t *testing.T) {
	for _, raw := range []string{`{"version":"superbench.activation.v1"}`, watchersOn, `{"version":"superbench.activation.v1","remote_keys":false}`} {
		s, err := Parse([]byte(raw))
		if err != nil || s.RemoteKeys || !strings.HasSuffix(s.String(), " remote_keys=false remote_oidc=false remote_access_public=false remote_public_address=- web_relay=false web=false web_address=- web_tls_cert=- web_tls_key=- web_public_url=- web_acme=false web_acme_email=-") {
			t.Errorf("%s: %+v %v", raw, s, err)
		}
	}
}
