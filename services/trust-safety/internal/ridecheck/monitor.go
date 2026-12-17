// Package ridecheck detects the ride-check conditions of SAF-FR-05 from a trip's pings
// (trust-safety TSD §5.3, §13.6): a long stop and a deviation from the planned route. It
// holds state only for drivers on a trip, in memory; ts-ridecheck feeds it the pings and
// the trips of the partitions it owns.
package ridecheck

import (
	"sync"
	"time"

	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/services/trust-safety/internal/domain"
)

// Trip is a trip under ride check.
type Trip struct {
	DriverID, TripID, RiderID string
	Route                     []geo.Point // planned route; empty: no deviation check
}

// Detection is a condition met on a trip.
type Detection struct {
	Trip Trip
	Kind string
	At   time.Time
}

// Thresholds are SAF-P-03 and SAF-P-04.
type Thresholds struct {
	LongStop   time.Duration
	DeviationM float64
}

const (
	// stoppedKmh: slower than this counts as stopped (§5.3).
	stoppedKmh = 3.0
	// offRouteFor: off the route this long counts as a deviation (§5.3).
	offRouteFor = 2 * time.Minute
)

type state struct {
	trip          Trip
	last          geo.Point // previous ping, for a speed the device did not report
	lastAt        time.Time
	slowSince     time.Time // zero while moving
	offSince      time.Time // zero while on the route
	lastDetection map[string]time.Time
}

// Monitor is the per-instance state. Safe for concurrent use: the partitions of both topics
// are handled in parallel.
type Monitor struct {
	mu    sync.Mutex
	trips map[string]*state // by driver
}

// NewMonitor returns an empty monitor.
func NewMonitor() *Monitor { return &Monitor{trips: map[string]*state{}} }

// Start begins watching a trip; a repeat for the same trip keeps its state.
func (m *Monitor) Start(t Trip) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.trips[t.DriverID]; ok && s.trip.TripID == t.TripID {
		return
	}
	m.trips[t.DriverID] = &state{trip: t, lastDetection: map[string]time.Time{}}
}

// End stops watching the driver's trip, if it is that trip.
func (m *Monitor) End(driverID, tripID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.trips[driverID]; ok && s.trip.TripID == tripID {
		delete(m.trips, driverID)
	}
}

// Forget drops every trip of drivers for which keep returns false (partitions revoked).
func (m *Monitor) Forget(keep func(driverID string) bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for d := range m.trips {
		if !keep(d) {
			delete(m.trips, d)
		}
	}
}

// Watching is the number of trips held.
func (m *Monitor) Watching() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.trips)
}

// Ping applies one ping of a driver and returns the conditions met by it. A condition is
// reported once and then not again for its kind on the trip for domain.RideCheckRepeat.
// speedKmh is the device's; when it reports none (0) the speed since the previous ping is
// used, so a phone without a speed reading never looks stopped while it moves.
func (m *Monitor) Ping(driverID string, p geo.Point, speedKmh float64, at time.Time, th Thresholds) []Detection {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.trips[driverID]
	if !ok {
		return nil
	}
	var out []Detection
	fire := func(kind string) {
		if last, ok := s.lastDetection[kind]; ok && at.Sub(last) < domain.RideCheckRepeat {
			return
		}
		s.lastDetection[kind] = at
		out = append(out, Detection{Trip: s.trip, Kind: kind, At: at})
	}

	if speedKmh <= 0 && !s.lastAt.IsZero() && at.After(s.lastAt) {
		speedKmh = geo.Distance(s.last, p) / at.Sub(s.lastAt).Hours() / 1000
	}
	s.last, s.lastAt = p, at
	if speedKmh < stoppedKmh {
		if s.slowSince.IsZero() {
			s.slowSince = at
		} else if at.Sub(s.slowSince) > th.LongStop {
			fire(domain.CheckLongStop)
		}
	} else {
		s.slowSince = time.Time{}
	}

	if len(s.trip.Route) > 1 && th.DeviationM > 0 {
		if geo.DistanceToPath(p, s.trip.Route) > th.DeviationM {
			if s.offSince.IsZero() {
				s.offSince = at
			} else if at.Sub(s.offSince) >= offRouteFor {
				fire(domain.CheckRouteDeviation)
			}
		} else {
			s.offSince = time.Time{}
		}
	}
	return out
}

// Unfire takes back a detection the caller could not record, so the next ping (the
// consumer's retry) reports it again.
func (m *Monitor) Unfire(driverID, kind string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.trips[driverID]; ok {
		delete(s.lastDetection, kind)
	}
}

// Snooze takes back a long stop the caller let pass (a jammed cell): it is looked at again
// after another SAF-P-03 from at.
func (m *Monitor) Snooze(driverID string, at time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.trips[driverID]; ok {
		delete(s.lastDetection, domain.CheckLongStop)
		if !s.slowSince.IsZero() {
			s.slowSince = at
		}
	}
}
