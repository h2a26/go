// Package authn verifies end-user access tokens in every service and BFF (identity TSD
// §2, §5.6, §5.8; conventions §5.1). Verification is local: keys come from the JWKS
// (cached, refreshed every 10 minutes and on an unknown kid), so a service never calls
// identity to check a token. Revocation is the Valkey deny-list; an incident grace flag
// can accept recently expired tokens for non-sensitive calls while identity is down.
package authn

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
)

// Claims are the access-token claims (identity TSD §2).
type Claims struct {
	jwt.RegisteredClaims
	Role     string `json:"role"`
	SID      string `json:"sid"`
	DeviceID string `json:"device_id"`
	City     string `json:"city,omitempty"`
	ACR      string `json:"acr"`
	DevOK    bool   `json:"dev_ok"`
	Att      string `json:"att"`
	AttAt    int64  `json:"att_at"`
	Purpose  string `json:"purpose,omitempty"`
	TV       int    `json:"tv"`
}

// Reasons for refusing a token. All are UNAUTHENTICATED, so the app signs out or refreshes,
// but for the last: without keys nothing is known about the token, and the app tries again.
const (
	ReasonTokenInvalid    = "TOKEN_INVALID"
	ReasonTokenExpired    = "TOKEN_EXPIRED"
	ReasonSessionRevoked  = "SESSION_REVOKED"
	ReasonKeysUnavailable = "TOKEN_KEYS_UNAVAILABLE"
)

// DenyList answers when a user or a session was revoked; zero means never. Identity
// writes it (deny:sub:<user>, deny:sid:<session>); tokens issued at or before that
// time are refused.
type DenyList interface {
	RevokedAt(ctx context.Context, sub, sid string) (time.Time, error)
}

// Verifier checks tokens.
type Verifier struct {
	Issuer string
	Keys   *KeySet
	// Deny is optional; when it fails, the token is accepted and the miss logged (TSD §6).
	Deny DenyList
	// Grace returns the incident grace (0 when off, identity TSD §5.8).
	Grace func() time.Duration
	Now   func() time.Time

	once     sync.Once
	verified metric.Int64Counter
	graced   metric.Int64Counter
}

// Leeway covers clock skew between devices, identity and verifiers.
const Leeway = 60 * time.Second

func (v *Verifier) init() {
	v.once.Do(func() {
		m := otel.Meter("github.com/h2a26/go/internal/authn")
		v.verified, _ = m.Int64Counter("rh_authn_verify_total")
		v.graced, _ = m.Int64Counter("rh_authn_grace_accepted_total")
		if v.Now == nil {
			v.Now = time.Now
		}
	})
}

// Verify checks token. sensitive operations (payments, bank, phone change, deletion,
// anything needing step-up) never accept an expired token, grace or not.
func (v *Verifier) Verify(ctx context.Context, token string, sensitive bool) (*Claims, error) {
	v.init()
	c, err := v.parse(ctx, token, Leeway)
	if errors.Is(err, jwt.ErrTokenExpired) && !sensitive && v.Grace != nil {
		if g := v.Grace(); g > 0 {
			if c, err = v.parse(ctx, token, Leeway+g); err == nil {
				v.graced.Add(ctx, 1)
			}
		}
	}
	result := "ok"
	defer func() { v.verified.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result))) }()
	switch {
	case errors.Is(err, jwt.ErrTokenExpired):
		result = "expired"
		return nil, apperr.New(apperr.Unauthenticated, ReasonTokenExpired, "access token expired")
	case apperr.ReasonOf(err) == ReasonKeysUnavailable:
		result = "no_keys"
		return nil, apperr.Wrap(apperr.Unavailable, ReasonKeysUnavailable, err)
	case err != nil:
		result = "invalid"
		return nil, apperr.Wrap(apperr.Unauthenticated, ReasonTokenInvalid, err)
	}
	if v.Deny != nil {
		at, derr := v.Deny.RevokedAt(ctx, c.Subject, c.SID)
		switch {
		case derr != nil:
			slog.WarnContext(ctx, "deny-list unavailable; accepting token on expiry alone", obs.Err(derr))
		case !at.IsZero() && !c.IssuedAt.After(at):
			result = "revoked"
			return nil, apperr.New(apperr.Unauthenticated, ReasonSessionRevoked, "session revoked")
		}
	}
	return c, nil
}

func (v *Verifier) parse(ctx context.Context, token string, leeway time.Duration) (*Claims, error) {
	c := &Claims{}
	_, err := jwt.ParseWithClaims(token, c, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		return v.Keys.Key(ctx, kid)
	}, jwt.WithValidMethods([]string{"ES256"}), jwt.WithIssuer(v.Issuer), jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(), jwt.WithLeeway(leeway), jwt.WithTimeFunc(v.Now))
	if err != nil {
		return nil, err
	}
	if c.Subject == "" || c.SID == "" {
		return nil, errors.New("token without sub or sid")
	}
	return c, nil
}

// KeySet caches the JWKS.
type KeySet struct {
	// URL of the JWKS (CloudFront in production, identity's own endpoint locally).
	URL string
	// Fallback is the JWKS baked into the deployment, used until a fetch succeeds.
	Fallback []byte
	Client   *http.Client
	// Refresh is the regular refresh interval (default 10 min).
	Refresh time.Duration

	mu        sync.Mutex
	keys      map[string]*ecdsa.PublicKey
	fetchedAt time.Time
	triedAt   time.Time
}

// Key returns the key for kid, refreshing the set when it is stale or does not know kid
// (at most once a minute, so a flood of bad kids cannot hammer the JWKS; every second while
// there are no keys at all). Without keys the answer is UNAVAILABLE, not a bad token.
func (s *KeySet) Key(ctx context.Context, kid string) (*ecdsa.PublicKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.keys == nil && len(s.Fallback) > 0 {
		s.keys, _ = ParseJWKS(s.Fallback)
	}
	refresh := s.Refresh
	if refresh <= 0 {
		refresh = 10 * time.Minute
	}
	pause := time.Minute
	if s.keys == nil {
		pause = time.Second
	}
	k, ok := s.keys[kid]
	if (!ok || time.Since(s.fetchedAt) > refresh) && time.Since(s.triedAt) > pause && s.URL != "" {
		s.triedAt = time.Now()
		// The keys are for every request, so this one's end does not stop the fetch.
		ctx := context.WithoutCancel(ctx)
		if ok {
			// A regular refresh: nobody waits for it, however slow identity is.
			go func() {
				if keys := s.read(ctx); keys != nil {
					s.mu.Lock()
					s.keys, s.fetchedAt = keys, time.Now()
					s.mu.Unlock()
				}
			}()
		} else if keys := s.read(ctx); keys != nil {
			s.keys, s.fetchedAt = keys, time.Now()
			k, ok = s.keys[kid]
		}
	}
	if s.keys == nil {
		return nil, apperr.New(apperr.Unavailable, ReasonKeysUnavailable, "the signing keys could not be read yet")
	}
	if !ok {
		return nil, fmt.Errorf("unknown kid %q", kid)
	}
	return k, nil
}

// Invalidate forgets the last fetch time so the next Key call refetches.
func (s *KeySet) Invalidate() {
	s.mu.Lock()
	s.fetchedAt, s.triedAt = time.Time{}, time.Time{}
	s.mu.Unlock()
}

// read is fetch with its failure logged: the keys there are stay in use.
func (s *KeySet) read(ctx context.Context) map[string]*ecdsa.PublicKey {
	keys, err := s.fetch(ctx)
	if err != nil {
		slog.WarnContext(ctx, "jwks refresh failed; using cached keys", "url", s.URL, obs.Err(err))
		return nil
	}
	return keys
}

func (s *KeySet) fetch(ctx context.Context) (map[string]*ecdsa.PublicKey, error) {
	cl := s.Client
	if cl == nil {
		cl = &http.Client{Timeout: 3 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := cl.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("jwks: HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	return ParseJWKS(b)
}

// DenyKeys are the Valkey keys of the deny-list; the value is the revocation time in
// Unix seconds.
func DenyKeys(sub, sid string) (string, string) { return "deny:sub:" + sub, "deny:sid:" + sid }

// ParseUnix reads a deny-list value.
func ParseUnix(s string) time.Time {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}
