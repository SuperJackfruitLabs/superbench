package remoterelay

import "time"

// SetKeepalive shortens the host's keepalive interval until restore runs.
// Tests only.
func SetKeepalive(every time.Duration) (restore func()) {
	old := keepaliveEvery
	keepaliveEvery = every
	return func() { keepaliveEvery = old }
}
