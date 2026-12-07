// Package webseal seals short values (cookie contents) under a key that
// lives only in memory.
package webseal

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
)

// MaxSealed bounds a sealed value read back from a cookie.
const MaxSealed = 4096

// Sealer seals cookie values with AES-256-GCM under a key made at start and
// kept only in memory: a restart makes every sealed value unreadable.
type Sealer struct{ aead cipher.AEAD }

// New makes a Sealer under a fresh random key.
func New() (Sealer, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return Sealer{}, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return Sealer{}, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return Sealer{}, err
	}
	return Sealer{aead: aead}, nil
}

// Seal encrypts plain for purpose (bound as additional data, so a value
// sealed for one cookie never opens as another) as base64url text.
func (s Sealer) Seal(purpose string, plain []byte) (string, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(s.aead.Seal(nonce, nonce, plain, []byte(purpose))), nil
}

// Open is Seal's inverse; ok is false for anything Seal did not make for
// purpose with this key.
func (s Sealer) Open(purpose, text string) ([]byte, bool) {
	if len(text) > MaxSealed {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(text)
	n := s.aead.NonceSize()
	if err != nil || len(raw) < n+s.aead.Overhead() {
		return nil, false
	}
	plain, err := s.aead.Open(nil, raw[:n], raw[n:], []byte(purpose))
	return plain, err == nil
}
