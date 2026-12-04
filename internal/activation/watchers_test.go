package activation

import (
	"strings"
	"testing"
)

const watchersOn = remoteHead + `,"remote_access":true,"remote_fleet_address":"100.64.0.7:2222","remote_watchers":true}`

func TestRemoteWatchersParses(t *testing.T) {
	s, err := Parse([]byte(watchersOn))
	if err != nil {
		t.Fatal(err)
	}
	if !s.RemoteWatchers || !s.RemoteAccess || !s.Any() {
		t.Fatalf("%+v", s)
	}
	if err := s.Check(okCheck, okCheck); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(s.String(), " remote_fleet_address=100.64.0.7:2222 remote_watchers=true remote_keys=false remote_oidc=false remote_access_public=false remote_public_address=- web_relay=false web=false web_address=- web_tls_cert=- web_tls_key=- web_public_url=- web_acme=false web_acme_email=-") {
		t.Fatal(s.String())
	}
}

func TestRemoteWatchersRequiresRemoteAccess(t *testing.T) {
	for _, raw := range []string{remoteHead + `,"remote_watchers":true}`,
		`{"version":"superbench.activation.v1","remote_watchers":true}`} {
		s, err := Parse([]byte(raw))
		if err != nil || !s.RemoteWatchers {
			t.Fatal(s, err)
		}
		if err := s.Check(okCheck, okCheck); err == nil || !strings.Contains(err.Error(), "remote_watchers requires remote_access") {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

func TestDefaultsKeepWatchersOff(t *testing.T) {
	for _, raw := range []string{`{"version":"superbench.activation.v1"}`,
		remoteHead + `,"remote_access":true,"remote_fleet_address":"100.64.0.7:2222"}`,
		remoteHead + `,"remote_access":true,"remote_fleet_address":"100.64.0.7:2222","remote_watchers":false}`} {
		s, err := Parse([]byte(raw))
		if err != nil || s.RemoteWatchers || !strings.HasSuffix(s.String(), " remote_watchers=false remote_keys=false remote_oidc=false remote_access_public=false remote_public_address=- web_relay=false web=false web_address=- web_tls_cert=- web_tls_key=- web_public_url=- web_acme=false web_acme_email=-") {
			t.Errorf("%s: %+v %v", raw, s, err)
		}
	}
	for _, value := range []string{`1`, `"true"`, `null`} {
		if _, err := Parse([]byte(`{"version":"superbench.activation.v1","remote_watchers":` + value + `}`)); err == nil {
			t.Errorf("remote_watchers %s accepted", value)
		}
	}
}
