package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/trip/internal/domain"
)

// A driver drives away from the pickup (TRP-BR-04) when every position of the last awayFor is
// farther from it than the one before, give or take awayDriftM of GPS, and together at least awayM.
const (
	awayFor    = 2 * time.Minute
	awayM      = 300
	awayDriftM = 30
	// awayFresh is how old the latest position may be: an older one says nothing about now.
	awayFresh = 30 * time.Second
)

// whoIsLate completes c with what location and maps know of a driver on the way. They are asked
// only when a fee is due otherwise, and never fail the cancel: when they cannot tell, the clock
// decides alone (trip TSD §5.4). Positions are personal data and never logged.
func (s *Service) whoIsLate(ctx context.Context, t *domain.Trip, p domain.Params, c *domain.RiderCancel) {
	now := s.Clock.Now()
	if t.State != domain.DriverAssigned || c.Reason == domain.ReasonDriverAsked ||
		now.Sub(t.AssignedAt) <= p.FreeCancelWindow || t.LateBy(time.Time{}, now) > p.ETAGrowthFree {
		return
	}
	if s.Paths != nil {
		path, err := s.Paths.Path(ctx, t.ID)
		if err != nil && apperr.KindOf(err) != apperr.NotFound {
			slog.WarnContext(ctx, "cancel decided without the driver's path", obs.TripID(t.ID), obs.Err(err))
		}
		if c.DroveAway = droveAway(path, t.Quote.Pickup, t.AssignedAt, now); c.DroveAway {
			return
		}
	}
	if t.PickupETAS == 0 || s.Positions == nil || s.Routes == nil {
		return
	}
	car, at, err := s.Positions.Position(ctx, t.DriverID)
	if err != nil || now.Sub(at) > liveRouteFresh {
		if err != nil && apperr.KindOf(err) != apperr.NotFound {
			slog.WarnContext(ctx, "cancel decided without the driver's position", obs.TripID(t.ID), obs.Err(err))
		}
		return
	}
	if r := s.roadAhead(ctx, t.ID, kindCancel, LegToPickup, car, at, t.Quote.Pickup); r != nil {
		c.Arriving = now.Add(time.Duration(r.DurationS) * time.Second)
	}
}

// droveAway looks at the positions of this trip's driver, who has had it since assigned.
func droveAway(path []Seen, pickup domain.LatLng, assigned, now time.Time) bool {
	start := -1
	for i, p := range path {
		if !p.When.Before(assigned) && !p.When.After(now.Add(-awayFor)) {
			start = i
		}
	}
	if start < 0 || now.Sub(path[len(path)-1].When) > awayFresh {
		return false // less than 2 minutes of positions, or none of late
	}
	first := distanceM(path[start].At, pickup)
	before := first
	for _, p := range path[start+1:] {
		d := distanceM(p.At, pickup)
		if d < before-awayDriftM {
			return false
		}
		before = max(before, d)
	}
	return before-first >= awayM
}

// Waiting is the clock at the pickup with its price, or nil when nobody waits (trip TSD §5.8).
func (s *Service) Waiting(ctx context.Context, t *domain.Trip) *domain.Waiting {
	if t.State != domain.DriverArrived {
		return nil
	}
	p, err := s.rules(ctx, t)
	if err != nil { // no clock for now is better than a wrong one
		slog.WarnContext(ctx, "trip without its waiting clock", obs.TripID(t.ID), obs.Err(err))
		return nil
	}
	w, ok := t.Waiting(p)
	if !ok {
		return nil
	}
	sched, err := s.Fees.Schedule(ctx, t.Quote)
	if err != nil {
		slog.WarnContext(ctx, "waiting clock without its price", obs.TripID(t.ID), obs.Err(err))
	}
	w.PerMinuteSen = sched.WaitingPerMinSen
	return &w
}
