package remoteoidc

const (
	// MaxReplay bounds the tokens remembered at once, for every principal.
	MaxReplay = 4096
	// MaxPerPrincipal bounds the live tokens remembered for one principal, so
	// one caller cannot fill the set and lock the others out.
	MaxPerPrincipal = 32
)

// replayFull is ErrUnavailable with its own words: the token cannot be judged
// now, and the issuer's keys are not the reason.
type replayFull struct{}

func (replayFull) Error() string        { return "cannot judge token now: replay set full" }
func (replayFull) Is(target error) bool { return target == ErrUnavailable }

// TooOften is ErrUnavailable for a principal already holding MaxPerPrincipal
// live tokens: that caller is asking too often, and only it is refused.
// Issuer is the policy's name for the token's issuer.
type TooOften struct{ Issuer string }

func (TooOften) Error() string        { return "cannot judge token now: this caller is asking too often" }
func (TooOften) Is(target error) bool { return target == ErrUnavailable }

// entry is one remembered token: its principal, and the Unix second it leaves.
type entry struct {
	principal string
	until     int64
}

// remember records a verified token of principal, identified by the SHA-256
// of its signing input, until the Unix second until. The signing input, not
// the whole token, identifies it: an ECDSA signature can be re-encoded (s and
// n-s both verify), so the same claims could otherwise be presented twice
// under two encodings. Entries whose time has passed are dropped first; a
// token still remembered is refused as replayed, a principal holding
// MaxPerPrincipal entries with TooOften, and a full set with ErrUnavailable.
func (v *Verifier) remember(id [32]byte, principal string, until, now int64) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.seen == nil {
		v.seen = map[[32]byte]entry{}
	}
	mine := 0
	for k, e := range v.seen {
		if now >= e.until {
			delete(v.seen, k)
		} else if e.principal == principal {
			mine++
		}
	}
	if _, ok := v.seen[id]; ok {
		return refuse(ClassReplayed)
	}
	if mine >= MaxPerPrincipal {
		return TooOften{}
	}
	if len(v.seen) >= MaxReplay {
		return replayFull{}
	}
	v.seen[id] = entry{principal, until}
	return nil
}
