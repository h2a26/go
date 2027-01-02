package domain

import (
	"time"

	"github.com/h2a26/go/services/dispatch/internal/geo"
)

// Job states (dispatch TSD §4).
const (
	JobSearching = "SEARCHING"
	JobAssigned  = "ASSIGNED"
	JobNoDriver  = "NO_DRIVER"
	JobCancelled = "CANCELLED"
)

// Job is a trip that needs a driver, in one search round.
type Job struct {
	ID            string
	Type          string // RIDE
	Round         int32
	RegionID      int32
	State         string
	Priority      bool
	City, Tier    string
	Pickup        geo.Point
	Dropoff       geo.Point
	PaymentIsCash bool
	RiderID       string
	Excluded      []string
	RequestedAt   time.Time
	DeadlineAt    time.Time
	CreatedAt     time.Time

	// Offer terms (DSP-FR-04).
	EstEarningsSen int64
	DistanceM      int32
	DurationS      int32
	SurgeX10       int32
	// The parts of town of the two points, such as "Bangsar"; empty when not known.
	PickupAreaName, DropoffAreaName string
}

// Deadline is when a round requested at t gives up (TRP-BR-08).
func (p Params) Deadline(requestedAt time.Time) time.Time { return requestedAt.Add(p.SearchTimeout) }

// Before orders the region's queue: priority jobs first (DSP-BR-07), then oldest first.
func (j Job) Before(o Job) bool {
	if j.Priority != o.Priority {
		return j.Priority
	}
	if !j.RequestedAt.Equal(o.RequestedAt) {
		return j.RequestedAt.Before(o.RequestedAt)
	}
	return j.ID < o.ID
}
