package remotepolicy

import "sync/atomic"

// Live is the policy a running benchd serves, replaced whole on reload. Readers
// take a snapshot with Load; a nil *Live is the empty policy.
type Live struct{ p atomic.Pointer[Policy] }

func NewLive(p Policy) *Live {
	l := &Live{}
	l.Store(p)
	return l
}

func (l *Live) Load() Policy {
	if l == nil {
		return Policy{}
	}
	if p := l.p.Load(); p != nil {
		return *p
	}
	return Policy{}
}

// Store replaces the policy. Readers share its slices, so the caller must not
// mutate them after Store.
func (l *Live) Store(p Policy) { l.p.Store(&p) }
