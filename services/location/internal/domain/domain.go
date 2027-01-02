// Package domain holds the location service's rules, free of Valkey and Kafka: trip
// phases and the state each one implies (TSD §5.4), the reconciler's decision table
// (§5.5), trace points (§5.3) and the parameters.
package domain

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/h2a26/go/internal/driverstate"
)

// Params are the location parameters (TSD §8). Search caps come from dispatch.
type Params struct {
	Ping driverstate.PingLimits
	// PruneEvery: one ping in PruneEvery also prunes its cell set by score.
	PruneEvery int

	NearbyLimit     int
	NearbyMaxAge    time.Duration
	NearbyRadiusM   float64
	MaxRadiusM      float64
	SupplyPerTier   int
	FreshFor        time.Duration // a position older than this is not live (ADR-0004: 15 s)
	FanoutEvery     time.Duration // DriverPosition to the rider, per trip
	FanoutTTL       time.Duration // DriverPosition expiry (gateway TSD §4.1: 10 s)
	TripCacheTTL    time.Duration // the trace recorder's copy of drvtrip
	TraceTTL        time.Duration
	TripActiveTTL   time.Duration // drvtrip while the trip runs (a safety net, not a timer)
	TripEndedTTL    time.Duration // drvtrip after the trip, for late points and redeliveries
	TraceMaxWait    time.Duration
	ViewportJitterM float64
	ViewportCap     int
	ViewportTTL     time.Duration
	ViewportLock    time.Duration
	SupplyTTL       time.Duration
	CreateTTL       time.Duration // a hash the reconciler creates waits this long for a ping
}

// DefaultParams are the TSD's values.
func DefaultParams() Params {
	return Params{
		Ping: driverstate.DefaultPingLimits(), PruneEvery: 16,
		NearbyLimit: 20, NearbyMaxAge: 15 * time.Second, NearbyRadiusM: 6000, MaxRadiusM: 20000, SupplyPerTier: 5,
		FreshFor: 15 * time.Second, FanoutEvery: 2 * time.Second, FanoutTTL: 10 * time.Second,
		TripCacheTTL: 3 * time.Second, TraceTTL: 24 * time.Hour, TripActiveTTL: 12 * time.Hour, TripEndedTTL: time.Hour,
		TraceMaxWait: 5 * time.Second, ViewportJitterM: 50, ViewportCap: 30, ViewportTTL: 3 * time.Second,
		ViewportLock: 2 * time.Second, SupplyTTL: 30 * time.Minute, CreateTTL: 60 * time.Second,
	}
}

// Phase is where a driver is in a trip, as drvtrip:{driver} records it.
type Phase string

// Phases, in order.
const (
	PhaseNone     Phase = ""
	PhaseAssigned Phase = "assigned"
	PhaseArrived  Phase = "arrived"
	PhaseOnTrip   Phase = "on_trip"
	PhaseEnded    Phase = "ended"
)

var phaseRank = map[Phase]int{PhaseAssigned: 1, PhaseArrived: 2, PhaseOnTrip: 3, PhaseEnded: 4}

// Rank orders phases of one trip; 0 for none.
func (p Phase) Rank() int { return phaseRank[p] }

// Active reports whether the driver is on the trip (rider tracking runs).
func (p Phase) Active() bool { return p == PhaseAssigned || p == PhaseArrived || p == PhaseOnTrip }

// DriverTrip is drvtrip:{driver}.
type DriverTrip struct {
	TripID  string
	RiderID string
	Phase   Phase
	// FinalSeq is TripCompleted.final_seq: late points up to it still go to the trace.
	FinalSeq uint64
	// Round is the assignment's search_round: a driver can get the same trip twice.
	Round int
}

// Records reports whether a point with seq belongs in this trip's trace.
func (t DriverTrip) Records(seq uint64) bool {
	return t.TripID != "" && (t.Phase.Active() || (t.Phase == PhaseEnded && seq <= t.FinalSeq))
}

// Transition is the state CAS a phase implies (TSD §5.4).
type Transition struct {
	From   []driverstate.State
	To     driverstate.State
	Honour bool // honour pending_offline
}

// TransitionTo returns the CAS for entering phase p. A DriverAssigned moves the driver
// from available or unknown as well as offered: the assignment in trip's database is
// authoritative (ADR-0009), and a driver left available would be offered other trips.
// For the same reason TripStarted also moves a driver still en_route_pickup (trip only
// starts after arrival, so the arrival's CAS was lost, e.g. to a cache flush).
func TransitionTo(p Phase) Transition {
	switch p {
	case PhaseAssigned:
		return Transition{From: []driverstate.State{driverstate.Offered, driverstate.Available, driverstate.Unknown}, To: driverstate.EnRoutePickup}
	case PhaseArrived:
		return Transition{From: []driverstate.State{driverstate.EnRoutePickup}, To: driverstate.Arrived}
	case PhaseOnTrip:
		return Transition{From: []driverstate.State{driverstate.Arrived, driverstate.EnRoutePickup}, To: driverstate.OnTrip}
	case PhaseEnded:
		return Transition{From: []driverstate.State{driverstate.EnRoutePickup, driverstate.Arrived, driverstate.OnTrip}, To: driverstate.Available, Honour: true}
	}
	return Transition{}
}

// PhaseOfTripState maps trip's state names to phases; PhaseNone for a trip the driver
// is not on any more.
func PhaseOfTripState(s string) Phase {
	switch s {
	case "DRIVER_ASSIGNED":
		return PhaseAssigned
	case "DRIVER_ARRIVED":
		return PhaseArrived
	case "ON_TRIP":
		return PhaseOnTrip
	}
	return PhaseNone
}

// StateOf is the driver state for an active phase.
func StateOf(p Phase) driverstate.State {
	switch p {
	case PhaseAssigned:
		return driverstate.EnRoutePickup
	case PhaseArrived:
		return driverstate.Arrived
	case PhaseOnTrip:
		return driverstate.OnTrip
	}
	return driverstate.Missing
}

// Facts are what the reconciler learns from trip and driver-supply.
type Facts struct {
	Phase          Phase // of the driver's active trip; PhaseNone when there is none
	Online         bool
	PendingOffline bool
}

// Decision is the reconciler's verdict.
type Decision struct {
	To driverstate.State
	// Leave: do not touch the state (an offer is dispatch's to expire).
	Leave bool
}

// Decide is the decision table of TSD §5.5.
func Decide(cur driverstate.State, f Facts) Decision {
	switch {
	case f.Phase.Active():
		return Decision{To: StateOf(f.Phase)}
	case cur == driverstate.Offered && f.Online:
		return Decision{Leave: true}
	case f.Online && !f.PendingOffline:
		return Decision{To: driverstate.Available}
	default:
		return Decision{To: driverstate.Offline}
	}
}

// TracePoint is one point of a trip's trace.
type TracePoint struct {
	Seq          uint64
	LatE7, LngE7 int32
	AtMs         int64
	AccuracyM    uint32
	// Round is the search_round of the driver's assignment: each phone counts its own Seq.
	Round int
}

// Encode is the trace list's element format: "seq:lat:lng:at:acc:round".
func (p TracePoint) Encode() string {
	return fmt.Sprintf("%d:%d:%d:%d:%d:%d", p.Seq, p.LatE7, p.LngE7, p.AtMs, p.AccuracyM, p.Round)
}

// DecodeTracePoint parses Encode's format, and points written before they had a round.
func DecodeTracePoint(s string) (TracePoint, error) {
	f := strings.Split(s, ":")
	if len(f) != 5 && len(f) != 6 {
		return TracePoint{}, fmt.Errorf("trace point %q: want 6 fields", s)
	}
	var p TracePoint
	var err error
	n := func(i, bits int) int64 {
		v, e := strconv.ParseInt(f[i], 10, bits)
		if e != nil && err == nil {
			err = fmt.Errorf("trace point %q: %w", s, e)
		}
		return v
	}
	seq, e := strconv.ParseUint(f[0], 10, 64)
	if e != nil {
		return TracePoint{}, fmt.Errorf("trace point %q: %w", s, e)
	}
	p.Seq, p.LatE7, p.LngE7, p.AtMs, p.AccuracyM = seq, int32(n(1, 32)), int32(n(2, 32)), n(3, 64), uint32(n(4, 33))
	if len(f) == 6 {
		p.Round = int(n(5, 32))
	}
	return p, err
}

// SortTrace orders points by round, then seq, and drops duplicates (redelivered pings),
// keeping the first copy (TSD §5.3). Round first, because each driver's phone counts its
// own seq: the same seq in two rounds is two points.
func SortTrace(ps []TracePoint) []TracePoint {
	slices.SortStableFunc(ps, func(a, b TracePoint) int {
		return cmp.Or(cmp.Compare(a.Round, b.Round), cmp.Compare(a.Seq, b.Seq))
	})
	return slices.CompactFunc(ps, func(a, b TracePoint) bool { return a.Round == b.Round && a.Seq == b.Seq })
}
