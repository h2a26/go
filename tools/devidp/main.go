// Command devidp is a stand-in OIDC identity provider for running ops-bff locally: pick a
// staff user (and so their console roles) and it signs you in with the authorisation-code
// flow and PKCE, as the company IdP does. Not for any shared environment: it has no
// passwords and no MFA.
//
//	devidp [-addr :8400] [-issuer http://localhost:8400] [-client ops-console] [-redirect http://localhost:8300/v1/auth/callback]
//
// Sign in from a browser at http://localhost:8300/v1/auth/login, or without a browser with
// login_hint=<user> (e.g. safety), which skips the picker.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"flag"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/h2a26/go/internal/authn"
)

// user is a pretend staff member; the subject is stable across restarts.
type user struct {
	Login, Name string
	Roles       []string
}

var users = []user{
	{"cs1", "CS agent (L1)", []string{"cs_l1"}},
	{"cs2", "CS agent (L2)", []string{"cs_l2"}},
	{"reviewer", "Onboarding reviewer", []string{"onboarding_reviewer"}},
	{"safety", "Safety agent", []string{"safety_agent"}},
	{"safetylead", "Safety lead", []string{"safety_lead"}},
	{"finance", "Finance", []string{"finance"}},
	{"finance2", "Second finance (four-eyes approvals)", []string{"finance"}},
	{"cityops", "City ops manager", []string{"city_ops"}},
	{"admin", "Admin", []string{"admin"}},
	{"admin2", "Second admin (four-eyes approvals)", []string{"admin"}},
	{"lead", "Shift lead (safety + onboarding)", []string{"safety_agent", "onboarding_reviewer"}},
	{"nobody", "No console role", []string{"marketing"}},
}

var ns = uuid.MustParse("6f1d8f0e-7d7c-4b59-9a59-2d1c0a6b2e11")

func (u user) sub() string   { return uuid.NewSHA1(ns, []byte(u.Login)).String() }
func (u user) email() string { return u.Login + "@staff.example" }

type grant struct {
	user                        user
	client, redirect, challenge string
	nonce                       string
	expires                     time.Time
}

type idp struct {
	issuer, client string
	redirects      []string
	key            *ecdsa.PrivateKey
	kid            string

	mu     sync.Mutex
	grants map[string]grant
}

func main() {
	addr := flag.String("addr", ":8400", "listen address")
	issuer := flag.String("issuer", "http://localhost:8400", "issuer (this server's origin)")
	client := flag.String("client", "ops-console", "the one client ID accepted")
	redirect := flag.String("redirect", "http://localhost:8300/v1/auth/callback", "allowed redirect URI")
	flag.Parse()
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		slog.Error("key", "error", err)
		os.Exit(1)
	}
	p := &idp{issuer: *issuer, client: *client, redirects: []string{*redirect}, key: key, kid: uuid.NewString()[:8],
		grants: map[string]grant{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", p.discovery)
	mux.HandleFunc("GET /jwks", p.jwks)
	mux.HandleFunc("GET /authorize", p.authorize)
	mux.HandleFunc("POST /authorize", p.authorize)
	mux.HandleFunc("POST /token", p.token)
	slog.Info("devidp serving", "addr", *addr, "issuer", *issuer, "client", *client)
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		slog.Error("devidp exited", "error", err)
		os.Exit(1)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (p *idp) discovery(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer": p.issuer, "authorization_endpoint": p.issuer + "/authorize", "token_endpoint": p.issuer + "/token",
		"jwks_uri": p.issuer + "/jwks", "response_types_supported": []string{"code"},
		"subject_types_supported": []string{"public"}, "id_token_signing_alg_values_supported": []string{"ES256"},
		"code_challenge_methods_supported": []string{"S256"}, "token_endpoint_auth_methods_supported": []string{"none"},
		"scopes_supported": []string{"openid", "email", "profile"},
	})
}

func (p *idp) jwks(w http.ResponseWriter, _ *http.Request) {
	k, err := authn.PublicJWK(p.kid, &p.key.PublicKey)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, authn.JWKS{Keys: []authn.JWK{k}})
}

var picker = template.Must(template.New("p").Parse(`<!doctype html><title>devidp</title>
<style>body{font:15px system-ui;margin:3em auto;max-width:34em}button{display:block;width:100%;margin:.4em 0;padding:.6em;text-align:left}</style>
<h1>Sign in to the ops console</h1><p>Local stand-in for the company IdP. Pick who you are:</p>
<form method="post">{{range $k, $v := .Query}}{{range $v}}<input type="hidden" name="{{$k}}" value="{{.}}">{{end}}{{end}}
{{range .Users}}<button name="user" value="{{.Login}}">{{.Name}} <small>({{range $i, $r := .Roles}}{{if $i}}, {{end}}{{$r}}{{end}})</small></button>{{end}}
</form>`))

// authorize checks the client and PKCE parameters, then shows the picker or, with a user
// (login_hint or the form), redirects back with a code.
func (p *idp) authorize(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	q := r.Form
	redirect := q.Get("redirect_uri")
	if q.Get("client_id") != p.client || !slices.Contains(p.redirects, redirect) {
		http.Error(w, "unknown client or redirect_uri", http.StatusBadRequest) // never redirect to an unknown URI
		return
	}
	back := func(v url.Values) {
		v.Set("state", q.Get("state"))
		http.Redirect(w, r, redirect+"?"+v.Encode(), http.StatusFound)
	}
	if q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("nonce") == "" {
		back(url.Values{"error": {"invalid_request"}, "error_description": {"code flow with S256 PKCE and a nonce is required"}})
		return
	}
	login := q.Get("user")
	if login == "" {
		login = q.Get("login_hint")
	}
	i := slices.IndexFunc(users, func(u user) bool { return u.Login == login })
	if i < 0 {
		if r.Method == http.MethodPost || login != "" {
			back(url.Values{"error": {"access_denied"}})
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = picker.Execute(w, map[string]any{"Query": q, "Users": users})
		return
	}
	code := base64.RawURLEncoding.EncodeToString(randBytes(32))
	p.mu.Lock()
	p.grants[code] = grant{user: users[i], client: p.client, redirect: redirect, challenge: q.Get("code_challenge"),
		nonce: q.Get("nonce"), expires: time.Now().Add(time.Minute)}
	p.mu.Unlock()
	slog.Info("code issued", "user", users[i].Login)
	back(url.Values{"code": {code}})
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func (p *idp) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	f := r.PostForm
	p.mu.Lock()
	g, ok := p.grants[f.Get("code")]
	delete(p.grants, f.Get("code")) // one use, right or wrong
	p.mu.Unlock()
	sum := sha256.Sum256([]byte(f.Get("code_verifier")))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	switch {
	case f.Get("grant_type") != "authorization_code":
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
		return
	case !ok || time.Now().After(g.expires) || f.Get("client_id") != g.client || f.Get("redirect_uri") != g.redirect:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
		return
	case subtle.ConstantTimeCompare([]byte(challenge), []byte(g.challenge)) != 1:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "PKCE verifier mismatch"})
		return
	}
	now := time.Now()
	t := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"iss": p.issuer, "sub": g.user.sub(), "aud": g.client, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
		"nonce": g.nonce, "email": g.user.email(), "name": g.user.Name, "roles": g.user.Roles, "acr": "mfa",
	})
	t.Header["kid"] = p.kid
	idToken, err := t.SignedString(p.key)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return
	}
	slog.Info("tokens issued", "user", g.user.Login)
	writeJSON(w, http.StatusOK, map[string]any{"access_token": base64.RawURLEncoding.EncodeToString(randBytes(32)),
		"token_type": "Bearer", "expires_in": 300, "id_token": idToken})
}
