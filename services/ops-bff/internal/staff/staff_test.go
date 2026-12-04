package staff

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/h2a26/go/internal/bffkit"
	"github.com/h2a26/go/internal/valkeyx/valkeytest"
)

// testIdP issues RS256 ID tokens for a code whose PKCE challenge it remembers.
type testIdP struct {
	srv              *httptest.Server
	key              *rsa.PrivateKey
	challenge, nonce string
	aud              string
}

func newTestIdP(t *testing.T) *testIdP {
	t.Helper()
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	p := &testIdP{key: key, aud: "ops-console"}
	mux := http.NewServeMux()
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": p.srv.URL, "authorization_endpoint": p.srv.URL + "/authorize",
			"token_endpoint": p.srv.URL + "/token", "jwks_uri": p.srv.URL + "/jwks"})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		b64 := base64.RawURLEncoding
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "RSA", "kid": "r1", "alg": "RS256",
			"n": b64.EncodeToString(key.N.Bytes()), "e": b64.EncodeToString(big.NewInt(int64(key.E)).Bytes())}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if base64.RawURLEncoding.EncodeToString(sum[:]) != p.challenge || r.PostForm.Get("client_id") != "ops-console" {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		tk := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{"iss": p.srv.URL, "sub": "staff-1", "aud": p.aud,
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(), "nonce": p.nonce, "name": "Siti",
			"roles": []string{"safety_agent", "marketing"}})
		tk.Header["kid"] = "r1"
		s, _ := tk.SignedString(key)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "x", "token_type": "Bearer", "id_token": s})
	})
	return p
}

func TestCodeFlowWithPKCE(t *testing.T) {
	p := newTestIdP(t)
	idp := &IdP{Issuer: p.srv.URL, ClientID: "ops-console", RedirectURL: "http://bff/v1/auth/callback"}
	ctx := context.Background()
	verifier := "verifier-0123456789-0123456789-0123456789-0123"
	u, err := idp.AuthURL(ctx, "state-1", "nonce-1", verifier, "safety")
	if err != nil {
		t.Fatal(err)
	}
	q, _ := url.Parse(u)
	if q.Query().Get("code_challenge_method") != "S256" || q.Query().Get("nonce") != "nonce-1" || q.Query().Get("login_hint") != "safety" {
		t.Fatalf("auth url %s", u)
	}
	p.challenge, p.nonce = q.Query().Get("code_challenge"), "nonce-1"
	c, err := idp.Exchange(ctx, "code", verifier, "nonce-1")
	if err != nil || c.Subject != "staff-1" || c.Name != "Siti" || len(c.Roles) != 2 {
		t.Fatalf("exchange: %v %+v", err, c)
	}
	if _, err := idp.Exchange(ctx, "code", "wrong-verifier-0123456789-0123456789-0123456", "nonce-1"); err == nil {
		t.Fatal("a wrong PKCE verifier was accepted")
	}
	if _, err := idp.Exchange(ctx, "code", verifier, "other-nonce"); err == nil {
		t.Fatal("a replayed ID token (other nonce) was accepted")
	}
	p.aud = "another-client"
	if _, err := idp.Exchange(ctx, "code", verifier, "nonce-1"); err == nil {
		t.Fatal("an ID token for another client was accepted")
	}
}

func TestSessionsAndCSRF(t *testing.T) {
	vk := valkeytest.Client(t)
	now := time.Now()
	st := Store{VK: vk, Now: func() time.Time { return now }}
	ctx := context.Background()

	state := Random(16)
	if err := st.PutLogin(ctx, state, Login{Verifier: "v", Nonce: "n", ReturnTo: "/x"}); err != nil {
		t.Fatal(err)
	}
	if l, _ := st.TakeLogin(ctx, state); l == nil || l.ReturnTo != "/x" {
		t.Fatal("login not stored")
	}
	if l, _ := st.TakeLogin(ctx, state); l != nil {
		t.Fatal("a login state worked twice")
	}

	id, sess, err := st.Create(ctx, &IDClaims{RegisteredClaims: jwt.RegisteredClaims{Subject: "staff-1"}, Roles: []string{"safety_agent", "marketing", "safety_agent"}})
	if err != nil || len(sess.Roles) != 1 || sess.Roles[0] != "safety_agent" {
		t.Fatalf("create: %v %+v", err, sess)
	}
	auth := Auth{Store: st}
	req := func(method, csrf string) *http.Request {
		r := httptest.NewRequest(method, "/v1/drivers/x/suspend", nil)
		r.AddCookie(Cookie(id, 60))
		if csrf != "" {
			r.Header.Set("X-CSRF-Token", csrf)
		}
		return r
	}
	typ := func(err error) string {
		if err == nil {
			return ""
		}
		return bffkit.ProblemFrom(domain, err).Type
	}
	const base = "https://errors.ops-bff.rh/"
	if p, err := auth.Authenticate(req("GET", ""), bffkit.Policy{Roles: []string{"safety_agent"}}); err != nil || p.UserID != "staff-1" {
		t.Fatalf("read: %v", err)
	}
	if _, err := auth.Authenticate(req("POST", ""), bffkit.Policy{}); typ(err) != base+"CSRF_TOKEN_INVALID" {
		t.Fatalf("write without csrf: %v", err)
	}
	if _, err := auth.Authenticate(req("POST", "nope"), bffkit.Policy{}); typ(err) != base+"CSRF_TOKEN_INVALID" {
		t.Fatalf("write with a wrong csrf: %v", err)
	}
	if _, err := auth.Authenticate(req("POST", sess.CSRF), bffkit.Policy{Roles: []string{"safety_agent"}}); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := auth.Authenticate(req("GET", ""), bffkit.Policy{Roles: []string{"finance"}}); typ(err) != base+"ROLE_REQUIRED" {
		t.Fatalf("wrong role: %v", err)
	}
	if _, err := auth.Authenticate(httptest.NewRequest("GET", "/v1/me", nil), bffkit.Policy{}); typ(err) != base+"SIGN_IN_REQUIRED" {
		t.Fatalf("no cookie: %v", err)
	}
	// Past the absolute lifetime the session ends, however active it was.
	now = now.Add(AbsoluteTTL)
	if _, err := auth.Authenticate(req("GET", ""), bffkit.Policy{}); typ(err) != base+"SESSION_EXPIRED" {
		t.Fatalf("absolute expiry: %v", err)
	}
	if got, _ := st.Get(ctx, id); got != nil {
		t.Fatal("expired session still stored")
	}
}

func TestCookieIsHostOnlyAndStrict(t *testing.T) {
	c := Cookie("abc", 10).String()
	for _, want := range []string{"__Host-rh_ops=abc", "Path=/", "HttpOnly", "Secure", "SameSite=Strict"} {
		if !contains(c, want) {
			t.Fatalf("%q lacks %q", c, want)
		}
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }
