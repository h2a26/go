package staff

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/valkey-io/valkey-go"

	"github.com/h2a26/go/internal/bffkit"
)

// Session lifetimes (BFF TSD §5.5): idle and absolute.
const (
	IdleTTL     = 30 * time.Minute
	AbsoluteTTL = 8 * time.Hour
	LoginTTL    = 10 * time.Minute
	// CookieName has the __Host- prefix: Secure, Path=/, no Domain, so no other host sets it.
	CookieName = "__Host-rh_ops"
)

// Roles are the staff roles the console knows (FSD Ops Console §1); others from the IdP are dropped.
var Roles = []string{"cs_l1", "cs_l2", "onboarding_reviewer", "safety_agent", "safety_lead", "finance", "city_ops", "admin"}

// Session is a signed-in staff member.
type Session struct {
	StaffID   string   `json:"sub"`
	Name      string   `json:"name,omitempty"`
	Email     string   `json:"email,omitempty"`
	Roles     []string `json:"roles"`
	CSRF      string   `json:"csrf"`
	CreatedMs int64    `json:"created"`
}

// ExpiresAt is the absolute end of the session.
func (s *Session) ExpiresAt() time.Time { return time.UnixMilli(s.CreatedMs).Add(AbsoluteTTL) }

// Login is a sign-in in progress, between /auth/login and the IdP's callback.
type Login struct {
	Verifier string `json:"v"`
	Nonce    string `json:"n"`
	ReturnTo string `json:"r"`
}

// Store keeps logins and sessions in valkey-edge. Keys hold a hash of the cookie, never
// the cookie itself.
type Store struct {
	VK  valkey.Client
	Now func() time.Time
}

func (s Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Random is n random bytes, URL-safe base64.
func Random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashed(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func sessKey(id string) string     { return "staff:sess:" + hashed(id) }
func loginKey(state string) string { return "staff:login:" + hashed(state) }

// PutLogin stores a sign-in under its state.
func (s Store) PutLogin(ctx context.Context, state string, l Login) error {
	b, _ := json.Marshal(l)
	return s.VK.Do(ctx, s.VK.B().Set().Key(loginKey(state)).Value(string(b)).Ex(LoginTTL).Build()).Error()
}

// TakeLogin returns and deletes the sign-in for state: a state works once.
func (s Store) TakeLogin(ctx context.Context, state string) (*Login, error) {
	raw, err := s.VK.Do(ctx, s.VK.B().Getdel().Key(loginKey(state)).Build()).ToString()
	if valkey.IsValkeyNil(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var l Login
	if err := json.Unmarshal([]byte(raw), &l); err != nil {
		return nil, err
	}
	return &l, nil
}

// Create starts a session for the ID token's subject and returns its cookie value.
func (s Store) Create(ctx context.Context, c *IDClaims) (string, *Session, error) {
	roles := []string{}
	for _, r := range c.Roles {
		if slices.Contains(Roles, r) && !slices.Contains(roles, r) {
			roles = append(roles, r)
		}
	}
	sess := &Session{StaffID: c.Subject, Name: c.Name, Email: c.Email, Roles: roles, CSRF: Random(32), CreatedMs: s.now().UnixMilli()}
	id := Random(32)
	b, _ := json.Marshal(sess)
	if err := s.VK.Do(ctx, s.VK.B().Set().Key(sessKey(id)).Value(string(b)).Ex(IdleTTL).Build()).Error(); err != nil {
		return "", nil, err
	}
	return id, sess, nil
}

// Get returns the live session for the cookie and extends its idle timeout, or nil.
func (s Store) Get(ctx context.Context, id string) (*Session, error) {
	k := sessKey(id)
	raw, err := s.VK.Do(ctx, s.VK.B().Getex().Key(k).Ex(IdleTTL).Build()).ToString()
	if valkey.IsValkeyNil(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var sess Session
	if err := json.Unmarshal([]byte(raw), &sess); err != nil {
		return nil, err
	}
	if !s.now().Before(sess.ExpiresAt()) {
		_ = s.VK.Do(ctx, s.VK.B().Del().Key(k).Build()).Error()
		return nil, nil
	}
	return &sess, nil
}

// Delete ends the session.
func (s Store) Delete(ctx context.Context, id string) error {
	return s.VK.Do(ctx, s.VK.B().Del().Key(sessKey(id)).Build()).Error()
}

// Cookie is the session cookie (an empty value with MaxAge -1 clears it).
func Cookie(id string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: CookieName, Value: id, Path: "/", MaxAge: maxAge, Secure: true, HttpOnly: true,
		SameSite: http.SameSiteStrictMode}
}

// Auth is ops-bff's bffkit.Authenticator: the session cookie, the route's roles, and the
// CSRF token on every write.
type Auth struct{ Store Store }

const domain = "ops-bff.rh"

// Authenticate implements bffkit.Authenticator.
func (a Auth) Authenticate(r *http.Request, pol bffkit.Policy) (*bffkit.Principal, error) {
	c, err := r.Cookie(CookieName)
	if err != nil || c.Value == "" {
		return nil, bffkit.NewProblem(domain, http.StatusUnauthorized, "SIGN_IN_REQUIRED", "sign in first")
	}
	sess, err := a.Store.Get(r.Context(), c.Value)
	if err != nil {
		// valkey-edge down: sessions are lost, staff sign in again when it is back (TSD §7).
		return nil, bffkit.NewProblem(domain, http.StatusServiceUnavailable, "SESSIONS_UNAVAILABLE", "sign-in is unavailable; retry").WithRetryAfter(5)
	}
	if sess == nil {
		return nil, bffkit.NewProblem(domain, http.StatusUnauthorized, "SESSION_EXPIRED", "sign in again")
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		got := r.Header.Get("X-CSRF-Token")
		if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(sess.CSRF)) != 1 {
			return nil, bffkit.NewProblem(domain, http.StatusForbidden, "CSRF_TOKEN_INVALID", "reload the console and try again")
		}
	}
	p := &bffkit.Principal{UserID: sess.StaffID, Role: bffkit.RoleStaff, Roles: sess.Roles, Name: sess.Name, CSRF: sess.CSRF, SID: c.Value}
	if len(pol.Roles) > 0 && !p.HasRole(pol.Roles...) {
		return nil, bffkit.NewProblem(domain, http.StatusForbidden, "ROLE_REQUIRED", "your role cannot do this")
	}
	return p, nil
}

var errNoSession = errors.New("no session")

// FromRequest is the session behind the request's principal (for /me).
func (a Auth) FromRequest(ctx context.Context) (*Session, error) {
	p := bffkit.PrincipalFrom(ctx)
	if p == nil {
		return nil, errNoSession
	}
	return a.Store.Get(ctx, p.SID)
}
