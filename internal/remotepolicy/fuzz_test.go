package remotepolicy

import (
	"errors"
	"strings"
	"testing"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchlabels"
)

const fuzzKeys = `{"version":"superbench.remote-policy.v1","coordinators":[],"keys":[{"name":"k","principal":"alice","public_key":"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl c","grants":[{"mode":"read","scope":"label:board=b1"},{"mode":"write","scope":"bench:0123456789abcdef0123456789abcdef"}]}]}`

const fuzzIssuers = `{"version":"superbench.remote-policy.v1","coordinators":[],"issuers":[{"name":"a","issuer":"https://id.example","audience":"x","jwks":{"keys":[{"kty":"OKP"}]},"max_token_seconds":60,"rules":[{"match":{"sub":"s"},"grants":[{"mode":"read","scope":"label:board=b1"}]}]},{"name":"b","issuer":"https://b.example","audience":"y","jwks_uri":"https://b.example/k"}]}`

func FuzzParsePolicy(f *testing.F) {
	for _, seed := range []string{doc(suite), doc(""), doc(suite + `,{"name":"b","uid":1,"ceiling":["card=x"],"max_grant_hours":168}`),
		`{"version":"superbench.remote-policy.v1","coordinators":[],"keys":[]}`, fuzzKeys, fuzzIssuers, doc(`{"name":"suite","uid":0,"ceiling":[]}`), `{`, ``} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		p, err := Parse(raw)
		if err != nil {
			if !errors.Is(err, ErrPolicy) || p.Coordinators != nil || p.Keys != nil || p.Issuers != nil {
				t.Fatalf("refusal %v carried %+v", err, p)
			}
			return
		}
		if len(raw) > MaxPolicy || len(p.Coordinators) > 16 {
			t.Fatalf("accepted %d bytes, %d coordinators", len(raw), len(p.Coordinators))
		}
		if len(p.Keys) > MaxKeys {
			t.Fatalf("accepted %d keys", len(p.Keys))
		}
		if len(p.Issuers) > MaxIssuers {
			t.Fatalf("accepted %d issuers", len(p.Issuers))
		}
		issNames, issURLs := map[string]bool{}, map[string]bool{}
		for _, i := range p.Issuers {
			if !namePattern.MatchString(i.Name) || !httpsURL(i.Issuer) || issNames[i.Name] || issURLs[i.Issuer] || i.Audience == "" ||
				(i.JWKSURI == "") == (i.JWKS == nil) || i.MaxTokenSeconds < 60 || i.MaxTokenSeconds > 3600 || len(i.Rules) > MaxRules {
				t.Fatalf("accepted %+v", i)
			}
			issNames[i.Name], issURLs[i.Issuer] = true, true
			for _, r := range i.Rules {
				if len(r.ID) != 16 || len(r.Match) < 1 || len(r.Match) > MaxRuleMatch || len(r.Grants) < 1 || len(r.Grants) > MaxKeyGrants || r.ID != i.ruleID(r) {
					t.Fatalf("accepted %+v", r)
				}
			}
		}
		keyNames, prints := map[string]bool{}, map[string]bool{}
		for _, k := range p.Keys {
			if !namePattern.MatchString(k.Name) || !benchlabels.ValidPrincipal(k.Principal) || keyNames[k.Name] || prints[k.Fingerprint] ||
				k.Fingerprint == "" || strings.Contains(k.PublicKey, "\n") || strings.Count(k.PublicKey, " ") != 1 || len(k.Grants) > MaxKeyGrants {
				t.Fatalf("accepted %+v", k)
			}
			keyNames[k.Name], prints[k.Fingerprint] = true, true
			for _, g := range k.Grants {
				if g.Mode == "write" && !holderPattern.MatchString(k.Principal) || g.Scope.Label.Value == "*" || g.Scope.String() == "" {
					t.Fatalf("accepted %+v", k)
				}
			}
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
