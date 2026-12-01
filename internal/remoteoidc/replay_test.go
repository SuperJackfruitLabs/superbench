package remoteoidc

import (
	"context"
	"crypto/elliptic"
	"errors"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestReplayRefused(t *testing.T) {
	f := fixtureOnce()
	ctx := context.Background()
	v, clk := newVerifier(inlineKeys{})
	tok := mint(f.ed, header("EdDSA", "ed1"), claims(nil))
	if _, err := v.Verify(ctx, f.policy, tok); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(ctx, f.policy, tok); classOf(t, err) != ClassReplayed || !errors.Is(err, ErrToken) {
		t.Fatalf("second presentation: %v", err)
	}

	// A re-encoded ECDSA signature (s -> n-s) still verifies; it is the same token.
	ec := mint(f.ec, header("ES256", "ec1"), claims(func(c map[string]any) { c["jti"] = "j2" }))
	if _, err := v.Verify(ctx, f.policy, ec); err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(string(ec), ".")
	sig, _ := segment([]byte(parts[2]))
	s := new(big.Int).SetBytes(sig[32:])
	new(big.Int).Sub(elliptic.P256().Params().N, s).FillBytes(sig[32:])
	twin := []byte(parts[0] + "." + parts[1] + "." + enc(sig))
	if _, err := v.Verify(ctx, f.policy, twin); classOf(t, err) != ClassReplayed {
		t.Fatalf("re-encoded signature: %v", err)
	}

	// A refused token is not remembered: once valid, it is accepted.
	early := mint(f.ed, header("EdDSA", "ed1"), claims(func(c map[string]any) {
		c["jti"], c["nbf"], c["iat"], c["exp"] = "j3", testNow+100, testNow, testNow+300
	}))
	if _, err := v.Verify(ctx, f.policy, early); classOf(t, err) != ClassNotYetValid {
		t.Fatal(err)
	}
	clk.unix = testNow + 100
	if _, err := v.Verify(ctx, f.policy, early); err != nil {
		t.Fatalf("a token refused early was remembered: %v", err)
	}
	if len(v.seen) != 3 {
		t.Fatalf("seen %d, want 3", len(v.seen))
	}

	// Entries go at exp+60: tok and ec (exp testNow+290) leave, early (exp testNow+300) stays until its own.
	clk.unix = testNow + 290 + Skew
	late := mint(f.ed, header("EdDSA", "ed1"), claims(func(c map[string]any) {
		c["jti"], c["iat"], c["exp"] = "j4", clk.unix, clk.unix+300
	}))
	if _, err := v.Verify(ctx, f.policy, late); err != nil {
		t.Fatal(err)
	}
	if len(v.seen) != 2 {
		t.Fatalf("seen %d after exp+60, want 2", len(v.seen))
	}
	if _, err := v.Verify(ctx, f.policy, tok); classOf(t, err) != ClassExpired {
		t.Fatalf("a dropped token must be expired, not accepted: %v", err)
	}
}

func TestReplayConcurrent(t *testing.T) {
	f := fixtureOnce()
	v, _ := newVerifier(inlineKeys{})
	tok := mint(f.ed, header("EdDSA", "ed1"), claims(nil))
	var wg sync.WaitGroup
	var mu sync.Mutex
	accepted := 0
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := v.Verify(context.Background(), f.policy, tok); err == nil {
				mu.Lock()
				accepted++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if accepted != 1 {
		t.Fatalf("accepted %d times", accepted)
	}
}

func TestReplayFull(t *testing.T) {
	f := fixtureOnce()
	v, clk := newVerifier(inlineKeys{})
	for i := range MaxReplay {
		v.seen[[32]byte{byte(i), byte(i >> 8), 1}] = entry{"acme:p" + strconv.Itoa(i), testNow + 100}
	}
	tok := mint(f.ed, header("EdDSA", "ed1"), claims(nil))
	_, err := v.Verify(context.Background(), f.policy, tok)
	if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrToken) {
		t.Fatalf("full set: %v", err)
	}
	if strings.Contains(err.Error(), "issuer keys") {
		t.Fatalf("a full replay set blames the issuer's keys: %v", err)
	}
	if len(v.seen) != MaxReplay {
		t.Fatal("a token was remembered past the bound")
	}
	clk.unix = testNow + 100
	if _, err := v.Verify(context.Background(), f.policy, tok); err != nil {
		t.Fatalf("after the live entries passed: %v", err)
	}
	if len(v.seen) != 1 {
		t.Fatalf("seen %d", len(v.seen))
	}
}

func TestReplayPerPrincipal(t *testing.T) {
	f := fixtureOnce()
	ctx := context.Background()
	v, clk := newVerifier(inlineKeys{})
	token := func(sub string, n int) []byte {
		return mint(f.ed, header("EdDSA", "ed1"), claims(func(c map[string]any) { c["sub"], c["jti"] = sub, sub+strconv.Itoa(n) }))
	}
	for n := range MaxPerPrincipal {
		if _, err := v.Verify(ctx, f.policy, token("alice", n)); err != nil {
			t.Fatalf("token %d: %v", n, err)
		}
	}
	_, err := v.Verify(ctx, f.policy, token("alice", MaxPerPrincipal))
	var often TooOften
	if !errors.As(err, &often) || often.Issuer != "acme" || !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrToken) {
		t.Fatalf("past the per-principal cap: %v", err)
	}
	if strings.Contains(err.Error(), "issuer keys") || !strings.Contains(err.Error(), "too often") {
		t.Fatalf("the rate refusal must say the caller asks too often: %v", err)
	}
	if len(v.seen) != MaxPerPrincipal {
		t.Fatalf("seen %d: a refused token was remembered", len(v.seen))
	}
	if _, err := v.Verify(ctx, f.policy, token("bob", 0)); err != nil {
		t.Fatalf("another principal is refused: %v", err)
	}
	clk.unix = testNow + 290 + Skew
	if _, err := v.Verify(ctx, f.policy, mint(f.ed, header("EdDSA", "ed1"), claims(func(c map[string]any) {
		c["jti"], c["iat"], c["exp"] = "later", clk.unix, clk.unix+300
	}))); err != nil {
		t.Fatalf("after alice's tokens expired: %v", err)
	}
}
