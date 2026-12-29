package app

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/h2a26/go/internal/obs"
)

// How long one arrival time serves a shared trip's page, and how long the page waits for it.
// The page asks every few seconds and anyone may hold the link, so the road is not worked out
// again for each request (TSD §5.2).
const (
	arrivalFresh = 30 * time.Second
	arrivalWait  = 500 * time.Millisecond
	arrivalsMax  = 10_000
)

// arrivals keeps the last answer per trip, "not known" included.
type arrivals struct {
	mu sync.Mutex
	m  map[string]arrival
}

type arrival struct {
	state   string
	at      time.Time
	expires time.Time
}

func (a *arrivals) get(tripID, state string, now time.Time) (time.Time, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	v, ok := a.m[tripID]
	if !ok || v.state != state || !now.Before(v.expires) {
		return time.Time{}, false
	}
	return v.at, true
}

func (a *arrivals) put(tripID, state string, at, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.m == nil || len(a.m) >= arrivalsMax {
		a.m = map[string]arrival{} // rarely: every entry is worthless after half a minute
	}
	a.m[tripID] = arrival{state: state, at: at, expires: now.Add(arrivalFresh)}
}

// arrival is when a shared trip's car arrives: at the pickup while the driver is on the way
// there, at the destination during the ride. Zero when not known: the page shows no time.
func (s *Service) arrival(ctx context.Context, tripID string, t Trip) time.Time {
	if t.State != "DRIVER_ASSIGNED" && t.State != "ON_TRIP" {
		return time.Time{}
	}
	now := s.now()
	if at, ok := s.arrivals.get(tripID, t.State, now); ok {
		return at
	}
	ctx, cancel := context.WithTimeout(ctx, arrivalWait)
	defer cancel()
	at, err := s.Trips.Arrival(ctx, tripID, t.RiderID)
	if err != nil {
		slog.WarnContext(ctx, "shared trip without an arrival time", obs.TripID(tripID), obs.Err(err))
		at = time.Time{}
	}
	s.arrivals.put(tripID, t.State, at, now)
	return at
}
