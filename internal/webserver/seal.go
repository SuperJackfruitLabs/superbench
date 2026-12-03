package webserver

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
)

// maxSealed bounds a sealed value read back from a cookie.
const maxSealed = 4096

// sealer seals cookie values with AES-256-GCM under a key made at start and
// kept only in memory: a restart makes every sealed value unreadable.
type sealer struct{ aead cipher.AEAD }

func newSealer() (sealer, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return sealer{}, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return sealer{}, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return sealer{}, err
	}
	return sealer{aead: aead}, nil
}

// seal encrypts plain for purpose (bound as additional data, so a value
// sealed for one cookie never opens as another) as base64url text.
func (s sealer) seal(purpose string, plain []byte) (string, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(s.aead.Seal(nonce, nonce, plain, []byte(purpose))), nil
}

// open is seal's inverse; ok is false for anything seal did not make for
// purpose with this key.
func (s sealer) open(purpose, text string) ([]byte, bool) {
	if len(text) > maxSealed {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(text)
	n := s.aead.NonceSize()
	if err != nil || len(raw) < n+s.aead.Overhead() {
		return nil, false
	}
	plain, err := s.aead.Open(nil, raw[:n], raw[n:], []byte(purpose))
	return plain, err == nil
}
