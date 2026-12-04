package testjwt

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestMintVerify(t *testing.T) {
	k, err := Generate("spike-1")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "k.pem")
	if err := k.WritePEM(path); err != nil {
		t.Fatal(err)
	}
	k2, err := ReadPEM(path)
	if err != nil || k2.Kid != "spike-1" {
		t.Fatal(err)
	}
	now := time.Now()
	tok, err := k2.Mint(Claims{Sub: "u1", Role: "driver"}, 15*time.Minute, now)
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewVerifier(JWKS{Keys: []JWK{k.Public()}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := v.Verify(tok)
	if err != nil || c.Sub != "u1" || c.Role != "driver" {
		t.Fatal(c, err)
	}
	if _, err := v.Verify(tok[:len(tok)-2] + "AA"); !errors.Is(err, ErrSignature) && !errors.Is(err, ErrMalformed) {
		t.Fatal("tampered token accepted", err)
	}
	v.Now = func() time.Time { return now.Add(16 * time.Minute) }
	if _, err := v.Verify(tok); !errors.Is(err, ErrExpired) {
		t.Fatal(err)
	}
	other, _ := Generate("spike-1")
	bad, _ := other.Mint(Claims{Sub: "u1"}, time.Minute, now)
	v.Now = time.Now
	if _, err := v.Verify(bad); !errors.Is(err, ErrSignature) {
		t.Fatal("token from another key accepted")
	}
}
