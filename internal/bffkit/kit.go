package bffkit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/go-chi/chi/v5"
	"github.com/valkey-io/valkey-go"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Authenticator turns a request into its caller: bearer tokens for the apps, the staff
// session for ops-bff. It returns a *Problem when the caller is not let in.
type Authenticator interface {
	Authenticate(r *http.Request, p Policy) (*Principal, error)
}

// Limit is N requests per Per.
type Limit struct {
	N   int
	Per time.Duration
}

// Class is a rate-limit class; a zero Limit means no limit on that dimension.
type Class struct{ User, Device, IP Limit }

// Config configures a BFF's kit.
type Config struct {
	Name   string // rider-bff, driver-bff, ops-bff: key prefix and error domain
	Domain string // error domain of the BFF's own problems; default Name + ".rh", like the domain services
	Spec   *openapi3.T
	Routes Routes
	Auth   Authenticator
	// Valkey is valkey-edge: rate limits and idempotency records. Nil disables both (tests).
	Valkey valkey.Client
	// MinVersions by platform (ios, android); empty turns the version gate off (ops console).
	MinVersions map[string]string
	UpgradeURL  map[string]string
	Classes     map[string]Class
	Deadline    time.Duration // default 2 s
	// TrustedProxies: X-Forwarded-For is believed only from these (the ALB); else RemoteAddr.
	TrustedProxies []*net.IPNet
}

// Kit is one BFF's middleware.
type Kit struct {
	cfg  Config
	mux  *chi.Mux
	m    *metrics
	val  *validator
	idem idempotency
}

// New builds a kit and its router: the chain (Observe, then Gate) runs on every request,
// and unknown routes get problems. Mount the generated handlers on Mux().
func New(cfg Config) *Kit {
	if cfg.Deadline <= 0 {
		cfg.Deadline = 2 * time.Second
	}
	if cfg.Domain == "" {
		cfg.Domain = cfg.Name + ".rh"
	}
	mux := chi.NewRouter()
	k := &Kit{cfg: cfg, mux: mux, m: newMetrics(), idem: idempotency{vk: cfg.Valkey, name: cfg.Name}}
	if cfg.Spec != nil {
		k.val = newValidator(cfg.Spec)
	}
	mux.Use(k.Observe, k.Gate)
	mux.NotFound(func(w http.ResponseWriter, r *http.Request) {
		WriteProblem(w, r, NewProblem(k.cfg.Domain, http.StatusNotFound, "NO_SUCH_ROUTE", "no such route"))
	})
	mux.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		WriteProblem(w, r, NewProblem(k.cfg.Domain, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed"))
	})
	return k
}

// Mux is the router to mount the generated handlers on, under Prefix.
func (k *Kit) Mux() *chi.Mux { return k.mux }

// Domain is the BFF's own error domain.
func (k *Kit) Domain() string { return k.cfg.Domain }

// MaxBody bounds request bodies; maxStored bounds a stored idempotent response.
const (
	MaxBody   = 64 << 10
	maxStored = 256 << 10
)

// Gate runs steps 2–7 of BFF TSD §3 in order, for the route's policy.
func (k *Kit) Gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The client's address goes to the domain services that limit by it (identity's
		// per-IP OTP limit, hardening H7).
		r = r.WithContext(context.WithValue(r.Context(), clientIPKey{}, k.clientIP(r)))
		ctx := r.Context()
		st := stateOf(ctx)
		pattern, params := k.match(r)
		if pattern == "unmatched" {
			next.ServeHTTP(w, r) // chi answers 404 or 405
			return
		}
		pol, ok := k.cfg.Routes[routeKey(r, pattern)]
		if !ok {
			slog.ErrorContext(ctx, "route has no policy", "route", routeKey(r, pattern))
			WriteProblem(w, r, NewProblem(k.cfg.Domain, http.StatusNotFound, "NO_SUCH_ROUTE", "no such route"))
			return
		}
		// 2. App version gate.
		if !pol.Safety && !pol.Browser && len(k.cfg.MinVersions) > 0 {
			if p := k.versionGate(r, pol); p != nil {
				WriteProblem(w, r, p)
				return
			}
		}
		// Body: bounded, read once for validation, hashing and the handler.
		var body []byte
		if r.Body != nil && r.Body != http.NoBody {
			b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
			if err != nil {
				WriteProblem(w, r, NewProblem(k.cfg.Domain, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "request body too large"))
				return
			}
			body = b
		}
		reset := func() { r.Body = io.NopCloser(bytes.NewReader(body)) }
		reset()
		// 3–4. Authentication and endpoint policy.
		var who *Principal
		if !pol.Public {
			p, err := k.cfg.Auth.Authenticate(r, pol)
			if err != nil {
				WriteProblem(w, r, ProblemFrom(k.cfg.Domain, err))
				return
			}
			who = p
			if st != nil {
				st.principal = p.UserID
			}
			ctx = WithPrincipal(ctx, p)
			r = r.WithContext(ctx)
		}
		// 5. Rate limits.
		if !pol.Safety {
			if p := k.limit(r, pol, who, body); p != nil {
				WriteProblem(w, r, p)
				return
			}
		}
		// Request validation against the spec (422 with field errors).
		if k.val != nil {
			if p := k.val.validate(r, pattern, params, k.cfg.Domain); p != nil {
				WriteProblem(w, r, p)
				return
			}
			reset()
		}
		// 7. Deadline, propagated to gRPC calls through ctx.
		d := pol.Deadline
		if d <= 0 {
			d = k.cfg.Deadline
		}
		ctx, cancel := context.WithTimeout(ctx, d)
		defer cancel()
		r = r.WithContext(ctx)
		// 6. Idempotency.
		if pol.Mutating && !pol.Safety {
			k.idempotent(w, r, who, body, next)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// versionGate answers 400 without the app headers and 426 below the platform's minimum
// version. The minimum stops new work, never a trip under way (Policy.TripInProgress).
func (k *Kit) versionGate(r *http.Request, pol Policy) *Problem {
	platform := strings.ToLower(r.Header.Get("X-Platform"))
	v := r.Header.Get("X-App-Version")
	min, ok := k.cfg.MinVersions[platform]
	if !ok || v == "" {
		return NewProblem(k.cfg.Domain, http.StatusBadRequest, "APP_VERSION_REQUIRED",
			"X-Platform (ios or android) and X-App-Version are required")
	}
	if pol.TripInProgress || !olderThan(v, min) {
		return nil
	}
	k.m.upgrades.Add(r.Context(), 1, metric.WithAttributes(attribute.String("platform", platform), attribute.String("version", v)))
	p := NewProblem(k.cfg.Domain, http.StatusUpgradeRequired, "UPGRADE_REQUIRED", "this app version is no longer supported")
	p.Extra = map[string]any{"min_version": min, "upgrade_url": k.cfg.UpgradeURL[platform]}
	return p
}

// clientIP is the caller's address: the last X-Forwarded-For hop added by a trusted proxy.
func (k *Kit) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	trusted := func(ip net.IP) bool {
		for _, n := range k.cfg.TrustedProxies {
			if ip != nil && n.Contains(ip) {
				return true
			}
		}
		return false
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" && trusted(ip) {
		hops := strings.Split(xff, ",")
		for i := len(hops) - 1; i >= 0; i-- {
			h := net.ParseIP(strings.TrimSpace(hops[i]))
			if h != nil && !trusted(h) {
				return h.String()
			}
		}
	}
	return host
}

// hashKey keeps personal data (phone numbers) out of Valkey keys.
func hashKey(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:12])
}
