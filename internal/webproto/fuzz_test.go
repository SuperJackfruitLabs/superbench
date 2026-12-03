package webproto

import (
	"encoding/json"
	"strings"
	"testing"
)

var (
	snap  = strings.Repeat("a", 64)
	bench = strings.Repeat("1", 32)
	code  = strings.Repeat("A", 42) + "w"
)

func FuzzParseObservation(f *testing.F) {
	for _, s := range []string{
		`{"version":"superbench.observation.v1","operation":"inventory"}`,
		`{"version":"superbench.observation.v1","operation":"inventory","snapshot":"` + snap + `","cursor":"c","limit":100}`,
		`{"version":"superbench.observation.v1","operation":"tree","snapshot":"` + snap + `","key":"k","bench_id":"` + bench + `","member":"a","path":""}`,
		`{"version":"superbench.observation.v1","operation":"file","snapshot":"` + snap + `","key":"k","bench_id":"` + bench + `","path":"a/.GIT/b","offset":0,"length":65536}`,
		`{"version":"superbench.observation.v1","operation":"diff","snapshot":"` + snap + `","key":"k","bench_id":"` + bench + `","compare":"worktree_base","base_checkpoint":"` + snap + `"}`,
		`{"version":"superbench.observation.v1","operation":"log","snapshot":"` + snap + `","key":"k","bench_id":"` + bench + `","run_id":"` + bench + `","offset":9007199254740992,"length":1}`,
		`{"version":"superbench.observation.v1","operation":"timeline","key":"k","bench_id":"` + bench + `","limit":1.0}`,
		`{"version":"superbench.observation.v1","operation":"checkpoints","snapshot":"` + snap + `","key":"k","bench_id":"` + bench + `"}`,
		`{"version":"superbench.observation.v1","operation":"host","operation":"now"}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		o, err := ParseObservation(raw)
		if err != nil {
			return
		}
		if _, ok := requestFields[o.Operation]; !ok || len(raw) > MaxBody {
			t.Fatal("accepted", o.Operation)
		}
		if o.Path != "" && !CanonicalPath(o.Path, false) || o.Operation == OpDiff && (o.Compare == CompareWorktreeBase) == (o.BaseCheckpoint != "") {
			t.Fatal("path or compare rule broken", o)
		}
		again, err := json.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		if back, err := ParseObservation(again); err != nil || back != o {
			t.Fatal("accepted request does not round-trip", o, back, err)
		}
	})
}

func FuzzParseSessionRequest(f *testing.F) {
	for _, s := range []string{
		`{"version":"superbench.web-session.v1","oidc":{"issuer":"accounts","id_token":"a.b.c","nonce":"n0nce_n0nce_n0nce"}}`,
		`{"version":"superbench.web-session.v1","key_login":{"code":"` + code + `"}}`,
		`{"version":"superbench.web-session.v1","key_login":{"code":"` + code + `"},"oidc":{}}`,
		`{"version":"superbench.web-session.v1","key_login":{"code":"` + code + `","code":"` + code + `"}}`,
		`{"version":"superbench.web-session.v1","Key_Login":{"code":"` + code + `"}}`,
		`{"version":"superbench.web-session.v1"}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		r, err := ParseSessionRequest(raw)
		if err != nil {
			return
		}
		if (r.OIDC == nil) == (r.KeyLogin == nil) {
			t.Fatal("not exactly one way to sign in", r)
		}
		m := map[string]any{"version": SessionVersion}
		if r.OIDC != nil {
			m["oidc"] = map[string]string{"issuer": r.OIDC.Issuer, "id_token": r.OIDC.IDToken, "nonce": r.OIDC.Nonce}
		} else {
			m["key_login"] = r.KeyLogin
		}
		again, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		back, err := ParseSessionRequest(again)
		if err != nil || (r.OIDC == nil) != (back.OIDC == nil) || r.OIDC != nil && *r.OIDC != *back.OIDC || r.KeyLogin != nil && *r.KeyLogin != *back.KeyLogin {
			t.Fatal("accepted request does not round-trip", r, back, err)
		}
	})
}

func FuzzParseReply(f *testing.F) {
	f.Add([]byte(`{"version":"superbench.observation.v1","operation":"host","ok":true,"snapshot":"` + snap + `","observed_at":"2026-11-16T01:00:00Z","expires_at":"2026-11-16T01:05:00Z","result":{"host":{"id":"h","label":"H"},"disk":{"used":{"status":"unavailable"},"available":{"status":"available","bytes":1},"total":{"status":"unavailable"}},"benches":1,"benches_held":1}}`))
	f.Add([]byte(`{"version":"superbench.observation.v1","operation":"host","ok":false,"error":{"code":"not_found","message":"Observation unavailable"}}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		got, err := ParseReply(raw, 200, Observation{Operation: OpHost})
		if err != nil {
			return
		}
		again, err := Encode(got)
		if err != nil {
			t.Fatal("accepted reply does not encode", err)
		}
		if _, err := ParseReply(again, 200, Observation{Operation: OpHost}); err != nil {
			t.Fatal("accepted reply does not re-parse", err, string(again))
		}
	})
}
