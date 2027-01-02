package api

import (
	"time"

	"github.com/h2a26/go/internal/bffkit"
)

// Routes is driver-bff's policy table (BFF TSD §2.2, §3): every route must be listed.
// Before liveness confirms the device (dev_ok=false) a driver can only manage the account
// and run liveness (identity TSD §5.4). TripInProgress marks what an outdated app may still
// call: enough to finish a trip and go offline, never to start one (BFF TSD §3).
func Routes() bffkit.Routes {
	pre := bffkit.Policy{AllowUnconfirmedDevice: true}
	preW := bffkit.Policy{AllowUnconfirmedDevice: true, Mutating: true}
	// Accepting must answer inside the offer countdown, so the deadline is short (BFF TSD §2.2).
	offer := bffkit.Policy{Mutating: true, Deadline: 1500 * time.Millisecond}
	return bffkit.Routes{
		"POST /v1/auth/otp":     {Public: true, Mutating: true, Class: "otp", RateKey: bffkit.PhoneRateKey},
		"POST /v1/auth/verify":  {Public: true, Mutating: true, Class: "otp"},
		"POST /v1/auth/refresh": {Public: true, Mutating: true, TripInProgress: true},
		"POST /v1/auth/logout":  {AllowUnconfirmedDevice: true, Mutating: true, TripInProgress: true},

		"GET /v1/me":                 {AllowUnconfirmedDevice: true},
		"PUT /v1/me/profile":         preW,
		"GET /v1/vehicles":           pre,
		"POST /v1/vehicles":          preW,
		"GET /v1/vehicle-models":     pre,
		"GET /v1/colours":            pre,
		"GET /v1/service-types":      pre,
		"GET /v1/document-kinds":     pre,
		"POST /v1/documents/uploads": preW,
		"POST /v1/documents":         preW,
		"POST /v1/onboarding/submit": preW,
		"GET /v1/training":           pre,
		"POST /v1/training":          preW,
		"GET /v1/terms":              pre,
		"POST /v1/terms":             preW,
		"POST /v1/appeals":           preW,

		"POST /v1/liveness":                      preW,
		"POST /v1/liveness/{sessionId}/complete": {AllowUnconfirmedDevice: true, Mutating: true, Deadline: 10 * time.Second},

		"POST /v1/online":                   {Mutating: true},
		"POST /v1/offline":                  {Mutating: true, TripInProgress: true},
		"PUT /v1/preferences":               {Mutating: true},
		"PUT /v1/service-types/{tier}":      {Mutating: true},
		"GET /v1/offers/active":             {},
		"POST /v1/offers/{offerId}/accept":  offer,
		"POST /v1/offers/{offerId}/decline": offer,

		"GET /v1/trips/active":         {TripInProgress: true},
		"GET /v1/trips/{tripId}/route": {TripInProgress: true},
		// A POST only to keep the position out of the URL: it changes nothing (BFF TSD §2.2).
		"POST /v1/trips/{tripId}/navigation": {TripInProgress: true, Class: "navigation"},
		"POST /v1/trips/{tripId}/arrived":    {Mutating: true, TripInProgress: true},
		"POST /v1/trips/{tripId}/start":      {Mutating: true, TripInProgress: true},
		// A safety route: no version gate, rate limit or idempotency (SAF-FR-03, trust-safety TSD §6).
		"POST /v1/places/at":                    {Class: "places", Deadline: 700 * time.Millisecond},
		"POST /v1/trips/{tripId}/sos":           {Safety: true, AllowUnconfirmedDevice: true, Deadline: 8 * time.Second},
		"POST /v1/ride-checks/{checkId}/answer": {Safety: true, AllowUnconfirmedDevice: true, Deadline: 3 * time.Second},
		"POST /v1/trips/{tripId}/safety-report": {Mutating: true},
		// Trip answers within 5 s with the final or the pending fare (trip TSD §5.3).
		"POST /v1/trips/{tripId}/complete": {Mutating: true, TripInProgress: true, Deadline: 6 * time.Second},
		"POST /v1/trips/{tripId}/cancel":   {Mutating: true, TripInProgress: true},
		"GET /v1/surge-map":                {},
		"GET /v1/earnings":                 {},
		"GET /v1/balance":                  {},
		// Step-up and the payout account (identity TSD §5.5, payments TSD §5.14): the PUT
		// needs the step-up token as its bearer token, and never accepts a token only valid
		// under incident grace.
		"POST /v1/step-up":               {Mutating: true, Class: "otp"},
		"POST /v1/step-up/verify":        {Mutating: true, Class: "otp"},
		"GET /v1/bank-account":           {},
		"PUT /v1/bank-account":           {Mutating: true, StepUp: true, Sensitive: true},
		"GET /v1/payouts":                {},
		"GET /v1/statements":             {},
		"POST /v1/debt/checkout":         {Mutating: true},
		"GET /v1/checkouts/{checkoutId}": {},
	}
}
