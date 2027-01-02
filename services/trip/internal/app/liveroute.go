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
	leg, to := legOf(t)
	if leg == "" || s.Positions == nil || s.Routes == nil {
		return nil, nil
	}
	car, at, err := s.Positions.Position(ctx, t.DriverID)
	switch {
	case err != nil && apperr.KindOf(err) != apperr.NotFound:
		s.noRoute(ctx, t.ID, kindLive, "location_error", err)
	case err != nil || s.Clock.Now().Sub(at) > liveRouteFresh:
		s.noRoute(ctx, t.ID, kindLive, "no_position", nil)
	default:
		return s.roadAhead(ctx, t.ID, kindLive, leg, car, at, to), nil
	}
	return nil, nil
}

// Navigation answers the trip's driver with the road ahead and its turns, from the phone's own
// position: after a wrong turn the one the server knows is seconds behind (trip TSD §5.7). The
// position is used for this answer only. nil when there is no road to show, as in LiveRoute.
func (s *Service) Navigation(ctx context.Context, tripID, driverID string, car Car) (*LiveRoute, error) {
	t, err := s.Store.Trip(ctx, tripID)
	if err != nil {
		return nil, err
	}
	if driverID == "" || driverID != t.DriverID {
		return nil, apperr.New(apperr.NotFound, domain.ReasonTripNotFound, "trip not found")
	}
	leg, to := legOf(t)
	if leg == "" || s.Routes == nil {
		return nil, nil
	}
	return s.roadAhead(ctx, t.ID, kindNavigation, leg, car, s.Clock.Now(), to), nil
}

// What a route was asked for, in rh_trip_live_routes_total.
const (
	kindLive       = "live"
	kindNavigation = "navigation"
	kindCancel     = "cancel" // is the driver late? (TRP-BR-04)
)

// legOf says where the driver goes now; no leg while they go nowhere.
func legOf(t *domain.Trip) (string, domain.LatLng) {
	switch t.State {
	case domain.DriverAssigned:
		return LegToPickup, t.Quote.Pickup
	case domain.OnTrip:
		return LegToDropoff, t.Quote.Dropoff
	}
	return "", domain.LatLng{}
}

func (s *Service) roadAhead(ctx context.Context, tripID, kind, leg string, car Car, at time.Time, to domain.LatLng) *LiveRoute {
	r, ok, err := s.Routes.Route(ctx, car, to, kind == kindNavigation)
	if err != nil {
		s.noRoute(ctx, tripID, kind, "maps_error", err)
		return nil
	}
	if !ok {
		s.noRoute(ctx, tripID, kind, "no_route", nil)
		return nil
	}
	s.countRoute(ctx, kind, "ok")
	return &LiveRoute{Leg: leg, Route: r, PositionAt: at}
}

func (s *Service) noRoute(ctx context.Context, tripID, kind, result string, err error) {
	s.countRoute(ctx, kind, result)
	if err != nil {
		slog.WarnContext(ctx, "no live route", obs.TripID(tripID), slog.String("kind", kind), slog.String("result", result), obs.Err(err))
	}
}

func (s *Service) countRoute(ctx context.Context, kind, result string) {
	s.liveRoutes.Add(ctx, 1, metric.WithAttributes(attribute.String("kind", kind), attribute.String("result", result)))
}
