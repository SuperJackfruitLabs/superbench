package remoteoidc

import "fmt"

// MaxReplay bounds the tokens remembered at once.
const MaxReplay = 4096

// remember records a verified token, identified by the SHA-256 of its signing
// input, until the Unix second until. The signing input, not the whole token,
// identifies it: an ECDSA signature can be re-encoded (s and n-s both verify),
// so the same claims could otherwise be presented twice under two encodings.
// Entries whose time has passed are dropped first; a token still remembered is
// refused as replayed, and a full set refuses with ErrUnavailable.
func (v *Verifier) remember(id [32]byte, until, now int64) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.seen == nil {
		v.seen = map[[32]byte]int64{}
	}
	for k, u := range v.seen {
		if now >= u {
			delete(v.seen, k)
		}
	}
	if _, ok := v.seen[id]; ok {
		return refuse(ClassReplayed)
	}
	if len(v.seen) >= MaxReplay {
		return fmt.Errorf("%w: replay set full", ErrUnavailable)
	}
	v.seen[id] = until
	return nil
}
