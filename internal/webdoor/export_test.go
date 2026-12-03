package webdoor

import "time"

// SetTimeouts shortens the connect and request timeouts until restore runs.
// Tests only.
func SetTimeouts(connect, request time.Duration) (restore func()) {
	oldConnect, oldRequest := connectTimeout, requestTimeout
	connectTimeout, requestTimeout = connect, request
	return func() { connectTimeout, requestTimeout = oldConnect, oldRequest }
}

// LoadSignerAs is LoadSigner with the expected owner replaced. Tests only.
func LoadSignerAs(path string, uid int) (Signer, error) { return loadSigner(path, uid) }
