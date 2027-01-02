// Package app holds the trip use cases. Each one runs in a single transaction that
// changes the trip, keeps the uniqueness tables in step (one active trip per rider, one
// trip per driver), appends to the timeline and writes the resulting events to the
// outbox. The ports below are implemented by the postgres adapter in production and by
// an in-memory store in tests.
package app

import (
	"context"
	"time"

	"google.golang.org/protobuf/proto"

	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/services/trip/internal/domain"
)

// Store opens transactions and serves reads.
type Store interface {
	// Tx runs fn in one transaction: everything fn does commits or rolls back together.
	Tx(ctx context.Context, fn func(Tx) error) error
	// Trip reads a trip outside a transaction; a missing trip is TRIP_NOT_FOUND.
	Trip(ctx context.Context, id string) (*domain.Trip, error)
	// ActiveAssignment returns the trip holding the driver, or "".
	ActiveAssignment(ctx context.Context, driverID string) (string, error)
	// ActiveRiderTrip returns the rider's active trip, or "".
	ActiveRiderTrip(ctx context.Context, riderID string) (string, error)
	// RiderTrips lists up to limit of the rider's rides booked before the trip `before` ("" for the newest), newest first:
	// those that took place, and those that ended after a driver had taken them (RID-BR-06).
	RiderTrips(ctx context.Context, riderID, before string, limit int) ([]domain.PastTrip, error)
	// Response returns the response of a request already finished under (scope, key) with
	// the same hash; Tx.Request still decides every other case.
	Response(ctx context.Context, scope, key string, hash []byte) ([]byte, bool, error)
	// PendingFares lists up to limit trips completed before `before` whose fare is still
	// pending (the sweeper, trip TSD §5.3 step 4).
	PendingFares(ctx context.Context, before time.Time, limit int) ([]string, error)
	// LostSearches lists up to limit trips SEARCHING unchanged since `before`.
	LostSearches(ctx context.Context, before time.Time, limit int) ([]string, error)
}

// Tx is the work one use case does atomically.
type Tx interface {
	// LockTrip reads a trip and locks it until the transaction ends.
	LockTrip(ctx context.Context, id string) (*domain.Trip, error)
	InsertTrip(ctx context.Context, t *domain.Trip) error
	// UpdateTrip writes t, whose Version is one more than the stored row's.
	UpdateTrip(ctx context.Context, t *domain.Trip) error

	// ClaimCode reserves a trip code; false when it is taken.
	ClaimCode(ctx context.Context, code, tripID string) (bool, error)
	// ClaimQuote makes a quote book at most one trip (QUOTE_ALREADY_CLAIMED).
	ClaimQuote(ctx context.Context, quoteID, tripID string) error
	// RiderBlocked reports a blocking unpaid balance (PAY-BR-05).
	RiderBlocked(ctx context.Context, riderID string) (bool, error)
	// ClaimRider enforces one active trip per rider (ACTIVE_TRIP_EXISTS).
	ClaimRider(ctx context.Context, riderID, tripID string) error
	ReleaseRider(ctx context.Context, riderID, tripID string) error
	// ClaimDriver enforces one trip per driver (DRIVER_ALREADY_ASSIGNED).
	ClaimDriver(ctx context.Context, driverID, tripID string, at time.Time) error
	ReleaseDriver(ctx context.Context, driverID, tripID string) error
	// RiderCancels counts the rider's trips they cancelled for reason since then (TRP-P-09).
	RiderCancels(ctx context.Context, riderID, reason string, since time.Time) (int, error)

	// Record appends to the trip's timeline; seq is the trip version after the change.
	Record(ctx context.Context, tripID string, seq int, typ, actor string, at time.Time) error
	// Publish writes events to the outbox.
	Publish(ctx context.Context, events ...Event) error

	// SetRiderBlock keeps the local copy of payments' RiderOutstandingChanged (PAY-BR-05):
	// blocking 0 lifts the block.
	SetRiderBlock(ctx context.Context, riderID string, blockingSen int64) error
	// NotifyFare wakes CompleteTrip calls waiting for this trip's fare, at commit.
	NotifyFare(ctx context.Context, tripID string) error

	// Request and Respond make a retried RPC return its first answer (conventions §4).
	Request(ctx context.Context, scope, key string, hash []byte) (prior []byte, done bool, err error)
	Respond(ctx context.Context, scope, key string, response []byte) error
}

// Event is one outbox message.
type Event struct {
	Topic string
	Key   string
	// Partition, when set, overrides key hashing.
	Partition *int32
	Payload   proto.Message
}

// Quotes verifies and claims a rider's quote (pricing.ClaimQuote, or local signature
// verification when pricing is down; trip TSD §6).
type Quotes interface {
	// signed is the caller's copy of the signed quote, verified locally when pricing is
	// unavailable; it may be empty.
	Claim(ctx context.Context, quoteID, riderID, requestID string, signed []byte) (domain.Quote, error)
}

// FeeSchedule is pricing's fee schedule for a city and tier (PRC-P-10, 11).
type FeeSchedule struct {
	CancellationFeeSen, NoShowFeeSen, WaitingPerMinSen int64
	// CommissionBP is the platform's commission in basis points of the surged fare, also
	// taken from cancellation fees (TRP-BR-03).
	CommissionBP int32
}

// Commission is the platform's share of a fee, rounded half up.
func (f FeeSchedule) Commission(feeSen int64) int64 {
	return (feeSen*int64(f.CommissionBP) + 5000) / 10000
}

// Fees returns the fees a quote was priced with: of its city and tier, at its version.
type Fees interface {
	Schedule(ctx context.Context, q domain.Quote) (FeeSchedule, error)
}

// Fares finalises a fare (pricing.FinalizeFare) from the stored quote snapshot and, when
// the trace was matched, the trip's actuals (nil: pricing keeps the upfront fare).
type Fares interface {
	Finalize(ctx context.Context, snapshot []byte, billableWaiting time.Duration, actuals *pricingv1.Actuals) (*pricingv1.FareBreakdown, error)
}

// Actuals map-matches a trip's GPS trace for its final fare (trip TSD §5.3 step 2):
// location.GetTrace up to the final seq, the points from the start of the ride, then
// maps.MatchTrace. nil and no error means the trace cannot be matched (too sparse, no
// road, never complete) and the fare stays upfront (PRC-BR-04). An Unavailable error is
// retried by the consumer; the sweeper falls back after TRP-P-08.
type Actuals interface {
	Actuals(ctx context.Context, tripID string, finalSeq int64, startedAt time.Time) (*pricingv1.Actuals, error)
}

// FareWaiter lets CompleteTrip wait for the fare (trip TSD §5.3 step 3). Optional.
type FareWaiter interface {
	// Watch returns a channel closed when the trip's fare is settled; stop releases it.
	Watch(tripID string) (settled <-chan struct{}, stop func())
}

// Positions returns a driver's last known position (location.GetPosition). Optional:
// without it every arrival is recorded as ARRIVAL_UNVERIFIED.
type Positions interface {
	Position(ctx context.Context, driverID string) (Car, time.Time, error)
}

// Paths returns where a trip's drivers have been, oldest first (location.GetTrace, without
// waiting). Optional: without it no driver is known to drive away (TRP-BR-04).
type Paths interface {
	Path(ctx context.Context, tripID string) ([]Seen, error)
}

// Seen is a place a driver was at.
type Seen struct {
	At   domain.LatLng
	When time.Time
}

// Car is where a driver's car is and how it moves.
type Car struct {
	At domain.LatLng
	// HeadingDeg is 0..360 from north; nil when the phone does not know it.
	HeadingDeg           *uint32
	SpeedDmps, AccuracyM uint32
}

// Route is a road route between two points.
type Route struct {
	Polyline             string // encoded, precision 6
	DistanceM, DurationS int32
	Turns                []Turn // only when asked for, and switched on in maps
}

// Turn is a place on the line and what to do there (maps TSD §5.8).
type Turn struct {
	AtIndex, EndIndex int32
	Kind              string
	Road              string
	RouteNumbers      []string
	ExitNumber        string
	Toward            []string
	RoundaboutExit    int32
	Lanes             []Lane
}

// Lane is one lane before a turn.
type Lane struct {
	Arrows []string
	Use    bool
}

// Places names a point (maps.ReverseGeocode); the zero Place when nothing is known near it. Optional:
// without it trips have no names.
type Places interface {
	PlaceAt(ctx context.Context, p domain.LatLng) (domain.Place, error)
}

// Routes finds the road from a car to a point (maps.Route). Optional: without it there is no live
// route. false and no error means there is no route worth drawing: no road, or only the
// straight-line fallback.
type Routes interface {
	Route(ctx context.Context, from Car, to domain.LatLng, turns bool) (Route, bool, error)
}
