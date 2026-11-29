//go:build linux

package payloadsession

import (
	"slices"
	"strings"
	"testing"
)

func TestWatcherEnvironment(t *testing.T) {
	home := "/data/benches/example/.superbench-runtime/.root"
	env := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + home + "/home", "TMPDIR=" + home + "/tmp", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "LANG=C.UTF-8", "TERM=xterm"}
	original := slices.Clone(env)
	// Write: byte-identical, and the input is never modified.
	if got := WatcherEnvironment(env, false); !slices.Equal(got, original) || !slices.Equal(env, original) {
		t.Fatalf("write environment changed: %v", got)
	}
	read := WatcherEnvironment(env, true)
	if !slices.Equal(env, original) {
		t.Fatalf("read modified its input: %v", env)
	}
	count := map[string]int{}
	values := map[string]string{}
	for _, item := range read {
		key, value, _ := strings.Cut(item, "=")
		count[key]++
		values[key] = value
	}
	for key, want := range map[string]string{"HOME": "/tmp", "TMPDIR": "/tmp", "GIT_OPTIONAL_LOCKS": "0"} {
		if count[key] != 1 || values[key] != want {
			t.Fatalf("read %s appears %d times as %q: %v", key, count[key], values[key], read)
		}
	}
	// Nothing else is added or removed.
	var rest, wantRest []string
	for _, item := range read {
		if !strings.HasPrefix(item, "HOME=") && !strings.HasPrefix(item, "TMPDIR=") && !strings.HasPrefix(item, "GIT_OPTIONAL_LOCKS=") {
			rest = append(rest, item)
		}
	}
	for _, item := range original {
		if !strings.HasPrefix(item, "HOME=") && !strings.HasPrefix(item, "TMPDIR=") {
			wantRest = append(wantRest, item)
		}
	}
	if !slices.Equal(rest, wantRest) || len(read) != len(original)+1 {
		t.Fatalf("read environment %v added or removed more than its three", read)
	}
	// Read is idempotent on a malformed input too: duplicates collapse to one.
	twice := WatcherEnvironment(append(slices.Clone(env), "HOME=/elsewhere", "GIT_OPTIONAL_LOCKS=1"), true)
	n := 0
	for _, item := range twice {
		if strings.HasPrefix(item, "HOME=") || strings.HasPrefix(item, "GIT_OPTIONAL_LOCKS=") {
			n++
		}
	}
	if n != 2 || !slices.Contains(twice, "GIT_OPTIONAL_LOCKS=0") || slices.Contains(twice, "HOME=/elsewhere") {
		t.Fatalf("read kept a stale entry: %v", twice)
	}
}
