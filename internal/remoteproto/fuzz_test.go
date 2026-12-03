package remoteproto

import (
	"encoding/json"
	"testing"
)

func FuzzParseCredentialRequest(f *testing.F) {
	f.Add(credentialJSON(validFields()))
	f.Add([]byte(`{"version":"` + Version + `","operation":"writer_certificate","key":"card","key":"x","lease_token":"` + testToken + `","public_key":"k"}`))
	f.Add([]byte(`{"version":"` + Version + `","operation":"writer_certificate","key":"card","lease_token":"` + testToken + `","public_key":"\ud800"}`))
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		r, err := ParseCredentialRequest(raw)
		if err != nil {
			return
		}
		again, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(again, &fields); err != nil || len(fields) != 5 {
			t.Fatal("accepted request does not re-marshal to its field set", string(again))
		}
		for _, name := range []string{"version", "operation", "key", "lease_token", "public_key"} {
			if _, ok := fields[name].(string); !ok {
				t.Fatal("missing field", name)
			}
		}
		if back, err := ParseCredentialRequest(again); err != nil || back != r {
			t.Fatal("accepted request does not round-trip", r, back, err)
		}
	})
}

func FuzzParseGrantRequest(f *testing.F) {
	f.Add(grantJSON(map[string]string{"version": Version, "operation": "grant_add", "principal": "a", "key": "card", "expires_at": "2026-11-29T20:00:00Z"}))
	f.Add(grantJSON(map[string]string{"version": Version, "operation": "grant_remove", "grant_id": testGrant}))
	f.Add(grantJSON(map[string]string{"version": Version, "operation": "grant_list", "principal": "a"}))
	f.Add([]byte(`{"version":"` + Version + `","operation":"grant_add","principal":"a","scope":"label:a=b","expires_at":"2026-11-29T20:00:00.5Z"}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		r, err := ParseGrantRequest(raw)
		if err != nil {
			return
		}
		if r.Operation == OperationGrantAdd && (r.Scope == "") == (r.Key == "") || r.Operation != OperationGrantAdd && (r.Scope != "" || r.ExpiresAt != "") {
			t.Fatal("scope and expiry rules broken", r)
		}
		again, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if back, err := ParseGrantRequest(again); err != nil || back != r {
			t.Fatal("accepted request does not round-trip", r, back, err)
		}
	})
}

func FuzzParseWatchRequest(f *testing.F) {
	f.Add(grantJSON(watchFields()))
	f.Add([]byte(`{"version":"` + Version + `","operation":"watcher_certificate","key":"card","principal":"a","principal":"b","public_key":"k"}`))
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		r, err := ParseWatchRequest(raw)
		if err != nil {
			return
		}
		again, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(again, &fields); err != nil || len(fields) != 5 {
			t.Fatal("accepted request does not re-marshal to its field set", string(again))
		}
		if back, err := ParseWatchRequest(again); err != nil || back != r {
			t.Fatal("accepted request does not round-trip", r, back, err)
		}
	})
}

func FuzzParsePolicyRequest(f *testing.F) {
	f.Add([]byte(`{"version":"` + Version + `","operation":"policy_show"}`))
	f.Add([]byte(`{"version":"` + Version + `","operation":"policy_reload","operation":"policy_show"}`))
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		r, err := ParsePolicyRequest(raw)
		if err != nil {
			return
		}
		if r.Operation != OperationPolicyShow && r.Operation != OperationPolicyReload {
			t.Fatal("other operation accepted", r)
		}
		again, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if back, err := ParsePolicyRequest(again); err != nil || back != r {
			t.Fatal("accepted request does not round-trip", r, back, err)
		}
	})
}

func FuzzParseDoorCommand(f *testing.F) {
	for _, s := range []string{"read cp_ab12", "write k-1", "read k ", "read  k", "write k\n", "read a/b", "oidc read k", "oidc  write k", "oidc oidc read k", "web-login", "web-login k"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		c, err := ParseDoorCommand(s)
		if err != nil {
			return
		}
		if c.WebLogin {
			if s != DoorWebLogin || c != (DoorCommand{WebLogin: true}) {
				t.Fatal("accepted web-login command is not exactly web-login", c, s)
			}
			return
		}
		prefix := ""
		if c.OIDC {
			prefix = "oidc "
		}
		if c.Mode != "read" && c.Mode != "write" || prefix+c.Mode+" "+c.Key != s {
			t.Fatal("accepted command does not re-format to itself", c, s)
		}
	})
}
