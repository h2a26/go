package app

import (
	"context"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/trip/internal/domain"
)

// Legs of a live route.
const (
	LegToPickup  = "TO_PICKUP"
	LegToDropoff = "TO_DROPOFF"
)

// liveRouteFresh is how old the driver's position may be for a live route (trip TSD §5.6).
const liveRouteFresh = 60 * time.Second

// LiveRoute is the road from the driver to where they go now.
type LiveRoute struct {
	Leg string
	Route
	PositionAt time.Time
}

// LiveRoute answers the trip's rider and driver with the road ahead, or nil when there is none
// to show (trip TSD §5.6): the apps keep the line they have, so a missing position or a failing
// neighbour is no error. Position and line are personal data and never logged.
func (s *Service) LiveRoute(ctx context.Context, tripID, userID string) (*LiveRoute, error) {
	t, err := s.Store.Trip(ctx, tripID)
	if err != nil {
		return nil, err
	}
	if userID == "" || (userID != t.RiderID && userID != t.DriverID) {
		return nil, apperr.New(apperr.NotFound, domain.ReasonTripNotFound, "trip not found")
	}
	out := &LiveRoute{}
	var to domain.LatLng
	switch t.State {
	case domain.DriverAssigned:
		out.Leg, to = LegToPickup, t.Quote.Pickup
	case domain.OnTrip:
		out.Leg, to = LegToDropoff, t.Quote.Dropoff
	default:
		return nil, nil
	}
	if s.Positions == nil || s.Routes == nil {
		return nil, nil
	}
	none := func(result string, err error) (*LiveRoute, error) {
		s.countLiveRoute(ctx, result)
		if err != nil {
			slog.WarnContext(ctx, "no live route", obs.TripID(t.ID), slog.String("result", result), obs.Err(err))
		}
		return nil, nil
	}
	from, at, err := s.Positions.Position(ctx, t.DriverID)
	if err != nil && apperr.KindOf(err) != apperr.NotFound {
		return none("location_error", err)
	}
	if err != nil || s.Clock.Now().Sub(at) > liveRouteFresh {
		return none("no_position", nil)
	}
	r, ok, err := s.Routes.Route(ctx, from, to)
	if err != nil {
		return none("maps_error", err)
	}
	if !ok {
		return none("no_route", nil)
	}
	s.countLiveRoute(ctx, "ok")
	out.Route, out.PositionAt = r, at
	return out, nil
}

func (s *Service) countLiveRoute(ctx context.Context, result string) {
	s.liveRoutes.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
}
