package benchlabels

import (
	"errors"
	"strings"
	"testing"
)

func TestParseScopeMoved(t *testing.T) {
	benchA := strings.Repeat("a", 32)
	for _, s := range []string{"bench:" + benchA, "label:card=card_AB12CD"} {
		got, err := ParseScope(s)
		if err != nil || got.String() != s {
			t.Errorf("%q: %v %q", s, err, got.String())
		}
	}
	if s, _ := ParseScope("bench:" + benchA); s.BenchID != benchA || s.Label != (Selector{}) {
		t.Fatal("bench scope fields", s)
	}
	if s, _ := ParseScope("label:card=x1"); s.BenchID != "" || s.Label != (Selector{Key: "card", Value: "x1"}) {
		t.Fatal("label scope fields", s)
	}
	for _, s := range []string{"bench:XYZ", "label:card=*", "label:card", "key:x", "", "bench:" + strings.Repeat("A", 32), "bench:" + benchA + "0", "bench:", "label:", "label:Card=x"} {
		if _, err := ParseScope(s); !errors.Is(err, ErrScope) {
			t.Errorf("%q accepted: %v", s, err)
		}
	}
}

func TestHostScope(t *testing.T) {
	s, err := ParseScope("host")
	if err != nil || !s.Host || s.String() != "host" || s.BenchID != "" || s.Label != (Selector{}) {
		t.Fatal(s, err)
	}
	if l, err := ParseScope("label:host=x"); err != nil || l.Host || l.Label != (Selector{Key: "host", Value: "x"}) {
		t.Fatal("label named host", l, err)
	}
	for _, bad := range []string{"host:", "Host", "host ", "bench:host"} {
		if _, err := ParseScope(bad); !errors.Is(err, ErrScope) {
			t.Errorf("%q accepted: %v", bad, err)
		}
	}
}
