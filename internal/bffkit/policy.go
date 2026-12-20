package bffkit

import (
	"github.com/getkin/kin-openapi/openapi3"

	"net/http"
	"time"
)

// Policy is a route's rules (BFF TSD §3, step 4). The zero value is a signed-in, non-mutating
// route in the default rate class with the default deadline.
type Policy struct {
	// Public routes need no sign-in (sign-in itself, nearby vehicles).
	Public bool
	// Safety routes (SOS, share links, ride-check answers) skip the version gate, rate limits
	// and idempotency and work during an identity incident.
	Safety bool
	// Browser routes are opened in a browser, not the app (the trip share page): no app
	// version gate; rate limits still apply.
	Browser bool
	// TripInProgress routes finish a trip already under way, so the version gate lets an
	// outdated app call them (ADR-0006). Unlike Safety routes they keep everything else:
	// the app headers, rate limits and idempotency.
	TripInProgress bool
	// Mutating routes require an Idempotency-Key and replay the first answer on retries.
	Mutating bool
	// Class names the rate-limit class (Config.Classes); "" is "default".
	Class string
	// Deadline overrides Config.Deadline for the whole request, downstream calls included.
	Deadline time.Duration
	// AllowUnconfirmedDevice lets a driver whose token has dev_ok=false call the route
	// (liveness, own profile, sign-out; identity TSD §5.4).
	AllowUnconfirmedDevice bool
	// Sensitive routes refuse tokens accepted only under incident grace (identity TSD §5.8).
	Sensitive bool
	// StepUp routes need a token with acr=step_up (identity TSD §5.5).
	StepUp bool
	// Roles allowed (any of); staff roles on ops-bff. Empty: any signed-in caller.
	Roles []string
	// RateKey derives the per-user rate-limit key of a public route from its body, e.g. a
	// hash of the phone number for OTP requests.
	RateKey func(body []byte) string
}

// Routes maps "METHOD /pattern" (the chi pattern, e.g. "POST /v1/trips/{tripId}/cancel") to
// its policy. A route missing from the table is refused: every route must be declared.
type Routes map[string]Policy

func routeKey(r *http.Request, pattern string) string { return r.Method + " " + pattern }

// CheckRoutes compares the policy table with the spec's operations: every operation needs a
// policy and every policy an operation. It returns the mismatches, for a test.
func CheckRoutes(spec *openapi3.T, routes Routes) []string {
	var out []string
	seen := map[string]bool{}
	for path, item := range spec.Paths.Map() {
		for method := range item.Operations() {
			k := method + " " + Prefix + path
			seen[k] = true
			if _, ok := routes[k]; !ok {
				out = append(out, "no policy for "+k)
			}
		}
	}
	for k := range routes {
		if !seen[k] {
			out = append(out, "policy for an operation the spec lacks: "+k)
		}
	}
	return out
}
