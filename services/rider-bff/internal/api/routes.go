package api

import (
	"time"

	"github.com/h2a26/go/internal/bffkit"
)

// Routes is rider-bff's policy table (BFF TSD §2.1, §3): every route must be listed.
// TripInProgress marks what an outdated app may still call: enough to follow, cancel and see
// the end of a trip, never to book one.
func Routes() bffkit.Routes {
	otp := bffkit.Policy{Public: true, Mutating: true, Class: "otp", RateKey: bffkit.PhoneRateKey}
	return bffkit.Routes{
		"POST /v1/auth/otp":       otp,
		"POST /v1/auth/verify":    {Public: true, Mutating: true, Class: "otp"},
		"POST /v1/auth/refresh":   {Public: true, Mutating: true, TripInProgress: true},
		"POST /v1/auth/logout":    {Mutating: true, TripInProgress: true},
		"GET /v1/nearby-vehicles": {Public: true},
		"GET /v1/service-types":   {Public: true}, // no personal data; the app caches it by catalog_version
		// Searching reads only, so these POSTs take no Idempotency-Key and no search text is kept
		// for replay.
		"POST /v1/places/search":         {Class: "places", Deadline: 700 * time.Millisecond},
		"POST /v1/places/at":             {Class: "places", Deadline: 700 * time.Millisecond},
		"GET /v1/me":                     {},
		"PUT /v1/me":                     {Mutating: true},
		"GET /v1/me/places":              {},
		"POST /v1/me/places":             {Mutating: true},
		"DELETE /v1/me/places/{placeId}": {Mutating: true},
		// The 300 ms p99 (NFR §2) is the route's SLO; the deadline is only the cut-off past which
		// the answer is no use, so it sits above it rather than failing the slowest 1%.
		"POST /v1/quotes":                       {Mutating: true, Class: "quotes", Deadline: 800 * time.Millisecond},
		"POST /v1/trips":                        {Mutating: true, Class: "book", Deadline: 3 * time.Second},
		"GET /v1/trips":                         {},
		"GET /v1/trips/active":                  {TripInProgress: true},
		"GET /v1/trips/{tripId}":                {TripInProgress: true},
		"GET /v1/trips/{tripId}/route":          {TripInProgress: true},
		"GET /v1/trips/{tripId}/cancel-preview": {TripInProgress: true},
		"POST /v1/trips/{tripId}/cancel":        {Mutating: true, TripInProgress: true},
		"GET /v1/trips/{tripId}/payment":        {TripInProgress: true},
		"GET /v1/trips/{tripId}/receipt":        {TripInProgress: true},
		// Safety routes skip the version gate, rate limits and idempotency (SAF-FR-03); the SOS
		// has time for its retries and the fallback (trust-safety TSD §6).
		"POST /v1/trips/{tripId}/sos":           {Safety: true, Deadline: 8 * time.Second},
		"POST /v1/ride-checks/{checkId}/answer": {Safety: true, Deadline: 3 * time.Second},
		"POST /v1/trips/{tripId}/share-link":    {Safety: true},
		"DELETE /v1/trips/{tripId}/share-link":  {Safety: true},
		// After the trip (SAF-FR-07..09): ordinary writes; during a trip the SOS is the route.
		"POST /v1/trips/{tripId}/safety-report": {Mutating: true},
		"POST /v1/trips/{tripId}/lost-item":     {Mutating: true},
		"POST /v1/trips/{tripId}/block-driver":  {Mutating: true},
		// The public share page (TSD §5.2), limited per IP.
		"GET /v1/s/{token}":                          {Public: true, Browser: true, Class: "share"},
		"GET /v1/payment-methods":                    {},
		"POST /v1/payment-methods/setup":             {Mutating: true},
		"POST /v1/payment-methods/confirm":           {Mutating: true},
		"DELETE /v1/payment-methods/{methodId}":      {Mutating: true},
		"PUT /v1/payment-methods/{methodId}/default": {Mutating: true},
		"GET /v1/refund-reasons":                     {},
		"POST /v1/trips/{tripId}/refund-requests":    {Mutating: true},
		"GET /v1/refunds/{refundId}":                 {},
		"POST /v1/refunds/{refundId}/to-bank":        {Mutating: true},
		"GET /v1/me/vouchers":                        {},
		"GET /v1/outstanding":                        {},
		"POST /v1/outstanding/pay":                   {Mutating: true, Deadline: 10 * time.Second},
		"POST /v1/outstanding/checkout":              {Mutating: true},
		"GET /v1/checkouts/{checkoutId}":             {},
		// Step-up and the payout account (identity TSD §5.5, payments TSD §5.14): the PUT
		// needs the step-up token as its bearer token, and never accepts a token only valid
		// under incident grace.
		"POST /v1/step-up":        {Mutating: true, Class: "otp"},
		"POST /v1/step-up/verify": {Mutating: true, Class: "otp"},
		"GET /v1/bank-account":    {},
		"PUT /v1/bank-account":    {Mutating: true, StepUp: true, Sensitive: true},
	}
}
