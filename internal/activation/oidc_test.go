package activation

import (
	"strings"
	"testing"
)

func TestRemoteOIDCSwitch(t *testing.T) {
	s, err := Parse([]byte(remoteHead + `,"remote_access":true,"remote_fleet_address":"100.64.0.7:2222","remote_oidc":true}`))
	if err != nil || !s.RemoteOIDC || !s.RemoteAccess || !s.Any() || s.Check(okCheck, okCheck) != nil {
		t.Fatalf("%+v %v", s, err)
	}
	if !strings.HasSuffix(s.String(), " remote_keys=false remote_oidc=true remote_access_public=false remote_public_address=- web_relay=false web=false web_address=- web_tls_cert=- web_tls_key=- web_public_url=- web_acme=false web_acme_email=-") {
		t.Fatal(s.String())
	}
	for _, raw := range []string{remoteHead + `,"remote_oidc":true}`, `{"version":"superbench.activation.v1","remote_oidc":true}`} {
		s, err := Parse([]byte(raw))
		if err != nil || !s.RemoteOIDC {
			t.Fatalf("%s: %+v %v", raw, s, err)
		}
		if err := s.Check(okCheck, okCheck); err == nil || !strings.Contains(err.Error(), "remote_oidc requires remote_access") {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	for _, value := range []string{`1`, `"true"`, `null`} {
		if _, err := Parse([]byte(`{"version":"superbench.activation.v1","remote_oidc":` + value + `}`)); err == nil {
			t.Errorf("remote_oidc %s accepted", value)
		}
	}
}
