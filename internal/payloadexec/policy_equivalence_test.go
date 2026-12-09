package payloadexec

import (
	"bytes"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadpolicy"
)

func TestExtractedPolicyCompatibilityEntryPoints(t *testing.T) {
	// Assignment requires a true alias rather than a second lookalike policy type.
	var p Policy = payloadpolicy.Policy{DaemonUID: 1001, DaemonGID: 1003, PayloadUID: 1002, PayloadGID: 1004, DataRoot: "/data/<é>", StateRoot: "/state", CgroupRoot: "/cgroup"}
	raw, err := p.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(`/data/\u003cé\u003e`)) {
		t.Fatalf("JSON escaping changed: %q", raw)
	}
	for _, input := range [][]byte{raw, append([]byte("\n"), raw...), []byte(`null`), []byte(`{"DaemonUID":0}`), []byte{0xff}} {
		compatible, oldErr := ParsePolicy(input)
		extracted, newErr := payloadpolicy.ParsePolicy(input)
		if compatible != extracted || oldErr != newErr {
			t.Fatalf("entry points differ: %#v %v / %#v %v", compatible, oldErr, extracted, newErr)
		}
	}
	if ErrPolicy != payloadpolicy.ErrPolicy || MaxPolicy != payloadpolicy.MaxPolicy || FixedPolicy != payloadpolicy.FixedPolicy || LayoutVersion != payloadpolicy.LayoutVersion {
		t.Fatal("compatibility identity changed")
	}
	for _, path := range []string{"/data", "/", "relative", "/data/", "/data\x00", "/data\xff"} {
		if directory(path) != payloadpolicy.Directory(path) {
			t.Fatalf("directory compatibility changed: %q", path)
		}
	}
}
