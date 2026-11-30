package benchlabels_test

import (
	"errors"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
)

func TestValidateLabels(t *testing.T) {
	if err := benchlabels.Validate(map[string]string{"board": "brd_x1", "card": "card_ABC123"}); err != nil {
		t.Fatal(err)
	}
	if err := benchlabels.Validate(nil); err != nil {
		t.Fatal(err)
	}
	nine := map[string]string{}
	for _, k := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"} {
		nine[k] = "v"
	}
	for name, m := range map[string]map[string]string{
		"empty": {}, "nine": nine, "upper key": {"Board": "a"}, "digit key": {"1x": "a"},
		"empty value": {"board": ""}, "space": {"board": "a b"}, "long": {"board": strings.Repeat("a", 129)},
	} {
		if err := benchlabels.Validate(m); !errors.Is(err, benchlabels.ErrLabel) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSelectorMatch(t *testing.T) {
	any, _ := benchlabels.ParseSelector("board=*")
	one, _ := benchlabels.ParseSelector("board=a")
	if !any.Match(map[string]string{"board": "a"}) || any.Match(map[string]string{}) || one.Match(map[string]string{"board": "b"}) || !one.Match(map[string]string{"board": "a"}) {
		t.Fatal("selector match")
	}
	if any.String() != "board=*" {
		t.Fatal(any.String())
	}
	for _, s := range []string{"board", "=a", "board=a=b", "Board=a", "board="} {
		if _, err := benchlabels.ParseSelector(s); !errors.Is(err, benchlabels.ErrLabel) {
			t.Errorf("%q: %v", s, err)
		}
	}
}

func TestFlagRefusesDuplicate(t *testing.T) {
	f := benchlabels.Flag{}
	if err := f.Set("card=a"); err != nil {
		t.Fatal(err)
	}
	if f.Set("card=b") == nil || f.Set("bad") == nil || f["card"] != "a" {
		t.Fatal("flag accepted a duplicate or malformed label")
	}
}

func TestPrincipalPattern(t *testing.T) {
	for _, p := range []string{"agentpod:usr_1", "alice@example.com"} {
		if !benchlabels.ValidPrincipal(p) {
			t.Errorf("refused %q", p)
		}
	}
	for _, p := range []string{"", " a", "a b", strings.Repeat("a", 129), "a\n"} {
		if benchlabels.ValidPrincipal(p) {
			t.Errorf("accepted %q", p)
		}
	}
}
