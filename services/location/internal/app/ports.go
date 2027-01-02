// Package app is the location service's use cases: indexing pings, recording traces and
// tracking, applying trip and supply events to driver state, reconciling state after
// cache loss, sampling supply, and the query API (location TSD).
package app

import (
	"context"
	"time"

	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/services/location/internal/domain"
)

// Index is the live geo index and driver state in valkey-geo (TSD §3). State changes go
// through internal/driverstate's scripts.
type Index interface {
	IndexPing(ctx context.Context, p driverstate.Ping, l driverstate.PingLimits, prune bool) (driverstate.PingResult, error)
	Positions(ctx context.Context, driverIDs []string) ([]driverstate.Position, error)
	// CellMembers returns, per cell, the drivers last seen there at or after since.
	CellMembers(ctx context.Context, cells []string, since time.Time) ([][]string, error)
	CAS(ctx context.Context, driverID string, c driverstate.CAS) (driverstate.Result, error)
	Force(ctx context.Context, driverID string, ver int64, c driverstate.CAS) (driverstate.Result, error)
	SetAttrs(ctx context.Context, driverID string, a driverstate.Attrs) (bool, error)
	// ScanDrivers calls fn with batches of every driver hash (the supply sampler).
	ScanDrivers(ctx context.Context, fn func([]driverstate.Position) error) error
}

// Trips is drvtrip:{driver}.
type Trips interface {
	DriverTrip(ctx context.Context, driverID string) (domain.DriverTrip, error)
	SetDriverTrip(ctx context.Context, driverID string, t domain.DriverTrip, ttl time.Duration) error
	DeleteDriverTrip(ctx context.Context, driverID string) error
	// DriversOnTrips lists drivers whose drvtrip is in an active phase (reconciler sweep).
	DriversOnTrips(ctx context.Context) ([]string, error)
}

// Traces are trace:{trip}, trace:{trip}:hi and trace:{trip}:round.
type Traces interface {
	// AppendTrace adds a point and raises the high seq of the newest round; newest reports
	// that the point is above the previous high, so it is the rider's latest position.
	AppendTrace(ctx context.Context, tripID string, p domain.TracePoint, ttl time.Duration) (hi uint64, newest bool, err error)
	Trace(ctx context.Context, tripID string) ([]domain.TracePoint, uint64, error)
	// WaitTraceHigh returns once the high seq reaches until or ctx ends, whichever is
	// first, with the high seq then.
	WaitTraceHigh(ctx context.Context, tripID string, until uint64) (uint64, error)
	ExpireTrace(ctx context.Context, tripID string, ttl time.Duration) error
}

// ReconcileQueue is reco:q, drivers whose state needs checking.
type ReconcileQueue interface {
	Enqueue(ctx context.Context, driverID, cause string) error
}

// Viewports cache snapshots in vp8:{cell}:{tier}.
type Viewports interface {
	Viewport(ctx context.Context, cell8, tier string) ([]byte, bool, error)
	// LockViewport takes the single-flight lock for building one snapshot.
	LockViewport(ctx context.Context, cell8, tier string, ttl time.Duration) (bool, error)
	StoreViewport(ctx context.Context, cell8, tier string, snapshot []byte, ttl time.Duration) error
}

// SupplySamples are sup7:{cell7}:{minute}.
type SupplySamples interface {
	WriteSupply(ctx context.Context, minute time.Time, counts map[string]map[string]int, ttl time.Duration) error
}

// ActiveTrip is trip's view of the driver's current assignment.
type ActiveTrip struct {
	TripID  string // "" when none
	RiderID string
	State   string // trip state, e.g. ON_TRIP
	Round   int    // the trip's search_round, the one this driver was assigned in
}

// TripService is the trip service (GetActiveAssignment, GetTrip).
type TripService interface {
	ActiveTrip(ctx context.Context, driverID string) (ActiveTrip, error)
}

// SupplyStatus is driver-supply's GetOnlineStatus.
type SupplyStatus struct {
	Online         bool
	TierMask       uint32
	CashOK         bool
	PendingOffline bool
}

// SupplyService is the driver-supply service.
type SupplyService interface {
	OnlineStatus(ctx context.Context, driverID string) (SupplyStatus, error)
}

// Outbound sends DriverPosition to riders on device.outbound.v1 (TSD §4). Best effort
// and asynchronous: a lost position is replaced by the next one 2 s later.
type Outbound interface {
	DriverPosition(ctx context.Context, riderID, tripID string, p driverstate.Position, expires time.Time)
}
