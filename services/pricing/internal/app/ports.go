package app

import (
	"context"
	"crypto/ed25519"
	"time"

	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/services/pricing/internal/domain"
	"github.com/h2a26/go/services/pricing/internal/geo"
)

// Zones is maps.LookupZones for a pickup and dropoff.
type Zones struct {
	City          string
	InServiceArea bool
	RegionID      int32    // dispatch region of the pickup
	ZoneIDs       []string // surcharge zones the pickup or dropoff is in (airport, special zones)
}

// TollPlaza is a toll on a route: an open-system plaza, or a closed-system entry/exit pair.
type TollPlaza struct{ Entry, Exit string }

// Route is maps.Route.
type Route struct {
	DistanceM, DurationS, DurationP90S         int
	Confidence                                 float64
	Degraded                                   bool // maps' straight-line fallback
	Polyline                                   string
	Tolls                                      []TollPlaza
	TileVersion, SpeedVersion, ETAModelVersion string
}

// Maps is the maps service: zones, routes, ETA matrices and city areas.
type Maps interface {
	LookupZones(ctx context.Context, pickup, dropoff geo.Point) (Zones, error)
	Route(ctx context.Context, from, to geo.Point) (Route, error)
	// Matrix returns the driving ETA in seconds from each origin to to; -1 where there
	// is no road.
	Matrix(ctx context.Context, from []geo.Point, to geo.Point) ([]int, error)
	// CityCells returns the res-7 cells of a city's service area.
	CityCells(ctx context.Context, city string) ([]string, error)
}

// Supply is location.NearbySupply: the nearest available drivers per tier.
type Supply interface {
	NearbySupply(ctx context.Context, pt geo.Point, tiers []string, perTier int) (map[string][]geo.Point, error)
}

// Quotes keeps signed quotes and demand counters in valkey-geo (TSD §3).
type Quotes interface {
	PutQuotes(ctx context.Context, signed map[string][]byte, ttl time.Duration) error
	Quote(ctx context.Context, quoteID string) ([]byte, bool, error)
	// CountQuoting adds a rider to the cell's distinct-quoting-riders count for the minute.
	CountQuoting(ctx context.Context, cell7, riderID string, at time.Time) error
	// CountBooking counts a TripRequested once per event and remembers the trip's cell and
	// tier for a later NoDriverFound.
	CountBooking(ctx context.Context, eventID, tripID, cell7, tier string, at time.Time) error
	// CountNoDriver counts an unmet search once per event; false when the trip is unknown.
	CountNoDriver(ctx context.Context, eventID, tripID string, at time.Time) (bool, error)
}

// SurgeMap is one city and tier's multipliers in tenths; cells not listed are 1.0.
type SurgeMap struct {
	Version string
	At      time.Time
	Cells   map[string]int
}

// Window is what the surge job reads for a city: per cell, supply samples by minute and
// tier, demand counters by tier summed over the window, and distinct quoting riders.
type Window struct {
	Supply   map[string]map[int64]map[string]int // cell → epoch minute → tier → drivers
	Bookings map[string]map[string]int           // cell → tier
	NoDriver map[string]map[string]int
	Riders   map[string]int
}

// Surges reads the surge inputs and keeps the surge maps (TSD §5.4).
type Surges interface {
	ReadWindow(ctx context.Context, cells []string, minutes []time.Time) (Window, error)
	SurgeMap(ctx context.Context, city, tier string) (SurgeMap, error)
	SurgeVersion(ctx context.Context, city, tier string) (string, error)
	WriteSurge(ctx context.Context, city, tier string, m SurgeMap) error
	// EmergencyCap reports whether ops switched on the city's emergency cap (PRC-BR-08).
	EmergencyCap(ctx context.Context, city string) (bool, error)
}

// SurgeEvents produces SurgeUpdated.
type SurgeEvents interface {
	SurgeUpdated(ctx context.Context, e *pricingv1.SurgeUpdated) error
}

// Reservation is a promo redemption (TSD §5.3).
type Reservation struct {
	QuoteID, RequestID, TripID string
	CampaignID, RiderID        string
	Discount                   int64
	At                         time.Time
}

// Promos is the promo budget in Postgres: money, so never in a cache.
type Promos interface {
	Campaigns(ctx context.Context) ([]domain.Campaign, error)
	Uses(ctx context.Context, campaignID, riderID string) (int, error)
	// Reserve reserves r's discount against the campaign budget, once per quote: a quote
	// already reserved or consumed returns nil and reserves nothing more. With overBudget
	// (trip booked through local verification), the budget, window and per-rider limit
	// are not checked, the shown price wins, and over reports whether the budget was exceeded.
	Reserve(ctx context.Context, r Reservation, overBudget bool) (over bool, err error)
	// AttachTrip names the trip of a quote's reservation; false when the quote has none.
	AttachTrip(ctx context.Context, eventID, quoteID, tripID string) (bool, error)
	// Settle consumes (at the final discount) or releases a trip's reservation.
	Settle(ctx context.Context, eventID, tripID string, consume bool, finalDiscount int64, at time.Time) error
	// ReleaseOrphans releases reservations still without a trip that were made before
	// cutoff and returns how many.
	ReleaseOrphans(ctx context.Context, cutoff, at time.Time) (int, error)
}

// QuoteKey is a quote-signing public key.
type QuoteKey struct {
	Kid       string
	Public    ed25519.PublicKey
	State     string
	Activated time.Time
	Retired   time.Time
}

// Signer signs quotes with the active private key, which never leaves memory.
type Signer interface {
	Kid() string
	Sign(msg []byte) []byte
}

// Keys are the public keys, kept forever for audits (TSD §5.2).
type Keys interface {
	PublicKey(ctx context.Context, kid string) (ed25519.PublicKey, bool, error)
	List(ctx context.Context, includeRetired bool, now time.Time) ([]QuoteKey, error)
}

// TollRates are the toll rates in force at a time (PRC-FR-06).
type TollRates interface {
	Rate(ctx context.Context, entry, exit string, at time.Time) (int64, bool, error)
}
