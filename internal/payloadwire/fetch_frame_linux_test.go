//go:build linux

package payloadwire

import (
	"errors"
	"testing"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadstore"
)

func fetchFrame(t *testing.T) []byte {
	t.Helper()
	s := validSession()
	files, err := payloadstore.Files(payloadstore.Go, func(name string) ([]byte, bool, error) {
		return map[string][]byte{"go.mod": []byte("module example.com/m\n"), "go.sum": []byte("example.com/x v1.0.0 h1:AAAA=\n")}[name], true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := payloadstore.Request{Version: payloadstore.Version, PolicyDigest: s.PolicyDigest, Scope: payloadstore.Scope{ID: s.Scope.ID, HostID: s.Scope.HostID, BootID: s.Scope.BootID}, Manager: payloadstore.Go, Files: files}.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A fetch frame reaches only the helper's own dispatch, and only alone.
func TestFetchFrameIsItsOwnKind(t *testing.T) {
	raw := fetchFrame(t)
	v, err := ReadHelperInvocation(framed(t, raw), time.Second)
	if err != nil || v.Fetch == nil || v.Inspection != nil || v.Preparation != nil || v.Request.Kind != "" {
		t.Fatalf("helper invocation %+v %v", v, err)
	}
	if _, _, _, err := ReadAnyInvocation(framed(t, raw), time.Second); !errors.Is(err, ErrFrame) {
		t.Fatalf("the execution reader accepted a fetch frame: %v", err)
	}
	if _, err := ReadSessionFrame(framed(t, raw), time.Second); !errors.Is(err, ErrFrame) {
		t.Fatalf("the session reader accepted a fetch frame: %v", err)
	}
	if _, err := ReadHelperInvocation(framed(t, append(raw, 'x')), time.Second); !errors.Is(err, ErrFrame) {
		t.Fatalf("a fetch frame with trailing bytes was read: %v", err)
	}
}
