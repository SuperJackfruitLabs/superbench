package webseal

import (
	"strings"
	"testing"
)

func mustNew(t *testing.T) Sealer {
	t.Helper()
	s, err := New()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mustSeal(t *testing.T, s Sealer, purpose, plain string) string {
	t.Helper()
	text, err := s.Seal(purpose, []byte(plain))
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func TestSealOpenRoundTrip(t *testing.T) {
	s := mustNew(t)
	text, err := s.Seal("login", []byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	got, ok := s.Open("login", text)
	if !ok || string(got) != "hello" {
		t.Fatalf("open: %q %v", got, ok)
	}
}

func TestPurposeBound(t *testing.T) {
	s := mustNew(t)
	text := mustSeal(t, s, "login", "x")
	if _, ok := s.Open("stream", text); ok {
		t.Fatal("a value sealed for one purpose opened for another")
	}
}

func TestTamperedRefused(t *testing.T) {
	s := mustNew(t)
	text := mustSeal(t, s, "login", "x")
	// A middle character carries six real bits; the last may carry padding.
	mid := len(text) / 2
	flip := byte('A')
	if text[mid] == 'A' {
		flip = 'B'
	}
	for _, bad := range []string{text[:mid] + string(flip) + text[mid+1:], text[:len(text)-4], "", "!!!"} {
		if _, ok := s.Open("login", bad); ok {
			t.Fatalf("tampered %q opened", bad)
		}
	}
}

func TestOversizeRefused(t *testing.T) {
	s := mustNew(t)
	text, err := s.Seal("login", []byte(strings.Repeat("a", MaxSealed)))
	if err != nil {
		t.Fatal(err)
	}
	if len(text) <= MaxSealed {
		t.Fatalf("setup: sealed text is %d bytes", len(text))
	}
	if _, ok := s.Open("login", text); ok {
		t.Fatal("a value over MaxSealed opened")
	}
}

func TestNewKeyEachStart(t *testing.T) {
	a, b := mustNew(t), mustNew(t)
	text := mustSeal(t, a, "login", "x")
	if _, ok := b.Open("login", text); ok {
		t.Fatal("a value sealed by one New opened in another")
	}
}
