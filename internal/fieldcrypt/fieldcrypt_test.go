package fieldcrypt

import (
	"bytes"
	"testing"
)

func TestSealIndex(t *testing.T) {
	secret := bytes.Repeat([]byte{7}, 32)
	a, _ := NewLocal("a", secret)
	b, _ := NewLocal("b", secret)
	s, err := a.Seal([]byte("900101-14-5678"), "ic")
	if err != nil {
		t.Fatal(err)
	}
	if p, err := a.Open(s, "ic"); err != nil || string(p) != "900101-14-5678" {
		t.Fatalf("open: %q %v", p, err)
	}
	if _, err := a.Open(s, "name"); err == nil {
		t.Fatal("opened with the wrong aad")
	}
	if _, err := b.Open(s, "ic"); err == nil {
		t.Fatal("another service opened it")
	}
	if !bytes.Equal(a.Index("ic", "x"), a.Index("ic", "x")) || bytes.Equal(a.Index("ic", "x"), b.Index("ic", "x")) ||
		bytes.Equal(a.Index("ic", "x"), a.Index("phone", "x")) || bytes.Equal(a.Index("p", "ab", "c"), a.Index("p", "a", "bc")) {
		t.Fatal("index keys not separated")
	}
	if _, err := NewLocal("a", secret[:16]); err == nil {
		t.Fatal("short secret accepted")
	}
}
