package payloadwire

import (
	"bytes"
	"encoding/json"
	"testing"
)

// FuzzParseSessionRequest is the frame-decoding target (F26): anything
// accepted is valid, canonical, stable and carries Access write or read.
func FuzzParseSessionRequest(f *testing.F) {
	for _, access := range []string{"write", "read"} {
		for _, mode := range []string{"shell", "exec", "sftp"} {
			r := validSession()
			r.Mode, r.Access = mode, access
			if mode == "exec" {
				r.Command = "echo hi"
			}
			raw, err := r.Bytes()
			if err != nil {
				f.Fatal(err)
			}
			f.Add(raw)
		}
	}
	payload, err := Request{Version: Version, Key: "example", LayoutID: validSession().LayoutID, PolicyDigest: validSession().PolicyDigest, Kind: "payload", Root: true, Scope: validSession().Scope, Arguments: []string{"bash"}}.Bytes()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(payload)
	f.Add([]byte(`{"Version":"superbench.payload-session.v1"}`))
	v1 := validSession()
	v1.Version = "superbench.payload-session.v1"
	if raw, err := json.Marshal(v1); err == nil {
		f.Add(bytes.Replace(raw, []byte(`,"Access":"write"`), nil, 1))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		r, err := ParseSessionRequest(raw)
		if err != nil {
			return
		}
		if r.Validate() != nil || r.Version != SessionVersion || r.Access != "write" && r.Access != "read" {
			t.Fatalf("parsed an invalid request: %#v", r)
		}
		canonical, err := r.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		if again, err := ParseSessionRequest(canonical); err != nil || again != r {
			t.Fatalf("unstable: %v", err)
		}
		var compact bytes.Buffer
		if json.Compact(&compact, raw) != nil || !bytes.Equal(compact.Bytes(), canonical) {
			t.Fatalf("non-canonical bytes accepted: %q", raw)
		}
		if _, err := ParseRequest(raw); err == nil {
			t.Fatal("a session request parsed as a payload request")
		}
	})
}
