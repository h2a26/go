package domain

import (
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/h2a26/go/internal/apperr"
)

func TestNormalizePhone(t *testing.T) {
	ok := map[string]string{
		"012-345 6789": "+60123456789", "+60 12-345 6789": "+60123456789", "60123456789": "+60123456789",
		"011-2345 6789": "+601123456789", "0198765432": "+60198765432",
	}
	for in, want := range ok {
		if got, err := NormalizePhone(in); err != nil || got != want {
			t.Errorf("%q → %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"03-2345 6789", "1300-88-1234", "+65 9123 4567", "012-345 678", "012-3456 78901", "012x3456789", "", "+6012-345 67890"} {
		if _, err := NormalizePhone(in); apperr.ReasonOf(err) != ReasonPhoneNotAllowed {
			t.Errorf("%q accepted: %v", in, err)
		}
	}
}

func TestOTPAnswers(t *testing.T) {
	p := DefaultParams()
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	c := Challenge{DeviceID: "d1", ExpiresAt: now.Add(time.Minute)}
	if c.Answer(true, "d1", p, now) != OTPAccepted || c.Answer(true, "d2", p, now) != OTPWrong {
		t.Fatal("a right code from another device must not sign in")
	}
	c.Attempts = p.OTPAttempts - 1
	if c.Answer(false, "d1", p, now) != OTPWrongAndLock {
		t.Fatal("fifth wrong answer must lock")
	}
	if c.Answer(true, "d1", p, now.Add(time.Minute)) != OTPExpired {
		t.Fatal("expired challenge accepted")
	}
}

// TestRefreshFamilyProperties drives a family with random presentations of its current
// token, old tokens, other devices, retries and revocation, and checks the TSD §5.3 rules:
// at most one unused token at a time, a replayed used token without a cached answer is
// reuse and kills the family for good, and nothing rotates after revocation or expiry.
func TestRefreshFamilyProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
		f := Family{ID: "f", DeviceID: "d1", CreatedAt: now, ExpiresAt: now.Add(60 * 24 * time.Hour)}
		tokens := []Refresh{{Hash: []byte{0}, IssuedAt: now, ExpiresAt: f.ExpiresAt}}
		for range rapid.IntRange(1, 50).Draw(rt, "steps") {
			now = now.Add(time.Duration(rapid.IntRange(0, 5*24*3600).Draw(rt, "advance_s")) * time.Second)
			i := rapid.IntRange(0, len(tokens)-1).Draw(rt, "token")
			dev := rapid.SampledFrom([]string{"d1", "d1", "d1", "d2"}).Draw(rt, "device")
			cached := rapid.Bool().Draw(rt, "cached") && i == len(tokens)-2 // only the last rotation can be cached
			if rapid.IntRange(0, 20).Draw(rt, "revoke") == 0 && f.RevokedAt.IsZero() {
				f.RevokedAt = now
			}
			d := DecideRefresh(tokens[i], f, dev, cached, now)
			switch d {
			case Rotate:
				if i != len(tokens)-1 || !tokens[i].UsedAt.IsZero() || dev != f.DeviceID || !f.RevokedAt.IsZero() || !now.Before(f.ExpiresAt) {
					rt.Fatalf("rotated token %d of %d (dev %s) in a family revoked=%v", i, len(tokens), dev, f.RevokedAt)
				}
				tokens[i].UsedAt = now
				tokens = append(tokens, Refresh{Hash: []byte{byte(len(tokens))}, IssuedAt: now, ExpiresAt: f.ExpiresAt})
			case Reuse:
				if !f.RevokedAt.IsZero() {
					rt.Fatal("reuse reported for a revoked family")
				}
				f.RevokedAt = now
			case ReplayRetry:
				if tokens[i].UsedAt.IsZero() || !cached || dev != f.DeviceID {
					rt.Fatal("retry answered for an unused token or another device")
				}
			case Revoked:
				if f.RevokedAt.IsZero() {
					rt.Fatal("revoked without revocation")
				}
			}
			unused := 0
			for _, tk := range tokens {
				if tk.UsedAt.IsZero() {
					unused++
				}
			}
			if unused != 1 {
				rt.Fatalf("%d unused tokens", unused)
			}
		}
	})
}

func TestLimitKeys(t *testing.T) {
	for in, want := range map[string]string{"203.0.113.77": "203.0.113.0/24", "::ffff:203.0.113.9": "203.0.113.0/24",
		"2001:db8:1:2::5": "2001:db8:1::/48", "": "", "nonsense": ""} {
		if got := IPNetwork(in); got != want {
			t.Errorf("IPNetwork(%q) = %q, want %q", in, got, want)
		}
	}
	if got := NumberPrefix("+60123456789"); got != "601234" {
		t.Errorf("prefix %q", got)
	}
}
