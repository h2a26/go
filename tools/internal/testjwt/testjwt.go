// Package testjwt mints and verifies ES256 access tokens shaped like identity's
// (identity TSD §3) for load tests. Test keys only: never load a production key here.
package testjwt

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"
	"time"
)

// Issuer marks spike tokens so they can never be mistaken for real ones.
const Issuer = "https://auth.spike.invalid"

// Claims are the access-token claims the gateway reads.
type Claims struct {
	Iss      string `json:"iss"`
	Sub      string `json:"sub"`
	Role     string `json:"role"`
	Sid      string `json:"sid"`
	DeviceID string `json:"device_id"`
	City     string `json:"city"`
	Iat      int64  `json:"iat"`
	Exp      int64  `json:"exp"`
	Jti      string `json:"jti"`
	Tv       int    `json:"tv"`
}

// Key is a test signing key with its key ID.
type Key struct {
	Kid  string
	Priv *ecdsa.PrivateKey
}

// Generate makes a new P-256 key.
func Generate(kid string) (*Key, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Key{Kid: kid, Priv: k}, nil
}

// WritePEM stores the private key (PKCS#8) with the kid in a PEM header.
func (k *Key) WritePEM(path string) error {
	der, err := x509.MarshalPKCS8PrivateKey(k.Priv)
	if err != nil {
		return err
	}
	b := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Headers: map[string]string{"kid": k.Kid}, Bytes: der})
	return os.WriteFile(path, b, 0o600)
}

// ReadPEM loads a key written by WritePEM.
func ReadPEM(path string) (*Key, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, errors.New("testjwt: no PEM block")
	}
	p, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	ec, ok := p.(*ecdsa.PrivateKey)
	if !ok || ec.Curve != elliptic.P256() {
		return nil, errors.New("testjwt: want a P-256 key")
	}
	return &Key{Kid: blk.Headers["kid"], Priv: ec}, nil
}

var b64 = base64.RawURLEncoding

// Mint signs claims. Iss, Iat and Exp are filled in when empty.
func (k *Key) Mint(c Claims, ttl time.Duration, now time.Time) (string, error) {
	if c.Iss == "" {
		c.Iss = Issuer
	}
	if c.Iat == 0 {
		c.Iat = now.Unix()
	}
	if c.Exp == 0 {
		c.Exp = now.Add(ttl).Unix()
	}
	h, _ := json.Marshal(map[string]string{"alg": "ES256", "typ": "JWT", "kid": k.Kid})
	p, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	signing := b64.EncodeToString(h) + "." + b64.EncodeToString(p)
	sum := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, k.Priv, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signing + "." + b64.EncodeToString(sig), nil
}

// JWK is a public key in JWKS form.
type JWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	Use string `json:"use"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// JWKS is a key set.
type JWKS struct {
	Keys []JWK `json:"keys"`
}

// Public returns the key's JWK.
func (k *Key) Public() JWK {
	x, y := make([]byte, 32), make([]byte, 32)
	k.Priv.X.FillBytes(x)
	k.Priv.Y.FillBytes(y)
	return JWK{Kty: "EC", Crv: "P-256", Kid: k.Kid, Alg: "ES256", Use: "sig", X: b64.EncodeToString(x), Y: b64.EncodeToString(y)}
}

// Verifier checks tokens against a JWKS.
type Verifier struct {
	keys map[string]*ecdsa.PublicKey
	Now  func() time.Time
}

// NewVerifier builds a verifier from a key set.
func NewVerifier(set JWKS) (*Verifier, error) {
	v := &Verifier{keys: map[string]*ecdsa.PublicKey{}, Now: time.Now}
	for _, j := range set.Keys {
		if j.Kty != "EC" || j.Crv != "P-256" {
			continue
		}
		x, err1 := b64.DecodeString(j.X)
		y, err2 := b64.DecodeString(j.Y)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("testjwt: bad key %s", j.Kid)
		}
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...))
		if err != nil {
			return nil, fmt.Errorf("testjwt: bad key %s: %w", j.Kid, err)
		}
		v.keys[j.Kid] = pub
	}
	if len(v.keys) == 0 {
		return nil, errors.New("testjwt: no usable keys")
	}
	return v, nil
}

// Errors returned by Verify.
var (
	ErrMalformed = errors.New("testjwt: malformed token")
	ErrSignature = errors.New("testjwt: bad signature")
	ErrExpired   = errors.New("testjwt: expired")
)

// Verify checks signature, issuer and expiry and returns the claims.
func (v *Verifier) Verify(tok string) (*Claims, error) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return nil, ErrMalformed
	}
	hb, err := b64.DecodeString(parts[0])
	if err != nil {
		return nil, ErrMalformed
	}
	var h struct{ Alg, Kid string }
	if json.Unmarshal(hb, &h) != nil || h.Alg != "ES256" {
		return nil, ErrMalformed
	}
	pub, ok := v.keys[h.Kid]
	if !ok {
		return nil, ErrSignature
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return nil, ErrMalformed
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(pub, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return nil, ErrSignature
	}
	pb, err := b64.DecodeString(parts[1])
	if err != nil {
		return nil, ErrMalformed
	}
	var c Claims
	if err := json.Unmarshal(pb, &c); err != nil {
		return nil, ErrMalformed
	}
	if c.Iss != Issuer {
		return nil, ErrSignature
	}
	if v.Now().Unix() >= c.Exp {
		return nil, ErrExpired
	}
	return &c, nil
}
