package bffkit

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/h2a26/go/internal/authn"
)

func signer(t *testing.T) (*ecdsa.PrivateKey, *authn.Verifier) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	jwk, err := authn.PublicJWK("k1", &key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := json.Marshal(authn.JWKS{Keys: []authn.JWK{jwk}})
	return key, &authn.Verifier{Issuer: "https://id.test", Keys: &authn.KeySet{URL: "http://127.0.0.1:1/none", Fallback: doc}}
}

func token(t *testing.T, key *ecdsa.PrivateKey, mod func(*authn.Claims)) string {
	t.Helper()
	now := time.Now()
	c := &authn.Claims{RegisteredClaims: jwt.RegisteredClaims{Issuer: "https://id.test", Subject: "d1",
		IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(10 * time.Minute))},
		Role: "driver", SID: "s1", DeviceID: "dev1", ACR: "otp", DevOK: true, City: "KUL"}
	if mod != nil {
		mod(c)
	}
	tk := jwt.NewWithClaims(jwt.SigningMethodES256, c)
	tk.Header["kid"] = "k1"
	s, err := tk.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTokenAuth(t *testing.T) {
	key, v := signer(t)
	a := TokenAuth{Verifier: v, Role: RoleDriver}
	try := func(tok, device string, pol Policy) (*Principal, string) {
		r := httptest.NewRequest("GET", "/v1/me", nil)
		if tok != "" {
			r.Header.Set("Authorization", "Bearer "+tok)
		}
		r.Header.Set("X-Device-Id", device)
		p, err := a.Authenticate(r, pol)
		if err != nil {
			return nil, ProblemFrom("driver-bff.rh", err).Type
		}
		return p, ""
	}
	if p, typ := try(token(t, key, nil), "dev1", Policy{}); typ != "" || p.UserID != "d1" || p.City != "KUL" || p.Token == "" {
		t.Fatalf("good token: %v %s", p, typ)
	}
	const base = "https://errors.identity.rh/"
	for name, c := range map[string]struct {
		tok, device string
		pol         Policy
		want        string
	}{
		"missing":        {"", "dev1", Policy{}, base + "TOKEN_MISSING"},
		"garbage":        {"abc", "dev1", Policy{}, base + "TOKEN_INVALID"},
		"expired":        {token(t, key, func(c *authn.Claims) { c.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-time.Hour)) }), "dev1", Policy{}, base + "TOKEN_EXPIRED"},
		"rider token":    {token(t, key, func(c *authn.Claims) { c.Role = "rider" }), "dev1", Policy{}, base + "WRONG_APP"},
		"other device":   {token(t, key, nil), "dev2", Policy{}, base + "DEVICE_MISMATCH"},
		"unconfirmed":    {token(t, key, func(c *authn.Claims) { c.DevOK = false }), "dev1", Policy{}, base + "DEVICE_NOT_CONFIRMED"},
		"needs step-up":  {token(t, key, nil), "dev1", Policy{StepUp: true}, base + "STEP_UP_REQUIRED"},
		"unconfirmed ok": {token(t, key, func(c *authn.Claims) { c.DevOK = false }), "dev1", Policy{AllowUnconfirmedDevice: true}, ""},
		"step-up ok":     {token(t, key, func(c *authn.Claims) { c.ACR = "step_up" }), "dev1", Policy{StepUp: true}, ""},
	} {
		if _, typ := try(c.tok, c.device, c.pol); typ != c.want {
			t.Errorf("%s: got %q, want %q", name, typ, c.want)
		}
	}
	// The status of a refusal matters to the app: 401 signs out or refreshes, 403 does not.
	r := httptest.NewRequest("GET", "/v1/me", nil)
	r.Header.Set("Authorization", "Bearer "+token(t, key, func(c *authn.Claims) { c.DevOK = false }))
	if _, err := a.Authenticate(r, Policy{}); ProblemFrom("x", err).Status != http.StatusForbidden {
		t.Fatal("unconfirmed device must be 403")
	}
}
