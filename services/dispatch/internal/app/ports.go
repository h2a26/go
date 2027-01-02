package app

import (
	"context"
	"time"

	"google.golang.org/protobuf/proto"

	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	"github.com/h2a26/go/services/dispatch/internal/domain"
	"github.com/h2a26/go/services/dispatch/internal/geo"
)

// Event is one outbox row. Partition, when set, overrides key hashing: the job topic's
// partition is the job's dispatch region.
type Event struct {
	Topic     string
	Key       string
	Partition *int32
	Payload   proto.Message
}

// Store opens transactions and serves reads of the dispatch schema.
type Store interface {
	Tx(ctx context.Context, fn func(Tx) error) error
	// Job reads a job without locking it; ok false when there is none.
	Job(ctx context.Context, id string) (domain.Job, bool, error)
	// OpenOffer is the job's open offer (OFFERED or ACCEPTING), or nil.
	OpenOffer(ctx context.Context, jobID string) (*domain.Offer, error)
	// OpenJobs are a region's jobs still SEARCHING or holding an open offer, for an owner
	// rebuilding its queue (TSD §5.1).
	OpenJobs(ctx context.Context, region int32) ([]string, error)
	// OfferedDrivers are the drivers offered a job in a round, whatever the outcome.
	OfferedDrivers(ctx context.Context, jobID string, round int32) ([]string, error)
	// ActiveOffer is the driver's open offer, or nil.
	ActiveOffer(ctx context.Context, driverID string) (*domain.Offer, error)
	Explain(ctx context.Context, jobID string) (domain.Job, []domain.Offer, []*dispatchv1.DecisionLogged, error)
	RecordDecision(ctx context.Context, d *dispatchv1.DecisionLogged) error
}

// Tx is the work one step does atomically. Lock methods take the row lock.
type Tx interface {
	LockJob(ctx context.Context, id string) (domain.Job, bool, error)
	InsertJob(ctx context.Context, j domain.Job) error
	UpdateJob(ctx context.Context, j domain.Job) error
	LockOffer(ctx context.Context, id string) (*domain.Offer, error)
	// LockOpenOffer is the job's open offer, or nil.
	LockOpenOffer(ctx context.Context, jobID string) (*domain.Offer, error)
	// LockDriverOffer is the driver's open offer, or nil.
	LockDriverOffer(ctx context.Context, driverID string) (*domain.Offer, error)
	// InsertOffer fails ALREADY_EXISTS (reason DRIVER_HAS_OFFER or JOB_HAS_OFFER) when
	// the driver or the job already has an open offer: the database's own guard.
	InsertOffer(ctx context.Context, o domain.Offer) error
	UpdateOffer(ctx context.Context, o domain.Offer) error
	Publish(ctx context.Context, events ...Event) error
}

// Store errors' reasons.
const (
	ReasonDriverHasOffer = "DRIVER_HAS_OFFER"
	ReasonJobHasOffer    = "JOB_HAS_OFFER"
)

// Supply finds drivers near a pickup (location.Nearby).
type Supply interface {
	Nearby(ctx context.Context, q NearbyQuery) ([]domain.Candidate, error)
}

// NearbyQuery is a location.Nearby request.
type NearbyQuery struct {
	Pickup   geo.Point
	Tier     string
	Limit    int
	MaxAge   time.Duration
	RadiusM  int
	CashOnly bool
}

// Maps gives pickup ETAs (maps.Matrix); nil or failing → straight-line estimates.
type Maps interface {
	ETAs(ctx context.Context, from []geo.Point, to geo.Point) ([]int, error)
}

// Locks is the driver's offered lock in valkey-geo (ADR-0009 L1).
type Locks interface {
	// Lock moves the driver available → offered if their state_ver is still ver;
	// returns the new version, or ok false when they changed or were taken.
	Lock(ctx context.Context, driverID string, ver int64, ttl time.Duration) (lockVer int64, ok bool, err error)
	// Release moves them back to available (offline if they asked to go offline), if the
	// state is still the one this lock set.
	Release(ctx context.Context, driverID string, lockVer int64) error
}

// Timeouts counts a driver's consecutive offer timeouts (dsp:to:{driver}, DSP-BR-05).
type Timeouts interface {
	Incr(ctx context.Context, driverID string) (int, error)
	Reset(ctx context.Context, driverID string) error
}

// Trips is trip's assignment API (ADR-0009 L2).
type Trips interface {
	Assign(ctx context.Context, jobID string, round int32, offerID, driverID, vehicleID string, pickupETAS int) error
	// Status is the trip's state, search round and driver.
	Status(ctx context.Context, jobID string) (TripStatus, error)
}

// TripStatus is what the ACCEPTING repair needs from trip.
type TripStatus struct {
	State    string
	Round    int32
	DriverID string
}

// Drivers is driver-supply.
type Drivers interface {
	// Vehicle is the vehicle the driver is online with.
	Vehicle(ctx context.Context, driverID string) (string, error)
	SetOffline(ctx context.Context, driverID, reason string) error
}

// Blocks is trust-safety's GetBlocks: the drivers a rider is blocked with (DSP-BR-06).
type Blocks interface {
	Blocked(ctx context.Context, riderID string) ([]string, error)
}

// Decisions publishes decision logs to the lake, best-effort.
type Decisions interface {
	Log(ctx context.Context, d *dispatchv1.DecisionLogged)
}
