// Package fieldcrypt is field-level encryption and blind indexes for personal data
// (P0/P1 in the data classification). Production uses KMS envelope encryption and peppers
// from Secrets Manager; Local derives every key from one secret per service, for local
// development and tests only.
package fieldcrypt

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"sync"
)

// Local seals and indexes with keys derived from one secret.
type Local struct {
	label  string
	secret []byte
	aead   cipher.AEAD
	keys   sync.Map // purpose → []byte
}

// NewLocal derives the keys for service from secret (at least 32 bytes). Keys are
// labelled "rh-<service>/<purpose>", so services sharing a secret still get distinct keys.
func NewLocal(service string, secret []byte) (*Local, error) {
	if len(secret) < 32 {
		return nil, errors.New("fieldcrypt: secret must be at least 32 bytes")
	}
	l := &Local{label: "rh-" + service + "/", secret: secret}
	block, err := aes.NewCipher(l.key("seal"))
	if err != nil {
		return nil, err
	}
	if l.aead, err = cipher.NewGCM(block); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *Local) key(purpose string) []byte {
	if k, ok := l.keys.Load(purpose); ok {
		return k.([]byte)
	}
	k, err := hkdf.Key(sha256.New, l.secret, nil, l.label+purpose, 32)
	if err != nil {
		panic(err) // only on an invalid length, which is fixed here
	}
	l.keys.Store(purpose, k)
	return k
}

// Index is a keyed hash of parts for purpose (a blind index, or an OTP MAC): equal inputs
// give equal outputs, and without the key nothing can be learnt or brute-forced from it.
func (l *Local) Index(purpose string, parts ...string) []byte {
	m := hmac.New(sha256.New, l.key(purpose))
	for _, p := range parts {
		m.Write([]byte(p))
		m.Write([]byte{0})
	}
	return m.Sum(nil)
}

// Seal encrypts plain with AES-256-GCM bound to aad: nonce ‖ ciphertext.
func (l *Local) Seal(plain []byte, aad string) ([]byte, error) {
	n := l.aead.NonceSize()
	nonce := make([]byte, n, n+len(plain)+l.aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return l.aead.Seal(nonce, nonce, plain, []byte(aad)), nil
}

// Open decrypts a Seal output with the same aad.
func (l *Local) Open(sealed []byte, aad string) ([]byte, error) {
	n := l.aead.NonceSize()
	if len(sealed) < n {
		return nil, errors.New("fieldcrypt: sealed value too short")
	}
	return l.aead.Open(nil, sealed[:n], sealed[n:], []byte(aad))
}
