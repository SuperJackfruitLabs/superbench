package webdoor

import "time"

// SetTimeouts shortens the connect and request timeouts until restore runs.
// Tests only.
func SetTimeouts(connect, request time.Duration) (restore func()) {
	oldConnect, oldRequest := connectTimeout, requestTimeout
	connectTimeout, requestTimeout = connect, request
	return func() { connectTimeout, requestTimeout = oldConnect, oldRequest }
}
