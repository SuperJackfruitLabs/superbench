package payloadwire

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/cachepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/gitpolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/payloadcache"
)

func payloadRequest() Request {
	return Request{Version: Version, PolicyDigest: strings.Repeat("d", 64), Kind: "payload", Key: "card", LayoutID: strings.Repeat("a", 32), Member: "api", Scope: Scope{ID: strings.Repeat("b", 32), HostID: strings.Repeat("c", 64), BootID: "12345678-1234-1234-1234-123456789abc"}, Arguments: []string{"sh", "-c", "printf '%s' \"$1\"", "sh", ""}}
}

// An old request's canonical encoding is unchanged; typed cache modes are an
// omitempty payload-only field whose own codec refuses anything else.
func TestRequestCarriesOnlyTypedPayloadCacheModes(t *testing.T) {
	raw, err := payloadRequest().Bytes()
	want := `{"Version":"superbench.payload.v1","Key":"card","LayoutID":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","Member":"api","PolicyDigest":"dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd","Kind":"payload","Root":false,"Scope":{"ID":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","HostID":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","BootID":"12345678-1234-1234-1234-123456789abc"},"Arguments":["sh","-c","printf '%s' \"$1\"","sh",""]}`
	if err != nil || string(raw) != want {
		t.Fatalf("old request encoding changed:\n%s\n%v", raw, err)
	}
	if _, err := ParseRequest(append([]byte(want[:len(want)-1]), []byte(`,"Caches":null}`)...)); !errors.Is(err, ErrRequest) {
		t.Fatalf("a null cache selection was accepted: %v", err)
	}
	no := false
	modes := payloadcache.FromSettings(cachepolicy.Settings{Pnpm: &no})
	r := payloadRequest()
	r.Caches = &modes
	if raw, err = r.Bytes(); err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseRequest(raw)
	if err != nil || parsed.Caches == nil || *parsed.Caches != modes {
		t.Fatalf("typed cache modes did not round-trip: %+v %v", parsed.Caches, err)
	}
	git := r
	git.Caches, git.Kind, git.Arguments = nil, "git", gitpolicy.Arguments("status")
	if _, err := git.Bytes(); err != nil {
		t.Fatalf("the Git request below is invalid for another reason: %v", err)
	}
	for _, change := range []func(*Request){
		func(r *Request) { r.Caches = &payloadcache.Modes{} },
		func(r *Request) { r.Kind, r.Arguments = "git", gitpolicy.Arguments("status") },
	} {
		candidate := r
		change(&candidate)
		if _, err := candidate.Bytes(); !errors.Is(err, ErrRequest) {
			t.Fatalf("invalid cache request accepted: %#v %v", candidate, err)
		}
	}
	for _, invalid := range [][]byte{
		bytes.Replace(raw, []byte(`"pnpm":false`), []byte(`"pnpm":false,"path":"/elsewhere"`), 1),
		bytes.Replace(raw, []byte(`"pnpm":false`), []byte(`"pnpm":"/elsewhere"`), 1),
		bytes.Replace(raw, []byte(`"pnpm":false,`), nil, 1),
		bytes.Replace(raw, []byte(`"Caches":`), []byte(`"caches":`), 1),
		bytes.Replace(raw, []byte(payloadcache.Version), []byte("superbench.payload-caches.v2"), 1),
	} {
		if _, err := ParseRequest(invalid); !errors.Is(err, ErrRequest) {
			t.Fatalf("invalid cache encoding accepted: %s %v", invalid, err)
		}
	}
}

// The helper derives cache variables itself, from the verified home and the
// request's typed modes, after its own fixed prefix; nothing else changes.
func TestCacheEnvironmentDerivesVariablesFromTheVerifiedHome(t *testing.T) {
	base := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/payload/home"}
	r := payloadRequest()
	if got, err := r.CacheEnvironment(base, "/payload/home", ""); err != nil || !reflect.DeepEqual(got, base) {
		t.Fatalf("a request without caches changed the payload environment: %q %v", got, err)
	}
	modes := payloadcache.FromSettings(cachepolicy.Settings{})
	r.Caches = &modes
	got, err := r.CacheEnvironment(base, "/payload/home", "")
	c := "/payload/home/.cache/superbench/"
	want := append(append([]string(nil), base...), "npm_config_cache="+c+"npm", "npm_config_store_dir="+c+"pnpm", "npm_config_package_import_method=clone", "BUN_INSTALL_CACHE_DIR="+c+"bun", "PLAYWRIGHT_BROWSERS_PATH="+c+"playwright", "GOCACHE="+c+"go-build", "GOMODCACHE="+c+"go-mod")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("cache environment = %q %v", got, err)
	}
	for _, bad := range []func(*Request) string{
		func(r *Request) string { r.Kind = "git"; return "/payload/home" },
		func(r *Request) string { r.Caches = &payloadcache.Modes{}; return "/payload/home" },
		func(r *Request) string { return "relative" },
	} {
		candidate := r
		home := bad(&candidate)
		if got, err := candidate.CacheEnvironment(base, home, ""); got != nil || !errors.Is(err, ErrRequest) {
			t.Fatalf("invalid cache derivation accepted: %q %v", got, err)
		}
	}
}
