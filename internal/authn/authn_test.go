package authn

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/h2a26/go/internal/apperr"
)

var now = time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)

type fixture struct {
	key     *ecdsa.PrivateKey
	kid     string
	fetches atomic.Int32
	srv     *httptest.Server
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{kid: "k1"}
	f.key, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f.fetches.Add(1)
		jwk, _ := PublicJWK(f.kid, &f.key.PublicKey)
		_ = json.NewEncoder(w).Encode(JWKS{Keys: []JWK{jwk}})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fixture) token(t *testing.T, iat time.Time, ttl time.Duration, mutate ...func(*jwt.Token)) string {
	c := Claims{RegisteredClaims: jwt.RegisteredClaims{Issuer: "https://auth.test", Subject: "u1",
		IssuedAt: jwt.NewNumericDate(iat), ExpiresAt: jwt.NewNumericDate(iat.Add(ttl)), ID: "j1"},
		Role: "driver", SID: "s1", DeviceID: "d1", ACR: "otp", DevOK: true, TV: 1}
	tok := jwt.NewWithClaims(jwt.SigningMethodES256, c)
	tok.Header["kid"] = f.kid
	for _, m := range mutate {
		m(tok)
	}
	s, err := tok.SignedString(f.key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type denyAt time.Time

func (d denyAt) RevokedAt(context.Context, string, string) (time.Time, error) {
	return time.Time(d), nil
}

func (f *fixture) verifier(grace time.Duration, deny DenyList) *Verifier {
	return &Verifier{Issuer: "https://auth.test", Keys: &KeySet{URL: f.srv.URL}, Deny: deny,
		Grace: func() time.Duration { return grace }, Now: func() time.Time { return now }}
}

func TestVerify(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	v := f.verifier(0, nil)
	c, err := v.Verify(ctx, f.token(t, now.Add(-time.Minute), 15*time.Minute), false)
	if err != nil || c.Subject != "u1" || c.SID != "s1" || !c.DevOK || c.Role != "driver" {
		t.Fatalf("%v %+v", err, c)
	}
	// Expired beyond the 60 s leeway.
	expired := f.token(t, now.Add(-20*time.Minute), 15*time.Minute)
	if _, err := v.Verify(ctx, expired, false); apperr.ReasonOf(err) != ReasonTokenExpired || apperr.KindOf(err) != apperr.Unauthenticated {
		t.Fatalf("expired: %v", err)
	}
	// Incident grace accepts it for ordinary calls only.
	g := f.verifier(2*time.Hour, nil)
	if _, err := g.Verify(ctx, expired, false); err != nil {
		t.Fatalf("grace: %v", err)
	}
	if _, err := g.Verify(ctx, expired, true); apperr.ReasonOf(err) != ReasonTokenExpired {
		t.Fatalf("sensitive call under grace: %v", err)
	}
	// Wrong issuer, tampered payload, alg none.
	bad := []string{
		f.token(t, now, time.Minute, func(tk *jwt.Token) { c := tk.Claims.(Claims); c.Issuer = "x"; tk.Claims = c }),
		f.token(t, now, time.Minute)[:40] + "x" + f.token(t, now, time.Minute)[41:],
	}
	none, _ := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{"iss": "https://auth.test", "sub": "u1", "sid": "s1",
		"exp": now.Add(time.Hour).Unix(), "iat": now.Unix()}).SignedString(jwt.UnsafeAllowNoneSignatureType)
	bad = append(bad, none)
	for i, b := range bad {
		if _, err := v.Verify(ctx, b, false); apperr.ReasonOf(err) != ReasonTokenInvalid {
			t.Fatalf("bad token %d accepted: %v", i, err)
		}
	}
}

func TestDenyList(t *testing.T) {
	f := newFixture(t)
	v := f.verifier(0, denyAt(now.Add(-5*time.Minute)))
	if _, err := v.Verify(context.Background(), f.token(t, now.Add(-10*time.Minute), 15*time.Minute), false); apperr.ReasonOf(err) != ReasonSessionRevoked {
		t.Fatalf("token issued before revocation: %v", err)
	}
	// A sign-in after the revocation works.
	if _, err := v.Verify(context.Background(), f.token(t, now.Add(-time.Minute), 15*time.Minute), false); err != nil {
		t.Fatal(err)
	}
}

func TestKeyRotationRefetchesOnUnknownKid(t *testing.T) {
	f := newFixture(t)
	v := f.verifier(0, nil)
	if _, err := v.Verify(context.Background(), f.token(t, now, time.Minute), false); err != nil {
		t.Fatal(err)
	}
	f.key, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	f.kid = "k2"
	v.Keys.Invalidate() // the once-a-minute limit would otherwise hold the refetch back in this fast test
	if _, err := v.Verify(context.Background(), f.token(t, now, time.Minute), false); err != nil {
		t.Fatalf("rotated key: %v", err)
	}
	if f.fetches.Load() != 2 {
		t.Fatalf("fetches %d", f.fetches.Load())
	}
}

func TestFallbackJWKSWhenFetchFails(t *testing.T) {
	f := newFixture(t)
	jwk, _ := PublicJWK(f.kid, &f.key.PublicKey)
	fb, _ := json.Marshal(JWKS{Keys: []JWK{jwk}})
	v := &Verifier{Issuer: "https://auth.test", Keys: &KeySet{URL: "http://127.0.0.1:1/none", Fallback: fb}, Now: func() time.Time { return now }}
	if _, err := v.Verify(context.Background(), f.token(t, now, time.Minute), false); err != nil {
		t.Fatalf("fallback: %v", err)
	}
}

// Before any key was read the answer is "not now", never "bad token": the apps would sign
// everyone out. A request that ends does not stop the read the others wait for.
func TestNoKeysYet(t *testing.T) {
	f := newFixture(t)
	up := f.srv.URL
	v := f.verifier(0, nil)
	v.Keys.URL = "http://127.0.0.1:1/jwks"
	tok := f.token(t, now.Add(-time.Minute), 15*time.Minute)
	if _, err := v.Verify(context.Background(), tok, false); apperr.KindOf(err) != apperr.Unavailable || apperr.ReasonOf(err) != ReasonKeysUnavailable {
		t.Fatalf("no keys: %v", err)
	}
	v.Keys.URL = up
	time.Sleep(1100 * time.Millisecond) // tried again every second
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := v.Verify(gone, tok, false); err != nil {
		t.Fatalf("the caller hung up: %v", err)
	}
	if f.fetches.Load() != 1 {
		t.Fatalf("%d fetches", f.fetches.Load())
	}
}

// With a known key a refresh never makes a request wait.
func TestARefreshIsInTheBackground(t *testing.T) {
	f := newFixture(t)
	v := f.verifier(0, nil)
	tok := f.token(t, now.Add(-time.Minute), 15*time.Minute)
	if _, err := v.Verify(context.Background(), tok, false); err != nil {
		t.Fatal(err)
	}
	slow := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-slow }))
	defer srv.Close()
	defer close(slow)
	v.Keys.URL = srv.URL
	v.Keys.Invalidate()
	t0 := time.Now()
	if _, err := v.Verify(context.Background(), tok, false); err != nil || time.Since(t0) > time.Second {
		t.Fatalf("%v after %s", err, time.Since(t0))
	}
}
