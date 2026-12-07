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
	text, _ := s.Seal("login", []byte("x"))
	if _, ok := s.Open("stream", text); ok {
		t.Fatal("a value sealed for one purpose opened for another")
	}
}

func TestTamperedRefused(t *testing.T) {
	s := mustNew(t)
	text, _ := s.Seal("login", []byte("x"))
	flip := byte('A')
	if text[len(text)-1] == 'A' {
		flip = 'B'
	}
	for _, bad := range []string{text[:len(text)-1] + string(flip), text[:len(text)-4], "", "!!!"} {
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
	text, _ := a.Seal("login", []byte("x"))
	if _, ok := b.Open("login", text); ok {
		t.Fatal("a value sealed by one New opened in another")
	}
}
