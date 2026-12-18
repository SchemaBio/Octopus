// Package secure provides authenticated application-layer encryption (AES-256-GCM)
// for sensitive AI payloads, evidence snapshots, audit trails, and provider credentials.
package secure

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"strings"
)

const (
	// Prefix tags ciphertexts produced by Cipher.Seal.
	Prefix = "enc1:"
	// DefaultSentinelPlain and DefaultSentinelBinding preserve compatibility with
	// SepiLens v2 encrypted stores during in-place upgrades and SQLite migration.
	DefaultSentinelPlain   = "sepilens-encryption-v1"
	DefaultSentinelBinding = "sepilens:master-key"
)

// Cipher uses an operator-managed 32-byte key. Associated data binds each
// ciphertext to its tenant and record identity to prevent cross-record substitution.
type Cipher struct {
	aead cipher.AEAD
}

// GenerateKey returns a cryptographically random base64-encoded 32-byte master key.
func GenerateKey() (string, error) {
	raw := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, raw); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

// New constructs a Cipher from a base64-encoded 32-byte AES-256 key.
func New(base64Key string) (*Cipher, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(base64Key))
	if err != nil || len(b) != 32 {
		return nil, errors.New("master key must be base64-encoded 32 bytes")
	}
	block, err := aes.NewCipher(b)
	if err != nil {
		return nil, err
	}
	a, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Cipher{aead: a}, nil
}

// Seal encrypts plain with AES-256-GCM bound to associated data binding.
func (c *Cipher) Seal(plain, binding string) (string, error) {
	if c == nil {
		return "", errors.New("encryption is not configured")
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := c.aead.Seal(nonce, nonce, []byte(plain), []byte(binding))
	return Prefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// Open decrypts and authenticates an enc1: ciphertext against associated data binding.
func (c *Cipher) Open(value, binding string) (string, error) {
	if c == nil || !strings.HasPrefix(value, Prefix) {
		return "", errors.New("encrypted record required")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, Prefix))
	if err != nil || len(raw) < c.aead.NonceSize() {
		return "", errors.New("invalid encrypted record")
	}
	n := c.aead.NonceSize()
	plain, err := c.aead.Open(nil, raw[:n], raw[n:], []byte(binding))
	if err != nil {
		return "", errors.New("record authentication failed")
	}
	return string(plain), nil
}
