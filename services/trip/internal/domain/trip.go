// Package domain holds the trip state machine and the cancellation-fee rules (FSD Trip
// Lifecycle §1, TRP-BR-01..08) as plain Go: no I/O, no clock, no protobuf. Every method
// that changes a trip checks the transition is legal, bumps Version, and reports whether
// anything changed, so a retried call is a no-op instead of an error.
package domain

import (
	"time"

	"github.com/h2a26/go/internal/apperr"
)

// State is the trip_state enum.
type State string

const (
	Searching            State = "SEARCHING"
	DriverAssigned       State = "DRIVER_ASSIGNED"
	DriverArrived        State = "DRIVER_ARRIVED"
	OnTrip               State = "ON_TRIP"
	CompletedPendingFare State = "COMPLETED_PENDING_FARE"
	Completed            State = "COMPLETED"
	NoDriverFound        State = "NO_DRIVER_FOUND"
	NoShow               State = "NO_SHOW"
	CancelledByRider     State = "CANCELLED_BY_RIDER"
	CancelledByOps       State = "CANCELLED_BY_OPS"
)

// Active reports whether the rider still has this trip: every state but the terminal ones.
func (s State) Active() bool {
	switch s {
	case Searching, DriverAssigned, DriverArrived, OnTrip, CompletedPendingFare:
		return true
	}
	return false
}

// HoldsDriver reports whether the trip occupies its driver (NFR §3 invariant 1). After
// completion the driver is free even though the fare is still pending.
func (s State) HoldsDriver() bool {
	return s == DriverAssigned || s == DriverArrived || s == OnTrip
}

// HoldsRider reports whether the rider may not book another trip (RID-BR-01). Completion
// frees the rider even though the fare is still pending (trip TSD §5.3).
func (s State) HoldsRider() bool {
	return s == Searching || s == DriverAssigned || s == DriverArrived || s == OnTrip
}

// Terminal reports whether no transition leaves s.
func (s State) Terminal() bool { return !s.Active() }

// PastTrip is a ride in the rider's list (RID-BR-06).
type PastTrip struct {
	ID                        string
	State                     State
	PickupPlace, DropoffPlace Place
	FinalFareSen              int64
	CancelFeeSen              int64
	CreatedAt, EndedAt        time.Time
}

// Actors of a cancellation.
const (
	ActorRider  = "RIDER"
	ActorDriver = "DRIVER"
	ActorOps    = "OPS"
	ActorSystem = "SYSTEM"
)

// Sources of a final fare (TSD §5.3).
const (
	FareSourcePriced   = "PRICED"   // pricing.FinalizeFare
	FareSourceFallback = "FALLBACK" // the upfront fare plus waiting, without pricing
)

// Review flags.
const (
	FlagArrivalUnverified = "ARRIVAL_UNVERIFIED"
	FlagDriverETAGrew     = "DRIVER_ETA_GREW"        // TRP-BR-04: rider cancel made free
	FlagDriverAsked       = "DRIVER_ASKED_TO_CANCEL" // TRP-BR-12: rider cancel made free
	FlagRiderClaims       = "RIDER_CLAIMS_OFTEN"     // TRP-P-09: the rider says so often
	FlagFareFallback      = "FARE_FALLBACK"          // trip TSD §5.3 step 4: upfront fare + waiting
	FlagFareUnpriced      = "FARE_UNPRICED"          // the quote snapshot cannot be priced even by the fallback
)

// ErrorInfo reasons (trip TSD §2).
const (
	ReasonIllegalTransition     = "ILLEGAL_TRANSITION"
	ReasonStaleSearchRound      = "STALE_SEARCH_ROUND"
	ReasonDriverAlreadyAssigned = "DRIVER_ALREADY_ASSIGNED"
	ReasonActiveTripExists      = "ACTIVE_TRIP_EXISTS"
	ReasonQuoteExpired          = "QUOTE_EXPIRED"
	ReasonQuoteInvalid          = "QUOTE_INVALID"
	ReasonQuoteAlreadyClaimed   = "QUOTE_ALREADY_CLAIMED"
	ReasonUnpaidBalance         = "UNPAID_BALANCE"
	ReasonNotAtPickup           = "NOT_AT_PICKUP"
	ReasonNoDriverFound         = "NO_DRIVER_FOUND"
	ReasonPINMismatch           = "PIN_MISMATCH"
	ReasonTripNotFound          = "TRIP_NOT_FOUND"
	ReasonCancelFeeChanged      = "CANCEL_FEE_CHANGED"
)

// LatLng is a WGS84 point in degrees × 1e7.
type LatLng struct{ LatE7, LngE7 int32 }

// Quote is what the rider booked: an immutable snapshot of a priced, signed quote.
type Quote struct {
	ID            string
	RiderID       string
	City, Tier    string
	RegionID      int32
	Pickup        LatLng
	PickupPointID string
	Dropoff       LatLng
	FareSen       int64
	ExpiresAt     time.Time
	// Offer terms (dispatch FSD §4): the driver's estimated net, the route and the surge.
	EstDriverNetSen      int64
	DistanceM, DurationS int32
	SurgeX10             int32
	// Snapshot is the signed quote as received, stored verbatim.
	Snapshot []byte
	// Carried are the earlier cash fees the quote collects (PAY-BR-13), for TripRequested;
	// not stored (the snapshot has them).
	Carried []Carried
	// PickupZones are the maps zones the pickup is in, and PriceVersion is the version of pricing's
	// parameters behind the quote. Read from the snapshot, like Carried.
	PickupZones  []string
	PriceVersion string
}

// Carried is an earlier trip's fee collected on this one.
type Carried struct {
	FromTripID, Kind string
	AmountSen        int64
}

// Place is what a point is called, for people (trip TSD §5.9); empty when that was not known at booking.
type Place struct {
	Name   string `json:"name"`
	Street string `json:"street,omitempty"`
	Area   string `json:"area,omitempty"` // the nearest suburb, or the town where there is none
	// DistanceM is from the point to the place: far from it, the point is only near the place.
	DistanceM int `json:"distance_m,omitempty"`
}

// Trip is one ride: the aggregate.
type Trip struct {
	ID, Code, RiderID   string
	DriverID, VehicleID string
	State               State
	Version             int
	SearchRound         int
	Quote               Quote
	PaymentMethod       string
	Note                string // the rider's, for the driver; personal data
	PickupPlace         Place  // personal data, like the points
	DropoffPlace        Place
	ReviewFlags         []string
	AssignedAt          time.Time // while the trip holds a driver
	PickupETAS          int       // of the offer the driver accepted, in seconds; 0 when not known
	WaitingStartedAt    time.Time // arrival
	StartedAt           time.Time
	CompletedAt         time.Time
	FinalSeq            int64
	FinalFareSen        int64
	FinalFare           []byte // the serialised rh.pricing.v1.FareBreakdown
	// The final fare's inputs (TSD §5.3): the serialised rh.pricing.v1.Actuals sent to
	// pricing (nil: none), the billable waiting, and PRICED or FALLBACK.
	FareActuals  []byte
	FareWaitingS int
	FareSource   string
	CancelActor  string
	CancelReason string
	CancelFeeSen int64
	// ParamsVersion is the parameter set version (trip@/v3) the trip was booked with. Its
	// cancellation fee, no-show and billable waiting follow that version, so a change never
	// touches a trip that is under way (ADR-0018).
	ParamsVersion string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// New books quote q for its rider. The trip starts SEARCHING in search round 1.
func New(id, code string, q Quote, paymentMethod string, now time.Time) (*Trip, error) {
	if now.After(q.ExpiresAt) {
		return nil, apperr.New(apperr.FailedPrecondition, ReasonQuoteExpired, "quote expired")
	}
	if q.RiderID == "" || q.City == "" || q.Tier == "" || len(q.Snapshot) == 0 {
		return nil, apperr.New(apperr.Invalid, ReasonQuoteInvalid, "quote is incomplete")
	}
	if paymentMethod == "" {
		return nil, apperr.New(apperr.Invalid, "", "payment_method_id is required")
	}
	return &Trip{ID: id, Code: code, RiderID: q.RiderID, State: Searching, Version: 1, SearchRound: 1,
		Quote: q, PaymentMethod: paymentMethod, CreatedAt: now, UpdatedAt: now}, nil
}

func illegal(t *Trip, action string) error {
	return apperr.New(apperr.FailedPrecondition, ReasonIllegalTransition, action+" while "+string(t.State))
}

func (t *Trip) changed(s State, now time.Time) {
	t.State = s
	t.Version++
	t.UpdatedAt = now
}

// Unpriced parks a pending fare that neither pricing nor the fallback can price: flagged
// FARE_UNPRICED for ops to settle, and left alone by the sweeper. Once only.
func (t *Trip) Unpriced(now time.Time) bool {
	if t.State != CompletedPendingFare || t.Flagged(FlagFareUnpriced) {
		return false
	}
	t.flag(FlagFareUnpriced)
	t.Version++
	t.UpdatedAt = now
	return true
}

// Flagged reports whether the trip carries review flag f.
func (t *Trip) Flagged(f string) bool {
	for _, x := range t.ReviewFlags {
		if x == f {
			return true
		}
	}
	return false
}

func (t *Trip) flag(f string) {
	for _, x := range t.ReviewFlags {
		if x == f {
			return
		}
	}
	t.ReviewFlags = append(t.ReviewFlags, f)
}

// Assign gives the trip to a driver who accepted an offer of search round round. An
// offer from an earlier round is void after a re-dispatch (STALE_SEARCH_ROUND). A retry
// for the same driver and round is a no-op. pickupETAS is the pickup time of that offer.
func (t *Trip) Assign(round int, driverID, vehicleID string, pickupETAS int, now time.Time) (bool, error) {
	if driverID == "" {
		return false, apperr.New(apperr.Invalid, "", "driver_id is required")
	}
	if round == t.SearchRound && t.DriverID == driverID && t.State != Searching {
		return false, nil
	}
	if t.State != Searching {
		return false, illegal(t, "assign")
	}
	if round != t.SearchRound {
		return false, apperr.New(apperr.FailedPrecondition, ReasonStaleSearchRound, "offer is from an earlier search round")
	}
	t.DriverID, t.VehicleID, t.AssignedAt, t.PickupETAS = driverID, vehicleID, now, max(pickupETAS, 0)
	t.changed(DriverAssigned, now)
	return true, nil
}

func (t *Trip) checkDriver(driverID string) error {
	if driverID == "" || driverID != t.DriverID {
		// Not this driver's trip: answer as if it did not exist, so IDs cannot be probed (conventions §5.1).
		return apperr.New(apperr.NotFound, ReasonTripNotFound, "trip not found")
	}
	return nil
}

// Arrive records the driver at pickup. unverified means location could not confirm the
// geofence, which is allowed and flagged (trip TSD §5.5).
func (t *Trip) Arrive(driverID string, unverified bool, now time.Time) (bool, error) {
	if err := t.checkDriver(driverID); err != nil {
		return false, err
	}
	switch t.State {
	case DriverArrived:
		return false, nil
	case DriverAssigned:
	default:
		return false, illegal(t, "arrive")
	}
	if unverified {
		t.flag(FlagArrivalUnverified)
	}
	t.WaitingStartedAt = now
	t.changed(DriverArrived, now)
	return true, nil
}

// Start begins the ride.
func (t *Trip) Start(driverID string, now time.Time) (bool, error) {
	if err := t.checkDriver(driverID); err != nil {
		return false, err
	}
	switch t.State {
	case OnTrip:
		return false, nil
	case DriverArrived:
	default:
		return false, illegal(t, "start")
	}
	t.StartedAt = now
	t.changed(OnTrip, now)
	return true, nil
}

// Complete ends the ride; the driver is free and the fare is finalised afterwards
// (TRP-BR-09).
func (t *Trip) Complete(driverID string, finalSeq int64, now time.Time) (bool, error) {
	if err := t.checkDriver(driverID); err != nil {
		return false, err
	}
	switch t.State {
	case CompletedPendingFare, Completed:
		return false, nil
	case OnTrip:
	default:
		return false, illegal(t, "complete")
	}
	t.FinalSeq, t.CompletedAt = finalSeq, now
	t.changed(CompletedPendingFare, now)
	return true, nil
}

// Waiting is the clock at the pickup (trip TSD §5.8).
type Waiting struct {
	StartedAt  time.Time
	PaidFrom   time.Time // TRP-BR-05
	NoShowFrom time.Time // TRP-BR-06
	// PerMinuteSen is 0 when it is not known.
	PerMinuteSen int64
}

// Waiting returns the clock while the driver waits at the pickup.
func (t *Trip) Waiting(p Params) (Waiting, bool) {
	if t.State != DriverArrived {
		return Waiting{}, false
	}
	grace, noShow := p.WaitingTimes(t.Quote)
	return Waiting{StartedAt: t.WaitingStartedAt, PaidFrom: t.WaitingStartedAt.Add(grace),
		NoShowFrom: t.WaitingStartedAt.Add(noShow)}, true
}

// BillableWaiting is the waiting time charged (PRC-BR-10): from arrival to start, after
// the grace period (TRP-P-04).
func (t *Trip) BillableWaiting(p Params) time.Duration {
	if t.WaitingStartedAt.IsZero() || t.StartedAt.IsZero() {
		return 0
	}
	grace, _ := p.WaitingTimes(t.Quote)
	return max(t.StartedAt.Sub(t.WaitingStartedAt)-grace, 0)
}

// Finalize settles the fare of a completed trip (trip TSD §5.3): COMPLETED_PENDING_FARE →
// COMPLETED. A trip already COMPLETED is left as it is, so a redelivered TripCompleted or a
// sweep racing the finaliser changes nothing.
func (t *Trip) Finalize(fareSen int64, breakdown []byte, flags []string, now time.Time) (bool, error) {
	switch t.State {
	case Completed:
		return false, nil
	case CompletedPendingFare:
	default:
		return false, illegal(t, "finalize the fare")
	}
	t.FinalFareSen, t.FinalFare = fareSen, breakdown
	for _, f := range flags {
		t.flag(f)
	}
	t.changed(Completed, now)
	return true, nil
}

// SearchExpired ends a search that found no driver (TRP-BR-08). A report for an earlier
// round, or after the trip moved on, changes nothing.
func (t *Trip) SearchExpired(round int, now time.Time) bool {
	if t.State != Searching || round != t.SearchRound {
		return false
	}
	t.changed(NoDriverFound, now)
	return true
}
