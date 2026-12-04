// Package signing holds the quote-signing private key (pricing TSD §5.2). In production
// the Ed25519 key is generated offline, envelope-encrypted with KMS and decrypted into
// memory at start; locally it comes from a seed in the environment, or is made at start.
// The private key never leaves this process.
package signing

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// Signer signs with one key.
type Signer struct {
	kid  string
	priv ed25519.PrivateKey
}

// FromSeed returns a signer for a 32-byte Ed25519 seed.
func FromSeed(seed []byte) (*Signer, error) {
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("signing: seed must be %d bytes, got %d", ed25519.SeedSize, len(seed))
	}
	return newSigner(ed25519.NewKeyFromSeed(seed)), nil
}

// Generate returns a signer for a new random key.
func Generate() (*Signer, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return newSigner(priv), nil
}

func newSigner(priv ed25519.PrivateKey) *Signer {
	return &Signer{kid: KidOf(priv.Public().(ed25519.PublicKey)), priv: priv}
}

// KidOf names a public key: a prefix of its SHA-256, so a kid always means one key.
func KidOf(pub ed25519.PublicKey) string {
	h := sha256.Sum256(pub)
	return "q-" + hex.EncodeToString(h[:6])
}

// Kid implements app.Signer.
func (s *Signer) Kid() string { return s.kid }

// Sign implements app.Signer.
func (s *Signer) Sign(msg []byte) []byte { return ed25519.Sign(s.priv, msg) }

// Public returns the public key.
func (s *Signer) Public() ed25519.PublicKey { return s.priv.Public().(ed25519.PublicKey) }
