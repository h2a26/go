// Package staff signs staff in through the company IdP (OIDC authorisation code with PKCE)
// and keeps their sessions in valkey-edge (BFF TSD §5.5).
package staff

import (
	"context"
	"crypto/ecdsa"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/oauth2"

	"github.com/h2a26/go/internal/authn"
)

// IdP is the OIDC provider: discovery, the authorisation-code exchange and ID-token checks.
type IdP struct {
	Issuer       string
	ClientID     string
	ClientSecret string // empty for a public client (PKCE only)
	RedirectURL  string
	HTTP         *http.Client

	mu      sync.Mutex
	meta    *discovery
	keys    map[string]any
	fetched time.Time
}

type discovery struct {
	Issuer   string `json:"issuer"`
	AuthURL  string `json:"authorization_endpoint"`
	TokenURL string `json:"token_endpoint"`
	JWKSURL  string `json:"jwks_uri"`
}

// IDClaims are the ID-token claims ops-bff uses.
type IDClaims struct {
	jwt.RegisteredClaims
	Email string   `json:"email"`
	Name  string   `json:"name"`
	Roles []string `json:"roles"`
	Nonce string   `json:"nonce"`
	ACR   string   `json:"acr"`
}

func (p *IdP) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return &http.Client{Timeout: 5 * time.Second}
}

// discover reads the provider metadata once; a failure is retried on the next sign-in.
func (p *IdP) discover(ctx context.Context) (*discovery, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.meta != nil {
		return p.meta, nil
	}
	var d discovery
	if err := p.getJSON(ctx, p.Issuer+"/.well-known/openid-configuration", &d); err != nil {
		return nil, fmt.Errorf("idp discovery: %w", err)
	}
	if d.Issuer != p.Issuer || d.AuthURL == "" || d.TokenURL == "" || d.JWKSURL == "" {
		return nil, errors.New("idp discovery: incomplete or foreign metadata")
	}
	p.meta = &d
	return p.meta, nil
}

func (p *IdP) getJSON(ctx context.Context, url string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	res, err := p.client().Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, res.Status)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(v)
}

func (p *IdP) config(ctx context.Context) (*oauth2.Config, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return nil, err
	}
	return &oauth2.Config{ClientID: p.ClientID, ClientSecret: p.ClientSecret, RedirectURL: p.RedirectURL,
		Scopes:   []string{"openid", "email", "profile"},
		Endpoint: oauth2.Endpoint{AuthURL: d.AuthURL, TokenURL: d.TokenURL, AuthStyle: oauth2.AuthStyleInParams}}, nil
}

// AuthURL is where the browser goes to sign in.
func (p *IdP) AuthURL(ctx context.Context, state, nonce, verifier, loginHint string) (string, error) {
	c, err := p.config(ctx)
	if err != nil {
		return "", err
	}
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(verifier), oauth2.SetAuthURLParam("nonce", nonce)}
	if loginHint != "" {
		opts = append(opts, oauth2.SetAuthURLParam("login_hint", loginHint))
	}
	return c.AuthCodeURL(state, opts...), nil
}

// Exchange redeems the code and verifies the ID token against nonce.
func (p *IdP) Exchange(ctx context.Context, code, verifier, nonce string) (*IDClaims, error) {
	c, err := p.config(ctx)
	if err != nil {
		return nil, err
	}
	tok, err := c.Exchange(context.WithValue(ctx, oauth2.HTTPClient, p.client()), code, oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, fmt.Errorf("code exchange: %w", err)
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return nil, errors.New("token response without id_token")
	}
	return p.verify(ctx, raw, nonce)
}

func (p *IdP) verify(ctx context.Context, raw, nonce string) (*IDClaims, error) {
	cl := &IDClaims{}
	_, err := jwt.ParseWithClaims(raw, cl, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		return p.key(ctx, kid)
	}, jwt.WithValidMethods([]string{"RS256", "ES256"}), jwt.WithIssuer(p.Issuer), jwt.WithAudience(p.ClientID),
		jwt.WithExpirationRequired(), jwt.WithIssuedAt(), jwt.WithLeeway(time.Minute))
	if err != nil {
		return nil, fmt.Errorf("id token: %w", err)
	}
	if cl.Subject == "" || cl.Nonce != nonce {
		return nil, errors.New("id token: missing subject or wrong nonce")
	}
	return cl, nil
}

// key finds the signing key; an unknown kid refetches the JWKS, at most every 30 s.
func (p *IdP) key(ctx context.Context, kid string) (any, error) {
	p.mu.Lock()
	k, ok := p.keys[kid]
	stale := time.Since(p.fetched) > 30*time.Second
	p.mu.Unlock()
	if ok {
		return k, nil
	}
	if !stale && p.keys != nil {
		return nil, fmt.Errorf("unknown signing key %q", kid)
	}
	d, err := p.discover(ctx)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := p.getJSON(ctx, d.JWKSURL, &doc); err != nil {
		return nil, fmt.Errorf("idp jwks: %w", err)
	}
	keys := map[string]any{}
	for _, raw := range doc.Keys {
		if id, pub, err := parseJWK(raw); err == nil {
			keys[id] = pub
		}
	}
	p.mu.Lock()
	p.keys, p.fetched = keys, time.Now()
	p.mu.Unlock()
	if k, ok := keys[kid]; ok {
		return k, nil
	}
	return nil, fmt.Errorf("unknown signing key %q", kid)
}

// parseJWK reads an RSA or P-256 public key; IdPs commonly sign with RS256.
func parseJWK(raw []byte) (string, any, error) {
	var k struct {
		Kty, Kid, N, E string
	}
	if err := json.Unmarshal(raw, &k); err != nil {
		return "", nil, err
	}
	switch k.Kty {
	case "EC":
		var ec authn.JWK
		if err := json.Unmarshal(raw, &ec); err != nil {
			return "", nil, err
		}
		pub, err := ec.Key()
		return k.Kid, (*ecdsa.PublicKey)(pub), err
	case "RSA":
		n, err1 := base64.RawURLEncoding.DecodeString(k.N)
		e, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if err1 != nil || err2 != nil || len(n) < 256 {
			return "", nil, errors.New("bad RSA key")
		}
		return k.Kid, &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}, nil
	}
	return "", nil, fmt.Errorf("unsupported key type %q", k.Kty)
}
