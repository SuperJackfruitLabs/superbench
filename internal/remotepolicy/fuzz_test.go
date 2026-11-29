package remotepolicy

import (
	"errors"
	"testing"
)

func FuzzParsePolicy(f *testing.F) {
	for _, seed := range []string{doc(suite), doc(""), doc(suite + `,{"name":"b","uid":1,"ceiling":["card=x"],"max_grant_hours":168}`),
		`{"version":"superbench.remote-policy.v1","coordinators":[],"keys":[]}`, doc(`{"name":"suite","uid":0,"ceiling":[]}`), `{`, ``} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		p, err := Parse(raw)
		if err != nil {
			if !errors.Is(err, ErrPolicy) || p.Coordinators != nil {
				t.Fatalf("refusal %v carried %+v", err, p)
			}
			return
		}
		if len(raw) > MaxPolicy || len(p.Coordinators) > 16 {
			t.Fatalf("accepted %d bytes, %d coordinators", len(raw), len(p.Coordinators))
		}
		names, uids := map[string]bool{}, map[uint32]bool{}
		for _, c := range p.Coordinators {
			if !namePattern.MatchString(c.Name) || c.UID == 0 || c.UID == 1<<32-1 || names[c.Name] || uids[c.UID] ||
				len(c.Ceiling) < 1 || len(c.Ceiling) > 32 || c.MaxGrantHours < 1 || c.MaxGrantHours > 168 {
				t.Fatalf("accepted %+v", c)
			}
			names[c.Name], uids[c.UID] = true, true
			if c.InCeiling(nil, c.UID) || c.InCeiling(map[string]string{c.Ceiling[0].Key: "v"}, c.UID+1) {
				t.Fatalf("ceiling admitted an unlabelled or foreign bench: %+v", c)
			}
		}
	})
}
