package gitident

import (
	"strings"
	"testing"
)

func TestValidValue(t *testing.T) {
	for name, c := range map[string]struct {
		v  string
		ok bool
	}{
		"name":         {"Fix Agent", true},
		"email":        {"fix-agent@agents.example", true},
		"at limit":     {strings.Repeat("a", MaxValue), true},
		"non-ASCII":    {"Agënt", true},
		"empty":        {"", false},
		"over limit":   {strings.Repeat("a", MaxValue+1), false},
		"angle":        {"Evil <x@y>", false},
		"newline":      {"Fix\nAgent", false},
		"control":      {"Fix\x01Agent", false},
		"DEL":          {"Fix\x7fAgent", false},
		"C1 control":   {"Fix\u0085Agent", false},
		"padded":       {" Fix Agent", false},
		"invalid UTF8": {"Fix \xff", false},
	} {
		if ValidValue(c.v) != c.ok {
			t.Errorf("%s: want %v", name, c.ok)
		}
		if (Identity{AuthorName: c.v}).Valid() != (c.ok || c.v == "") {
			t.Errorf("%s: Identity.Valid disagrees", name)
		}
	}
}

func TestSetAndEnvironment(t *testing.T) {
	var g Identity
	for _, n := range Names {
		if !g.Set(n, "Fix Agent") {
			t.Fatalf("%s refused", n)
		}
	}
	for name, kv := range map[string][2]string{
		"twice":          {"GIT_AUTHOR_NAME", "Other"},
		"other git name": {"GIT_DIR", "/tmp"},
		"loader":         {"LD_PRELOAD", "/tmp/x.so"},
		"lower case":     {"git_author_name", "Fix Agent"},
	} {
		if g.Set(kv[0], kv[1]) {
			t.Errorf("%s accepted", name)
		}
	}
	var fresh Identity
	if fresh.Set("GIT_AUTHOR_NAME", "a <b>") || fresh != (Identity{}) {
		t.Error("an invalid value was set")
	}
	if got := strings.Join(g.Environment(), ";"); got != "GIT_AUTHOR_NAME=Fix Agent;GIT_AUTHOR_EMAIL=Fix Agent;GIT_COMMITTER_NAME=Fix Agent;GIT_COMMITTER_EMAIL=Fix Agent" {
		t.Fatalf("environment %q", got)
	}
	if got := (Identity{CommitterEmail: "x@y"}).Environment(); len(got) != 1 || got[0] != "GIT_COMMITTER_EMAIL=x@y" {
		t.Fatalf("environment %q", got)
	}
	if (Identity{}).Environment() != nil {
		t.Fatal("an empty identity has an environment")
	}
}
