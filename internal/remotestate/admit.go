package remotestate

import (
	"errors"

	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/benchstate"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/execution"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/model"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remoteca"
	"forge.superjackfruit.com/SuperJackfruitLabs/superbench/internal/remotegrant"
)

// Admission is a connection's or channel's view of the live lease: the bench
// root sessions start in and the remote execution they belong to. Access is
// the session frame's: "write" for the lease holder ("read" for watchers).
type Admission struct {
	Key, BenchID, LayoutID, Holder, Root, Access string
	Claims                                       remoteca.Claims
	Execution                                    execution.Execution
}

// admitted finds the one bench the claims name and compares every claim with
// the live lease exactly. A rotated generation, a new acquisition or a
// replaced or fenced execution refuses the claims.
func admitted(rows benchstate.Database, c remoteca.Claims) (*model.Bench, error) {
	found, err := one(rows, c.BenchID)
	if err != nil {
		return nil, err
	}
	if found.Workspace.Phase != "ready" || found.Workspace.Pending != nil || found.Workspace.Transfer != nil {
		return nil, ErrRevoked
	}
	l := found.Lease
	if l == nil || l.ID == "" || l.ID != c.LeaseID || l.Generation != c.Generation || l.StopRequested {
		return nil, ErrRevoked
	}
	if e := l.Execution; e == nil || e.Kind != execution.KindRemote || e.Phase != "running" || e.ID == "" || e.ID != c.ExecutionID {
		return nil, ErrRevoked
	}
	return found, nil
}

// one finds the single bench whose workspace ID is id. Two records claiming
// one ID are never resolved by map order.
func one(rows benchstate.Database, id string) (*model.Bench, error) {
	var found *model.Bench
	for _, b := range rows {
		if b != nil && b.Workspace != nil && id != "" && b.Workspace.ID == id {
			if found != nil {
				return nil, ErrRevoked
			}
			found = b
		}
	}
	if found == nil {
		return nil, ErrRevoked
	}
	return found, nil
}

// switchedOn reports whether the switch g's source needs is on: remote_oidc
// for an issuer grant, else remote_keys.
func (m Manager) switchedOn(g remotegrant.Grant) bool {
	if g.FromIssuer() {
		return m.OIDC
	}
	return m.Keys
}

// writing admits writer claims: admitted's lease check, and for a key-list or
// issuer writer's claims (any grant field set) also the grant cached, its
// source switched on and still covering the bench for the principal, and the
// lease still held for that principal. Admit and SessionStarted both admit
// writers here.
func (m Manager) writing(rows benchstate.Database, c remoteca.Claims) (*model.Bench, error) {
	b, err := admitted(rows, c)
	if err != nil || c.GrantID == "" && c.Principal == "" {
		return b, err
	}
	if m.Grants == nil || c.Principal == "" || b.Lease.Holder != c.Principal {
		return nil, ErrRevoked
	}
	g, ok := m.Grants.Get(c.GrantID)
	if !ok || !m.switchedOn(g) || !g.Covers(grantBench(b), c.Principal, remotegrant.ModeWrite, m.now(), m.policy()) {
		return nil, ErrRevoked
	}
	return b, nil
}

func admission(b *model.Bench, c remoteca.Claims) Admission {
	return Admission{Key: b.Key, BenchID: b.Workspace.ID, LayoutID: b.Workspace.ID, Holder: b.Lease.Holder, Root: b.Path, Claims: c, Execution: *b.Lease.Execution, Access: "write"}
}

// Admit re-checks claims: a watcher's (Mode "read") against its grant and
// bench, every other against the live lease (and a key writer's grant).
func (m Manager) Admit(c remoteca.Claims) (Admission, error) {
	if err := m.valid(); err != nil {
		return Admission{}, err
	}
	var a Admission
	err := m.Prep.Read(func(rows benchstate.Database) error {
		if c.Mode == remotegrant.ModeRead {
			b, err := m.watched(rows, c)
			if err == nil {
				a = Admission{Key: b.Key, BenchID: b.Workspace.ID, LayoutID: b.Workspace.ID, Root: b.Path, Claims: c, Access: remotegrant.ModeRead}
			}
			return err
		}
		b, err := m.writing(rows, c)
		if err == nil {
			a = admission(b, c)
		}
		return err
	})
	if errors.Is(err, ErrRevoked) {
		return Admission{}, ErrRevoked
	}
	if err != nil {
		return Admission{}, errors.Join(ErrUnavailable, err)
	}
	return a, nil
}
