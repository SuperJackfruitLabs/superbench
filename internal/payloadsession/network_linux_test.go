//go:build linux

package payloadsession

import (
	"syscall"
	"testing"
)

// LoopbackUp is for the root fixture, which brings up loopback in its own
// private network namespace so its listeners have a 127.0.0.1 to bind.
var LoopbackUp = loopbackUp

// A watcher's namespace passes only with loopback up and every other link
// down: the fallback tunnels a loaded module adds to each new namespace
// (sit0, tunl0, ...) start down and stay so, since the payload has no
// CAP_NET_ADMIN.
func TestOnlyLoopbackUp(t *testing.T) {
	up, lo := uint32(syscall.IFF_UP), uint32(syscall.IFF_LOOPBACK)
	for name, c := range map[string]struct {
		links map[string]uint32
		ok    bool
	}{
		"loopback up":                {map[string]uint32{"lo": up | lo}, true},
		"fallback tunnels down":      {map[string]uint32{"lo": up | lo, "sit0": 0, "tunl0": 0}, true},
		"loopback down":              {map[string]uint32{"lo": lo}, false},
		"no loopback":                {map[string]uint32{}, false},
		"lo that is not a loopback":  {map[string]uint32{"lo": up}, false},
		"another link up":            {map[string]uint32{"lo": up | lo, "eth0": up}, false},
		"a second loopback-named up": {map[string]uint32{"lo": up | lo, "lo2": up | lo}, false},
	} {
		if err := onlyLoopbackUp(c.links); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
