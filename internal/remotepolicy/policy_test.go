package remotepolicy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
)

func doc(coordinators string) string {
	return `{"version":"superbench.remote-policy.v1","coordinators":[` + coordinators + `]}`
}

const suite = `{"name":"suite","uid":997,"ceiling":["board=*"]}`

func TestPolicyParses(t *testing.T) {
	p, err := Parse([]byte(doc(suite)))
	if err != nil {
		t.Fatal(err)
	}
	want := Coordinator{Name: "suite", UID: 997, Ceiling: []benchlabels.Selector{{Key: "board", Value: "*"}}, MaxGrantHours: 24}
	if len(p.Coordinators) != 1 || p.Coordinators[0].Name != want.Name || p.Coordinators[0].UID != want.UID ||
		p.Coordinators[0].MaxGrantHours != 24 || len(p.Coordinators[0].Ceiling) != 1 || p.Coordinators[0].Ceiling[0] != want.Ceiling[0] {
		t.Fatalf("%+v", p)
	}
	if c, ok := p.ByUID(997); !ok || c.Name != "suite" {
		t.Fatal("ByUID", c, ok)
	}
	if c, ok := p.ByName("suite"); !ok || c.UID != 997 {
		t.Fatal("ByName", c, ok)
	}
	if _, ok := p.ByUID(998); ok {
		t.Fatal("ByUID found an unlisted uid")
	}
	if _, ok := p.ByName("other"); ok {
		t.Fatal("ByName found an unlisted name")
	}
	two, err := Parse([]byte(`{"coordinators":[` + suite + `,{"max_grant_hours":168,"ceiling":["board=a","card=*"],"uid":4294967294,"name":"b-2"}],"version":"superbench.remote-policy.v1"}`))
	if err != nil || len(two.Coordinators) != 2 || two.Coordinators[1].MaxGrantHours != 168 || len(two.Coordinators[1].Ceiling) != 2 {
		t.Fatal(two, err)
	}
	if empty, err := Parse([]byte(doc(""))); err != nil || len(empty.Coordinators) != 0 {
		t.Fatal(empty, err)
	}
}

func TestPolicyRefusals(t *testing.T) {
	many := make([]string, 17)
	for i := range many {
		many[i] = fmt.Sprintf(`{"name":"c%d","uid":%d,"ceiling":["board=*"]}`, i, 1000+i)
	}
	ceiling := make([]string, 33)
	for i := range ceiling {
		ceiling[i] = fmt.Sprintf(`"board=v%d"`, i)
	}
	for name, raw := range map[string]string{
		"uid 0":             doc(`{"name":"suite","uid":0,"ceiling":["board=*"]}`),
		"uid max":           doc(`{"name":"suite","uid":4294967295,"ceiling":["board=*"]}`),
		"uid negative":      doc(`{"name":"suite","uid":-1,"ceiling":["board=*"]}`),
		"uid fraction":      doc(`{"name":"suite","uid":997.0,"ceiling":["board=*"]}`),
		"uid exponent":      doc(`{"name":"suite","uid":9e2,"ceiling":["board=*"]}`),
		"uid string":        doc(`{"name":"suite","uid":"997","ceiling":["board=*"]}`),
		"duplicate uid":     doc(suite + `,{"name":"other","uid":997,"ceiling":["board=*"]}`),
		"duplicate name":    doc(suite + `,{"name":"suite","uid":998,"ceiling":["board=*"]}`),
		"upper-case name":   doc(`{"name":"Suite","uid":997,"ceiling":["board=*"]}`),
		"long name":         doc(`{"name":"` + strings.Repeat("a", 33) + `","uid":997,"ceiling":["board=*"]}`),
		"0 hours":           doc(`{"name":"suite","uid":997,"ceiling":["board=*"],"max_grant_hours":0}`),
		"169 hours":         doc(`{"name":"suite","uid":997,"ceiling":["board=*"],"max_grant_hours":169}`),
		"empty ceiling":     doc(`{"name":"suite","uid":997,"ceiling":[]}`),
		"33 selectors":      doc(`{"name":"suite","uid":997,"ceiling":[` + strings.Join(ceiling, ",") + `]}`),
		"bad selector":      doc(`{"name":"suite","uid":997,"ceiling":["board"]}`),
		"missing ceiling":   doc(`{"name":"suite","uid":997}`),
		"missing uid":       doc(`{"name":"suite","ceiling":["board=*"]}`),
		"missing name":      doc(`{"uid":997,"ceiling":["board=*"]}`),
		"duplicate field":   doc(`{"name":"suite","name":"suite","uid":997,"ceiling":["board=*"]}`),
		"unknown field":     doc(`{"name":"suite","uid":997,"ceiling":["board=*"],"admin":true}`),
		"keys":              `{"version":"superbench.remote-policy.v1","coordinators":[],"keys":[]}`,
		"issuers":           `{"version":"superbench.remote-policy.v1","coordinators":[],"issuers":[]}`,
		"wrong version":     `{"version":"superbench.remote-policy.v2","coordinators":[]}`,
		"no version":        `{"coordinators":[]}`,
		"no coordinators":   `{"version":"superbench.remote-policy.v1"}`,
		"duplicate key":     `{"version":"superbench.remote-policy.v1","version":"superbench.remote-policy.v1","coordinators":[]}`,
		"null coordinators": `{"version":"superbench.remote-policy.v1","coordinators":null}`,
		"17 coordinators":   doc(strings.Join(many, ",")),
		"trailing data":     doc(suite) + `{}`,
		"not an object":     `[]`,
		"empty":             ``,
		"65 KiB":            doc(suite) + strings.Repeat(" ", 65<<10),
		"invalid utf-8":     `{"version":"superbench.remote-policy.v1","coordinators":[{"name":"` + "\xff" + `","uid":997,"ceiling":["board=*"]}]}`,
		"coordinator array": doc(`["suite"]`),
	} {
		if p, err := Parse([]byte(raw)); !errors.Is(err, ErrPolicy) || p.Coordinators != nil {
			t.Errorf("%s: accepted %+v %v", name, p, err)
		}
	}
}

func TestInCeilingNeedsSameCreator(t *testing.T) {
	c := Coordinator{Name: "suite", UID: 997, Ceiling: []benchlabels.Selector{{Key: "board", Value: "*"}}, MaxGrantHours: 24}
	board := map[string]string{"board": "a"}
	if !c.InCeiling(board, 997) {
		t.Fatal("own labelled bench refused")
	}
	if c.InCeiling(board, 998) {
		t.Fatal("bench labelled by another uid accepted")
	}
	if c.InCeiling(nil, 997) || c.InCeiling(map[string]string{}, 997) {
		t.Fatal("unlabelled bench accepted")
	}
	if c.InCeiling(map[string]string{"card": "x"}, 997) {
		t.Fatal("labels outside the ceiling accepted")
	}
}

func TestInCeilingMatchesKeyAndValue(t *testing.T) {
	exact := Coordinator{UID: 997, Ceiling: []benchlabels.Selector{{Key: "board", Value: "a"}}}
	if !exact.InCeiling(map[string]string{"board": "a"}, 997) {
		t.Fatal("board=a refused under board=a")
	}
	if exact.InCeiling(map[string]string{"board": "b"}, 997) {
		t.Fatal("board=b accepted under board=a")
	}
	wild := Coordinator{UID: 997, Ceiling: []benchlabels.Selector{{Key: "board", Value: "*"}}}
	if !wild.InCeiling(map[string]string{"board": "b"}, 997) {
		t.Fatal("board=b refused under board=*")
	}
	if wild.InCeiling(map[string]string{"boards": "b"}, 997) {
		t.Fatal("another key accepted under board=*")
	}
}

func TestLoadMissingFileIsEmpty(t *testing.T) {
	dir := t.TempDir()
	p, err := LoadFrom(filepath.Join(dir, "remote-policy.json"))
	if err != nil || p.Coordinators != nil {
		t.Fatal(p, err)
	}
	if p, err = LoadFrom(filepath.Join(dir, "absent", "remote-policy.json")); err != nil || p.Coordinators != nil {
		t.Fatal("absent directory", p, err)
	}
	// A present file the test user owns is never trusted: not root-owned on
	// Linux, and off Linux nothing can check ownership.
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		return
	}
	path := filepath.Join(dir, "present.json")
	if err := os.WriteFile(path, []byte(doc(suite)), 0644); err != nil {
		t.Fatal(err)
	}
	if p, err = LoadFrom(path); !errors.Is(err, ErrPolicy) || p.Coordinators != nil {
		t.Fatal("untrusted file accepted", p, err)
	}
}
