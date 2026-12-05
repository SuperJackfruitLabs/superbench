package remoteproto

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const testToken = "0123456789abcdef0123456789abcdef"

func credentialJSON(fields map[string]string) []byte {
	raw, _ := json.Marshal(fields)
	return raw
}

func validFields() map[string]string {
	return map[string]string{"version": Version, "operation": "writer_certificate", "key": "card", "lease_token": testToken, "public_key": "ssh-ed25519 AAAA comment"}
}

func TestParseCredentialRequestStrict(t *testing.T) {
	r, err := ParseCredentialRequest(credentialJSON(validFields()))
	if err != nil || r != (CredentialRequest{Version: Version, Operation: "writer_certificate", Key: "card", LeaseToken: testToken, PublicKey: "ssh-ed25519 AAAA comment"}) {
		t.Fatal("valid request refused", r, err)
	}
	if strings.Contains(r.String(), testToken) {
		t.Fatal("String shows the lease token")
	}
	refused := map[string][]byte{
		"duplicate":   []byte(`{"version":"` + Version + `","operation":"writer_certificate","key":"card","key":"card","lease_token":"` + testToken + `","public_key":"k"}`),
		"trailing":    append(credentialJSON(validFields()), []byte(` {}`)...),
		"array":       []byte(`[]`),
		"nested":      []byte(`{"version":"` + Version + `","operation":"writer_certificate","key":{},"lease_token":"` + testToken + `","public_key":"k"}`),
		"number":      []byte(`{"version":"` + Version + `","operation":"writer_certificate","key":1,"lease_token":"` + testToken + `","public_key":"k"}`),
		"oversized":   []byte(`{"version":"` + Version + `","operation":"writer_certificate","key":"card","lease_token":"` + testToken + `","public_key":"` + strings.Repeat("a", 17<<10) + `"}`),
		"not-json":    []byte(`{`),
		"empty":       nil,
		"null-values": []byte(`{"version":null,"operation":"writer_certificate","key":"card","lease_token":"` + testToken + `","public_key":"k"}`),
	}
	for name, change := range map[string]func(map[string]string){
		"unknown-field":  func(f map[string]string) { f["holder"] = "worker" },
		"wrong-version":  func(f map[string]string) { f["version"] = "superbench.v2" },
		"wrong-op":       func(f map[string]string) { f["operation"] = "remote_status" },
		"missing-key":    func(f map[string]string) { delete(f, "key") },
		"missing-token":  func(f map[string]string) { delete(f, "lease_token") },
		"missing-public": func(f map[string]string) { delete(f, "public_key") },
		"bad-key":        func(f map[string]string) { f["key"] = "-card" },
		"long-token":     func(f map[string]string) { f["lease_token"] = testToken + "01234567" },
		"upper-token":    func(f map[string]string) { f["lease_token"] = strings.ToUpper(testToken) },
		"empty-public":   func(f map[string]string) { f["public_key"] = "" },
		"multiline":      func(f map[string]string) { f["public_key"] = "ssh-ed25519 AAAA\nssh-ed25519 BBBB" },
	} {
		f := validFields()
		change(f)
		refused[name] = credentialJSON(f)
	}
	for name, raw := range refused {
		if r, err := ParseCredentialRequest(raw); !errors.Is(err, ErrInvalid) || r != (CredentialRequest{}) {
			t.Errorf("%s: accepted %v %v", name, r, err)
		}
	}
}

func TestParseStatusRequest(t *testing.T) {
	for raw, want := range map[string]StatusRequest{
		`{"version":"` + Version + `","operation":"remote_status"}`:              {Version: Version, Operation: "remote_status"},
		`{"version":"` + Version + `","operation":"remote_status","key":"card"}`: {Version: Version, Operation: "remote_status", Key: "card"},
	} {
		if got, err := ParseStatusRequest([]byte(raw)); err != nil || got != want {
			t.Errorf("%s: %v %v", raw, got, err)
		}
	}
	for _, raw := range []string{
		`{"version":"` + Version + `","operation":"remote_status","key":""}`,
		`{"version":"` + Version + `","operation":"writer_certificate"}`,
		`{"version":"` + Version + `","operation":"remote_status","lease_token":"` + testToken + `"}`,
		`{"operation":"remote_status"}`,
	} {
		if _, err := ParseStatusRequest([]byte(raw)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: accepted", raw)
		}
	}
}

func TestParseResponse(t *testing.T) {
	ok := []byte(`{"version":"` + Version + `","operation":"remote_status","ok":true,"result":{"address":"a"}}`)
	if result, err := ParseResponse(ok, 200, "remote_status"); err != nil || string(result) != `{"address":"a"}` {
		t.Fatal("ok response refused", string(result), err)
	}
	failed := []byte(`{"version":"` + Version + `","operation":"writer_certificate","ok":false,"error":{"code":"conflict","message":"lease is not usable for remote work"}}`)
	_, err := ParseResponse(failed, 409, "writer_certificate")
	var api *APIError
	if !errors.As(err, &api) || api.Code != "conflict" {
		t.Fatal("error response not returned as APIError", err)
	}
	for name, c := range map[string]struct {
		raw    []byte
		status int
		op     string
	}{
		"status-mismatch": {ok, 503, "remote_status"},
		"op-mismatch":     {ok, 200, "writer_certificate"},
		"error-on-200":    {failed, 200, "writer_certificate"},
		"unknown-field":   {[]byte(`{"version":"` + Version + `","operation":"remote_status","ok":true,"result":{},"extra":1}`), 200, "remote_status"},
		"no-result":       {[]byte(`{"version":"` + Version + `","operation":"remote_status","ok":true}`), 200, "remote_status"},
		"empty-code":      {[]byte(`{"version":"` + Version + `","operation":"remote_status","ok":false,"error":{"code":"","message":"m"}}`), 503, "remote_status"},
	} {
		if _, err := ParseResponse(c.raw, c.status, c.op); err == nil || errors.As(err, &api) {
			t.Errorf("%s: accepted as a valid reply: %v", name, err)
		}
	}
}

func TestCredentialWireNamesWorkingDirectory(t *testing.T) {
	raw, err := json.Marshal(Credential{WorkingDirectory: "/data/benches/card"})
	if err != nil || !strings.Contains(string(raw), `"working_directory":"/data/benches/card"`) {
		t.Fatalf("%s %v", raw, err)
	}
	var back Credential
	if err := Decode(raw, &back); err != nil || back.WorkingDirectory != "/data/benches/card" {
		t.Fatalf("%+v %v", back, err)
	}
}

func TestStatusWireNames(t *testing.T) {
	raw, err := json.Marshal(Status{Features: []string{"labels"}, Workspace: &WorkspaceLabels{Key: "card", BenchID: "b", Labels: map[string]string{}, LabelsBy: 7}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"features":["labels"]`, `"workspace":{"key":"card","bench_id":"b","labels":{},"labels_by":7}`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("%s missing from %s", want, raw)
		}
	}
	if raw, _ := json.Marshal(Status{}); strings.Contains(string(raw), "workspace") {
		t.Error("workspace emitted without a key")
	}
}

const testGrant = "fedcba9876543210fedcba9876543210"

func grantJSON(fields map[string]string) []byte { return credentialJSON(fields) }

func TestParseGrantRequestStrict(t *testing.T) {
	head := func(op string, kv ...string) map[string]string {
		f := map[string]string{"version": Version, "operation": op}
		for i := 0; i+1 < len(kv); i += 2 {
			f[kv[i]] = kv[i+1]
		}
		return f
	}
	accepted := map[string]struct {
		fields map[string]string
		want   GrantRequest
	}{
		"add-scope":   {head("grant_add", "principal", "alice@example.com", "scope", "label:board=a"), GrantRequest{Version: Version, Operation: "grant_add", Principal: "alice@example.com", Scope: "label:board=a"}},
		"add-key":     {head("grant_add", "principal", "agentpod:usr_1", "key", "card", "expires_at", "2026-11-29T20:00:00Z"), GrantRequest{Version: Version, Operation: "grant_add", Principal: "agentpod:usr_1", Key: "card", ExpiresAt: "2026-11-29T20:00:00Z"}},
		"add-host":    {head("grant_add", "principal", "accounts:prn_1", "scope", "host"), GrantRequest{Version: Version, Operation: "grant_add", Principal: "accounts:prn_1", Scope: "host"}},
		"remove":      {head("grant_remove", "grant_id", testGrant), GrantRequest{Version: Version, Operation: "grant_remove", GrantID: testGrant}},
		"list":        {head("grant_list"), GrantRequest{Version: Version, Operation: "grant_list"}},
		"list-filter": {head("grant_list", "principal", "alice@example.com", "key", "card"), GrantRequest{Version: Version, Operation: "grant_list", Principal: "alice@example.com", Key: "card"}},
	}
	for name, c := range accepted {
		got, err := ParseGrantRequest(grantJSON(c.fields))
		if err != nil || got != c.want {
			t.Errorf("%s: %+v %v", name, got, err)
		}
		again, _ := json.Marshal(got)
		if back, err := ParseGrantRequest(again); err != nil || back != got {
			t.Errorf("%s: does not round-trip: %s", name, again)
		}
	}
	refused := map[string][]byte{
		"duplicate": []byte(`{"version":"` + Version + `","operation":"grant_add","principal":"a","principal":"b","key":"card"}`),
		"number":    []byte(`{"version":"` + Version + `","operation":"grant_list","key":1}`),
		"trailing":  append(grantJSON(head("grant_list")), []byte(` {}`)...),
		"empty":     nil,
	}
	for name, f := range map[string]map[string]string{
		"both-scope-and-key": head("grant_add", "principal", "a", "scope", "label:board=a", "key", "card"),
		"neither":            head("grant_add", "principal", "a"),
		"no-principal":       head("grant_add", "key", "card"),
		"bad-principal":      head("grant_add", "principal", "a b", "key", "card"),
		"write-mode":         head("grant_add", "principal", "a", "key", "card", "mode", "write"),
		"read-mode":          head("grant_add", "principal", "a", "key", "card", "mode", "read"),
		"unknown-field":      head("grant_add", "principal", "a", "key", "card", "holder", "x"),
		"bad-key":            head("grant_add", "principal", "a", "key", "-card"),
		"bad-scope":          head("grant_add", "principal", "a", "scope", "card"),
		"host-suffix":        head("grant_add", "principal", "a", "scope", "host:x"),
		"host-upper":         head("grant_add", "principal", "a", "scope", "HOST"),
		"host-space":         head("grant_add", "principal", "a", "scope", "host "),
		"not-utc":            head("grant_add", "principal", "a", "key", "card", "expires_at", "2026-11-29T20:00:00+01:00"),
		"fraction":           head("grant_add", "principal", "a", "key", "card", "expires_at", "2026-11-29T20:00:00.5Z"),
		"not-rfc3339":        head("grant_add", "principal", "a", "key", "card", "expires_at", "2026-11-29 20:00:00"),
		"empty-expiry":       head("grant_add", "principal", "a", "key", "card", "expires_at", ""),
		"remove-no-id":       head("grant_remove"),
		"remove-bad-id":      head("grant_remove", "grant_id", strings.ToUpper(testGrant)),
		"remove-extra":       head("grant_remove", "grant_id", testGrant, "principal", "a"),
		"list-scope":         head("grant_list", "scope", "label:board=a"),
		"list-expiry":        head("grant_list", "expires_at", "2026-11-29T20:00:00Z"),
		"list-empty-key":     head("grant_list", "key", ""),
		"list-grant-id":      head("grant_list", "grant_id", testGrant),
		"wrong-version":      {"version": "superbench.v2", "operation": "grant_list"},
		"wrong-op":           head("writer_certificate"),
	} {
		refused[name] = grantJSON(f)
	}
	for name, raw := range refused {
		if r, err := ParseGrantRequest(raw); !errors.Is(err, ErrInvalid) || r != (GrantRequest{}) {
			t.Errorf("%s: accepted %+v %v", name, r, err)
		}
	}
}

func watchFields() map[string]string {
	return map[string]string{"version": Version, "operation": "watcher_certificate", "key": "card", "principal": "alice@example.com", "public_key": "ssh-ed25519 AAAA comment"}
}

func TestParseWatchRequestStrict(t *testing.T) {
	r, err := ParseWatchRequest(grantJSON(watchFields()))
	if err != nil || r != (WatchRequest{Version: Version, Operation: "watcher_certificate", Key: "card", Principal: "alice@example.com", PublicKey: "ssh-ed25519 AAAA comment"}) {
		t.Fatal("valid request refused", r, err)
	}
	refused := map[string][]byte{
		"duplicate": []byte(`{"version":"` + Version + `","operation":"watcher_certificate","key":"card","key":"x","principal":"a","public_key":"k"}`),
		"array":     []byte(`[]`),
	}
	for name, change := range map[string]func(map[string]string){
		"unknown-field":     func(f map[string]string) { f["mode"] = "read" },
		"lease-token":       func(f map[string]string) { f["lease_token"] = testToken },
		"wrong-op":          func(f map[string]string) { f["operation"] = "writer_certificate" },
		"wrong-version":     func(f map[string]string) { f["version"] = "superbench.v2" },
		"missing-key":       func(f map[string]string) { delete(f, "key") },
		"missing-principal": func(f map[string]string) { delete(f, "principal") },
		"missing-public":    func(f map[string]string) { delete(f, "public_key") },
		"bad-principal":     func(f map[string]string) { f["principal"] = " a" },
		"bad-key":           func(f map[string]string) { f["key"] = "-card" },
		"multiline":         func(f map[string]string) { f["public_key"] = "ssh-ed25519 AAAA\nssh-ed25519 BBBB" },
	} {
		f := watchFields()
		change(f)
		refused[name] = grantJSON(f)
	}
	for name, raw := range refused {
		if r, err := ParseWatchRequest(raw); !errors.Is(err, ErrInvalid) || r != (WatchRequest{}) {
			t.Errorf("%s: accepted %v %v", name, r, err)
		}
	}
}

func TestGrantAndWatchWireNames(t *testing.T) {
	raw, _ := json.Marshal(GrantList{Grants: []Grant{{GrantID: testGrant, Mode: "read"}}})
	want := `{"grants":[{"grant_id":"` + testGrant + `","principal":"","scope":"","mode":"read","created_by":"","created_at":"","expires_at":"","removed_at":""}]}`
	if string(raw) != want {
		t.Errorf("grant list %s", raw)
	}
	raw, _ = json.Marshal(WatchCredential{})
	want = `{"certificate":"","user":"","address":"","host_key":"","host_key_fingerprint":"","grant_id":"","principal":"","valid_before":"","working_directory":"","grant_expires_at":""}`
	if string(raw) != want {
		t.Errorf("watch credential %s", raw)
	}
}

func TestParsePolicyRequestStrict(t *testing.T) {
	for _, op := range []string{"policy_show", "policy_reload"} {
		raw := `{"version":"` + Version + `","operation":"` + op + `"}`
		if r, err := ParsePolicyRequest([]byte(raw)); err != nil || r != (PolicyRequest{Version: Version, Operation: op}) {
			t.Errorf("%s: %v %v", raw, r, err)
		}
	}
	for _, raw := range []string{
		`{"version":"` + Version + `","operation":"policy_show","key":"card"}`,
		`{"version":"` + Version + `","operation":"remote_status"}`,
		`{"version":"` + Version + `","operation":"policy_show","operation":"policy_reload"}`,
		`{"version":"` + Version + `"}`,
		`{"version":"v0","operation":"policy_show"}`,
		`{"version":"` + Version + `","operation":"policy_show"} {}`,
	} {
		if r, err := ParsePolicyRequest([]byte(raw)); !errors.Is(err, ErrInvalid) || r != (PolicyRequest{}) {
			t.Errorf("%s: accepted %v %v", raw, r, err)
		}
	}
}

func TestPolicyWireNames(t *testing.T) {
	raw, _ := json.Marshal(PolicySummary{Coordinators: []PolicyCoordinator{{Name: "suite", UID: 990, Ceiling: []string{"board=*"}, MaxGrantHours: 24}},
		Keys:   []PolicyKey{{Name: "alice", Principal: "alice", Fingerprint: "SHA256:a", Grants: []PolicyKeyGrant{{GrantID: testGrant, Mode: "read", Scope: "label:board=a"}}}},
		Relays: []PolicyRelay{{Name: "front", Fingerprint: "SHA256:r"}}})
	want := `{"keys_enabled":false,"watchers_enabled":false,"oidc_enabled":false,"coordinators":[{"name":"suite","uid":990,"ceiling":["board=*"],"max_grant_hours":24}],"keys":[{"name":"alice","principal":"alice","fingerprint":"SHA256:a","grants":[{"grant_id":"` + testGrant + `","mode":"read","scope":"label:board=a"}]}],"relays":[{"name":"front","fingerprint":"SHA256:r"}],"issuers":null}`
	if string(raw) != want {
		t.Errorf("policy summary %s", raw)
	}
	raw, _ = json.Marshal(RelayConnection{Relay: "front", Fingerprint: "SHA256:r", Source: "192.0.2.7", StartedAt: "2026-12-03T09:00:00Z", Channels: 3})
	if want = `{"relay":"front","fingerprint":"SHA256:r","source":"192.0.2.7","started_at":"2026-12-03T09:00:00Z","channels":3}`; string(raw) != want {
		t.Errorf("relay connection %s", raw)
	}
	raw, _ = json.Marshal(IssuerSummary{Name: "acme", Issuer: "https://id.example", Audience: "https://h.example", JWKS: "inline (1 keys)", MaxTokenSeconds: 900,
		Rules: []RuleSummary{{ID: "0123456789abcdef", Match: map[string]string{"sub": "alice"}, Grants: []PolicyRuleGrant{{Mode: "read", Scope: "label:board=a"}}}}, Status: IssuerStatus{Keys: 1}})
	want = `{"name":"acme","issuer":"https://id.example","audience":"https://h.example","jwks":"inline (1 keys)","max_token_seconds":900,"rules":[{"id":"0123456789abcdef","match":{"sub":"alice"},"grants":[{"mode":"read","scope":"label:board=a"}]}],"status":{"last_fetched":"","keys":1,"last_error":""}}`
	if string(raw) != want {
		t.Errorf("issuer summary %s", raw)
	}
}

func TestParseDoorCommand(t *testing.T) {
	for raw, want := range map[string]DoorCommand{"read cp_ab12": {Mode: "read", Key: "cp_ab12"}, "write k-1": {Mode: "write", Key: "k-1"}} {
		if got, err := ParseDoorCommand(raw); err != nil || got != want {
			t.Errorf("%q: %v %v", raw, got, err)
		}
	}
	for _, raw := range []string{"", "read", "read ", "read  k", "read k ", "read k\n", "Read k", "delete k", "read k extra", "read " + strings.Repeat("k", MaxDoorCommand), "read k\x00", "read a/b", " read k", "read\tk"} {
		if got, err := ParseDoorCommand(raw); !errors.Is(err, ErrInvalid) || got != (DoorCommand{}) {
			t.Errorf("%q: accepted %v %v", raw, got, err)
		}
	}
	if DoorUser != "credential" || MaxDoorCommand != 512 || OperationKeyCredential != "key_credential" || OperationOIDCCredential != "oidc_credential" || MaxDoorToken != 8192 {
		t.Error("door constants")
	}
}

func TestParseDoorCommandOIDC(t *testing.T) {
	for raw, want := range map[string]DoorCommand{"oidc read k": {OIDC: true, Mode: "read", Key: "k"}, "oidc write cp_ab12": {OIDC: true, Mode: "write", Key: "cp_ab12"}} {
		if got, err := ParseDoorCommand(raw); err != nil || got != want {
			t.Errorf("%q: %v %v", raw, got, err)
		}
	}
	for _, raw := range []string{"oidc", "oidc ", "oidc read", "oidc  read k", "OIDC read k", "oidc delete k", "oidc read k x", "oidc read k ", " oidc read k", "oidc\tread k", "oidc oidc read k", "read oidc k x", "oidc read " + strings.Repeat("k", MaxDoorCommand)} {
		if got, err := ParseDoorCommand(raw); !errors.Is(err, ErrInvalid) || got != (DoorCommand{}) {
			t.Errorf("%q: accepted %v %v", raw, got, err)
		}
	}
}

func TestKeyCredentialWireNames(t *testing.T) {
	var c KeyCredential
	c.Certificate, c.User, c.Address, c.HostKey, c.HostKeyFingerprint = "c", "u", "a", "h", "f"
	c.Mode, c.Principal, c.GrantID, c.ValidBefore, c.WorkingDirectory = "read", "p", "g", "v", "w"
	raw, _ := json.Marshal(c)
	want := `{"certificate":"c","user":"u","address":"a","host_key":"h","host_key_fingerprint":"f","mode":"read","principal":"p","grant_id":"g","valid_before":"v","working_directory":"w","grant_expires_at":""}`
	if string(raw) != want {
		t.Errorf("key credential %s", raw)
	}
}

func TestParseKeyCredentialReply(t *testing.T) {
	want := KeyCredential{Certificate: "c", User: "u", Address: "a", HostKey: "h", HostKeyFingerprint: "f", Mode: "read", Principal: "p", GrantID: "g", ValidBefore: "2026-11-30T00:00:00Z", WorkingDirectory: "w"}
	result, _ := json.Marshal(want)
	env := func(op, body string) []byte {
		return []byte(`{"version":"` + Version + `","operation":"` + op + `",` + body + `}`)
	}
	ok := env(OperationKeyCredential, `"ok":true,"result":`+string(result))
	if got, err := ParseKeyCredentialReply(ok); err != nil || got != want {
		t.Fatal("ok reply", got, err)
	}
	var api *APIError
	refused := env(OperationKeyCredential, `"ok":false,"error":{"code":"not_holder","message":"the lease is not held"}`)
	if _, err := ParseKeyCredentialReply(refused); !errors.As(err, &api) || api.Code != "not_holder" {
		t.Fatal("refusal not an APIError", err)
	}
	for name, raw := range map[string][]byte{
		"unknown-envelope-field":  env(OperationKeyCredential, `"ok":true,"result":`+string(result)+`,"x":1`),
		"unknown-result-field":    env(OperationKeyCredential, `"ok":true,"result":{"certificate":"c","x":1}`),
		"wrong-operation":         env(OperationWatcher, `"ok":true,"result":`+string(result)),
		"wrong-operation-refusal": env(OperationWatcher, `"ok":false,"error":{"code":"c","message":"m"}`),
		"empty":                   nil,
	} {
		if _, err := ParseKeyCredentialReply(raw); err == nil || errors.As(err, &api) {
			t.Errorf("%s: accepted: %v", name, err)
		}
	}
}
