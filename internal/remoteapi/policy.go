package remoteapi

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteoidc"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotepolicy"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteproto"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotestate"
)

// policyOperation is the policy operation raw names, for the reply envelope of
// a refusal before the request is parsed; "" when it names none.
func policyOperation(raw []byte) string {
	var peek struct{ Operation string }
	_ = json.Unmarshal(raw, &peek)
	switch peek.Operation {
	case remoteproto.OperationPolicyShow, remoteproto.OperationPolicyReload:
		return peek.Operation
	}
	return ""
}

// reloads serializes policy_reload from read to Reloaded, so the last
// policy served is the last one Reloaded saw.
var reloads sync.Mutex

// policy shows or reloads the remote policy: an operator only, never a uid the
// policy lists as a coordinator, and only while watchers, keys or OIDC are
// on. A reload that the parser refuses keeps the running policy.
func (h Handler) policy(w http.ResponseWriter, r *http.Request, uid uint32, admit func(*http.Request) error) {
	raw, ok := read(w, r, "")
	if !ok {
		return
	}
	op := policyOperation(raw)
	if !h.Watchers && !h.Keys && !h.OIDCOn {
		reply(w, op, 404, nil, "policy_off", "remote watchers, keys and OIDC are off")
		return
	}
	c, known := remotestate.Caller{}, false
	if h.Caller != nil {
		c, known = h.Caller(uid)
	}
	if !known || !h.Operators[uid] || c.Coordinator != "" {
		reply(w, op, 403, nil, "forbidden", "operator authority required")
		return
	}
	req, err := remoteproto.ParsePolicyRequest(raw)
	if err != nil {
		reply(w, op, 400, nil, "invalid_request", "invalid remote policy request")
		return
	}
	m, ok := h.state(w, r, op, admit)
	if !ok {
		return
	}
	if m.Policy == nil {
		reply(w, op, 503, nil, "unavailable", "remote policy unavailable")
		return
	}
	p := m.Policy.Load()
	if req.Operation == remoteproto.OperationPolicyReload {
		if h.Reload == nil {
			reply(w, op, 503, nil, "unavailable", "remote policy reload unavailable")
			return
		}
		reloads.Lock()
		defer reloads.Unlock()
		if p, err = h.Reload(); err != nil {
			reply(w, op, 400, nil, "invalid_policy", "remote policy refused: "+err.Error())
			return
		}
		if err := m.ReloadPolicy(p); err != nil {
			reply(w, op, 503, nil, "unavailable", "remote policy not reloaded")
			return
		}
		if h.Reloaded != nil {
			h.Reloaded(p)
		}
		log.Printf("remote policy reloaded: %d coordinators, %d keys, %d relays", len(p.Coordinators), len(p.Keys), len(p.Relays))
	}
	reply(w, op, 200, h.summary(p), "", "")
}

// summary is p as policy_show shows it: keys by fingerprint, each grant with
// the ID KeyListGrants gives it, which is the ID its certificates name, and
// relays by name and fingerprint.
func (h Handler) summary(p remotepolicy.Policy) remoteproto.PolicySummary {
	out := remoteproto.PolicySummary{KeysEnabled: h.Keys, WatchersEnabled: h.Watchers, OIDCEnabled: h.OIDCOn,
		Coordinators: []remoteproto.PolicyCoordinator{}, Keys: []remoteproto.PolicyKey{}, Relays: []remoteproto.PolicyRelay{}, Issuers: h.issuers(p)}
	for _, c := range p.Coordinators {
		pc := remoteproto.PolicyCoordinator{Name: c.Name, UID: c.UID, Ceiling: []string{}, MaxGrantHours: c.MaxGrantHours}
		for _, s := range c.Ceiling {
			pc.Ceiling = append(pc.Ceiling, s.String())
		}
		out.Coordinators = append(out.Coordinators, pc)
	}
	// KeyListGrants walks keys, then each key's grants, in order.
	gs := remotegrant.KeyListGrants(p, time.Time{})
	for _, k := range p.Keys {
		pk := remoteproto.PolicyKey{Name: k.Name, Principal: k.Principal, Fingerprint: k.Fingerprint, Grants: []remoteproto.PolicyKeyGrant{}}
		for range k.Grants {
			pk.Grants = append(pk.Grants, remoteproto.PolicyKeyGrant{GrantID: gs[0].ID, Mode: gs[0].Mode, Scope: gs[0].Scope})
			gs = gs[1:]
		}
		out.Keys = append(out.Keys, pk)
	}
	for _, r := range p.Relays {
		out.Relays = append(out.Relays, remoteproto.PolicyRelay{Name: r.Name, Fingerprint: r.Fingerprint})
	}
	return out
}

// issuers is p's issuers as policy_show shows them: a jwks_uri as configured,
// an inline set only as its usable key count, and the key set's status.
func (h Handler) issuers(p remotepolicy.Policy) []remoteproto.IssuerSummary {
	out := []remoteproto.IssuerSummary{}
	for _, i := range p.Issuers {
		s := remoteproto.IssuerSummary{Name: i.Name, Issuer: i.Issuer, Audience: i.Audience, JWKS: i.JWKSURI, MaxTokenSeconds: i.MaxTokenSeconds, Rules: []remoteproto.RuleSummary{}}
		if i.JWKS != nil {
			keys, _ := remoteoidc.ParseJWKS(i.JWKS) // CheckPolicy refused a bad set at load
			s.JWKS = "inline (" + strconv.Itoa(len(keys)) + " keys)"
		}
		for _, r := range i.Rules {
			rs := remoteproto.RuleSummary{ID: r.ID, Match: r.Match, Grants: []remoteproto.PolicyRuleGrant{}}
			for _, g := range r.Grants {
				rs.Grants = append(rs.Grants, remoteproto.PolicyRuleGrant{Mode: g.Mode, Scope: g.Scope.String()})
			}
			s.Rules = append(s.Rules, rs)
		}
		if h.JWKS != nil {
			st := h.JWKS.Status(i.Name)
			s.Status = remoteproto.IssuerStatus{LastFetched: st.LastFetched, Keys: st.Keys, LastError: st.LastError}
		}
		out = append(out, s)
	}
	return out
}
