// Package grpcapi serves rh.trip.v1.TripService: it validates and translates requests,
// calls the app, and maps the result. Errors are apperr values; grpcx turns them into
// status codes with ErrorInfo reasons.
package grpcapi

import (
	"context"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/trip/internal/app"
	"github.com/h2a26/go/services/trip/internal/domain"
)

// Server implements tripv1.TripServiceServer.
type Server struct {
	tripv1.UnimplementedTripServiceServer
	App *app.Service
}

// ids checks that every named value is a UUID (the database columns are uuid).
func ids(kv ...string) error {
	for i := 0; i < len(kv); i += 2 {
		if _, err := uuid.Parse(kv[i+1]); err != nil {
			return apperr.New(apperr.Invalid, "", kv[i]+" must be a UUID")
		}
	}
	return nil
}

func (s *Server) CreateTrip(ctx context.Context, r *tripv1.CreateTripRequest) (*tripv1.CreateTripResponse, error) {
	if err := ids("rider_id", r.GetRiderId()); err != nil {
		return nil, err
	}
	t, err := s.App.CreateTrip(ctx, app.CreateTrip{RequestID: r.GetRequestId(), RiderID: r.GetRiderId(),
		QuoteID: r.GetQuoteId(), PaymentMethod: r.GetPaymentMethodId(), Note: r.GetNote(), SignedQuote: r.GetSignedQuote()})
	if err != nil {
		return nil, err
	}
	return &tripv1.CreateTripResponse{TripId: t.ID, State: string(t.State), Code: t.Code}, nil
}

func (s *Server) AssignDriver(ctx context.Context, r *tripv1.AssignDriverRequest) (*tripv1.AssignDriverResponse, error) {
	if err := ids("trip_id", r.GetTripId(), "driver_id", r.GetDriverId(), "vehicle_id", r.GetVehicleId()); err != nil {
		return nil, err
	}
	t, err := s.App.AssignDriver(ctx, r.GetTripId(), int(r.GetSearchRound()), r.GetOfferId(), r.GetDriverId(), r.GetVehicleId(), int(r.GetPickupEtaS()))
	if err != nil {
		return nil, err
	}
	return &tripv1.AssignDriverResponse{Version: uint64(t.Version)}, nil
}

func (s *Server) MarkArrived(ctx context.Context, r *tripv1.MarkArrivedRequest) (*tripv1.MarkArrivedResponse, error) {
	if err := ids("trip_id", r.GetTripId(), "driver_id", r.GetDriverId()); err != nil {
		return nil, err
	}
	if _, err := s.App.MarkArrived(ctx, r.GetTripId(), r.GetDriverId()); err != nil {
		return nil, err
	}
	return &tripv1.MarkArrivedResponse{}, nil
}

func (s *Server) StartTrip(ctx context.Context, r *tripv1.StartTripRequest) (*tripv1.StartTripResponse, error) {
	if err := ids("trip_id", r.GetTripId(), "driver_id", r.GetDriverId()); err != nil {
		return nil, err
	}
	if _, err := s.App.StartTrip(ctx, r.GetTripId(), r.GetDriverId()); err != nil {
		return nil, err
	}
	return &tripv1.StartTripResponse{}, nil
}

func (s *Server) CompleteTrip(ctx context.Context, r *tripv1.CompleteTripRequest) (*tripv1.CompleteTripResponse, error) {
	if err := ids("trip_id", r.GetTripId(), "driver_id", r.GetDriverId()); err != nil {
		return nil, err
	}
	p := r.GetFinalPoint()
	t, err := s.App.CompleteTrip(ctx, r.GetTripId(), r.GetDriverId(), int64(r.GetFinalSeq()),
		domain.LatLng{LatE7: p.GetLatE7(), LngE7: p.GetLngE7()})
	if err != nil {
		return nil, err
	}
	if t.State == domain.Completed {
		return &tripv1.CompleteTripResponse{FareSen: t.FinalFareSen}, nil
	}
	return &tripv1.CompleteTripResponse{FareSen: t.Quote.FareSen, Pending: true}, nil
}

func (s *Server) CancelTrip(ctx context.Context, r *tripv1.CancelTripRequest) (*tripv1.CancelTripResponse, error) {
	if err := ids("trip_id", r.GetTripId()); err != nil {
		return nil, err
	}
	t, err := s.App.CancelTrip(ctx, r.GetTripId(), r.GetActor(), r.GetUserId(), r.GetReason(), r.ShownFeeSen)
	if err != nil {
		return nil, err
	}
	return &tripv1.CancelTripResponse{FeeSen: t.CancelFeeSen}, nil
}

func (s *Server) CancelPreview(ctx context.Context, r *tripv1.CancelPreviewRequest) (*tripv1.CancelPreviewResponse, error) {
	if err := ids("trip_id", r.GetTripId(), "rider_id", r.GetRiderId()); err != nil {
		return nil, err
	}
	p, err := s.App.CancelPreview(ctx, r.GetTripId(), r.GetRiderId())
	if err != nil {
		return nil, err
	}
	resp := &tripv1.CancelPreviewResponse{FeeSen: p.FeeSen, FreeReasons: p.FreeReasons}
	if !p.FreeUntil.IsZero() {
		resp.FreeUntilMs = p.FreeUntil.UnixMilli()
	}
	return resp, nil
}

func (s *Server) GetTrip(ctx context.Context, r *tripv1.GetTripRequest) (*tripv1.GetTripResponse, error) {
	if err := ids("trip_id", r.GetTripId()); err != nil {
		return nil, err
	}
	t, err := s.App.GetTrip(ctx, r.GetTripId())
	if err != nil {
		return nil, err
	}
	v := s.view(ctx, t)
	if r.GetIncludeRoute() {
		v.PlannedPolyline = app.PlannedRoute(t.Quote.Snapshot)
	}
	return &tripv1.GetTripResponse{Trip: v}, nil
}

func (s *Server) GetActiveAssignment(ctx context.Context, r *tripv1.GetActiveAssignmentRequest) (*tripv1.GetActiveAssignmentResponse, error) {
	if err := ids("driver_id", r.GetDriverId()); err != nil {
		return nil, err
	}
	id, err := s.App.GetActiveAssignment(ctx, r.GetDriverId())
	if err != nil {
		return nil, err
	}
	return &tripv1.GetActiveAssignmentResponse{TripId: id}, nil
}

func (s *Server) GetActiveTrip(ctx context.Context, r *tripv1.GetActiveTripRequest) (*tripv1.GetActiveTripResponse, error) {
	if err := ids("user_id", r.GetUserId()); err != nil {
		return nil, err
	}
	t, err := s.App.GetActiveTrip(ctx, r.GetUserId())
	if err != nil || t == nil {
		return &tripv1.GetActiveTripResponse{}, err
	}
	v := s.view(ctx, t)
	v.Note = t.NoteNow()
	return &tripv1.GetActiveTripResponse{Trip: v}, nil
}

// ListRiderTrips implements tripv1.TripServiceServer.
func (s *Server) ListRiderTrips(ctx context.Context, r *tripv1.ListRiderTripsRequest) (*tripv1.ListRiderTripsResponse, error) {
	if err := ids("rider_id", r.GetRiderId()); err != nil {
		return nil, err
	}
	if b := r.GetBeforeTripId(); b != "" {
		if err := ids("before_trip_id", b); err != nil {
			return nil, err
		}
	}
	ts, next, err := s.App.ListRiderTrips(ctx, r.GetRiderId(), r.GetBeforeTripId(), int(r.GetPageSize()))
	if err != nil {
		return nil, err
	}
	out := &tripv1.ListRiderTripsResponse{NextBefore: next}
	for _, t := range ts {
		out.Trips = append(out.Trips, &tripv1.PastTrip{TripId: t.ID, State: string(t.State), PickupPlace: place(t.PickupPlace),
			DropoffPlace: place(t.DropoffPlace), FinalFareSen: t.FinalFareSen, CancelFeeSen: t.CancelFeeSen,
			CreatedAtMs: t.CreatedAt.UnixMilli(), EndedAtMs: t.EndedAt.UnixMilli()})
	}
	return out, nil
}

func (s *Server) GetLiveRoute(ctx context.Context, r *tripv1.GetLiveRouteRequest) (*tripv1.GetLiveRouteResponse, error) {
	if err := ids("trip_id", r.GetTripId(), "user_id", r.GetUserId()); err != nil {
		return nil, err
	}
	l, err := s.App.LiveRoute(ctx, r.GetTripId(), r.GetUserId())
	if err != nil || l == nil {
		return &tripv1.GetLiveRouteResponse{}, err
	}
	return &tripv1.GetLiveRouteResponse{Route: liveRoute(l)}, nil
}

// liveRoute leaves traffic empty until maps has live speeds (ADR-0022, MAP-4).
func liveRoute(l *app.LiveRoute) *tripv1.LiveRoute {
	return &tripv1.LiveRoute{Leg: l.Leg, Polyline: l.Polyline, DistanceM: l.DistanceM, DurationS: l.DurationS,
		PositionAtMs: l.PositionAt.UnixMilli()}
}

// GetNavigation implements tripv1.TripServiceServer.
func (s *Server) GetNavigation(ctx context.Context, r *tripv1.GetNavigationRequest) (*tripv1.GetNavigationResponse, error) {
	if err := ids("trip_id", r.GetTripId(), "driver_id", r.GetDriverId()); err != nil {
		return nil, err
	}
	p := r.GetPosition()
	if la, lo := p.GetLatE7(), p.GetLngE7(); (la == 0 && lo == 0) || la < -90e7 || la > 90e7 || lo < -180e7 || lo > 180e7 {
		return nil, apperr.New(apperr.Invalid, "", "position is required")
	}
	if r.GetHeadingDeg() > 360 {
		return nil, apperr.New(apperr.Invalid, "", "heading_deg must be 0 to 360")
	}
	l, err := s.App.Navigation(ctx, r.GetTripId(), r.GetDriverId(), app.Car{At: domain.LatLng{LatE7: p.GetLatE7(), LngE7: p.GetLngE7()},
		HeadingDeg: r.HeadingDeg, SpeedDmps: r.GetSpeedDmps(), AccuracyM: r.GetAccuracyM()})
	if err != nil || l == nil {
		return &tripv1.GetNavigationResponse{}, err
	}
	out := &tripv1.GetNavigationResponse{Route: liveRoute(l)}
	for _, t := range l.Turns {
		v := &tripv1.Turn{AtIndex: t.AtIndex, EndIndex: t.EndIndex, Kind: t.Kind, Road: t.Road, RouteNumbers: t.RouteNumbers,
			ExitNumber: t.ExitNumber, Toward: t.Toward, RoundaboutExit: t.RoundaboutExit}
		for _, a := range t.Lanes {
			v.Lanes = append(v.Lanes, &tripv1.Lane{Arrows: a.Arrows, Use: a.Use})
		}
		out.Turns = append(out.Turns, v)
	}
	return out, nil
}

// GetFareInputs implements tripv1.TripServiceServer.
func (s *Server) GetFareInputs(ctx context.Context, r *tripv1.GetFareInputsRequest) (*tripv1.GetFareInputsResponse, error) {
	if uuid.Validate(r.GetTripId()) != nil {
		return nil, apperr.New(apperr.NotFound, domain.ReasonTripNotFound, "trip not found")
	}
	t, err := s.App.GetFareInputs(ctx, r.GetTripId())
	if err != nil {
		return nil, err
	}
	out := &tripv1.GetFareInputsResponse{QuoteSnapshot: t.Quote.Snapshot, BillableWaitingS: int32(t.FareWaitingS), //nolint:gosec // seconds of waiting
		Source: t.FareSource, FinalFareSen: t.FinalFareSen, ArrivalVerified: !t.Flagged(domain.FlagArrivalUnverified)}
	if len(t.FinalFare) > 0 {
		var bd pricingv1.FareBreakdown
		if err := proto.Unmarshal(t.FinalFare, &bd); err != nil {
			return nil, err
		}
		out.ParamsVersion = bd.GetParamsVersion()
	}
	if len(t.FareActuals) > 0 {
		out.Actuals = &pricingv1.Actuals{}
		if err := proto.Unmarshal(t.FareActuals, out.Actuals); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// view is View with the waiting clock (trip TSD §5.8).
func (s *Server) view(ctx context.Context, t *domain.Trip) *tripv1.Trip {
	v := View(t)
	if w := s.App.Waiting(ctx, t); w != nil {
		v.Waiting = &tripv1.Waiting{StartedAtMs: w.StartedAt.UnixMilli(), PaidFromMs: w.PaidFrom.UnixMilli(),
			NoShowFromMs: w.NoShowFrom.UnixMilli(), PerMinuteSen: w.PerMinuteSen}
	}
	return v
}

// place is nil for a point without a name.
func place(p domain.Place) *tripv1.Place {
	if p.Name == "" {
		return nil
	}
	return &tripv1.Place{Name: p.Name, Street: p.Street, Area: p.Area, DistanceM: int32(p.DistanceM)}
}

// View maps a trip to its API shape.
func View(t *domain.Trip) *tripv1.Trip {
	ll := func(p domain.LatLng) *commonv1.LatLng { return &commonv1.LatLng{LatE7: p.LatE7, LngE7: p.LngE7} }
	v := &tripv1.Trip{TripId: t.ID, Code: t.Code, RiderId: t.RiderID, DriverId: t.DriverID, VehicleId: t.VehicleID,
		State: string(t.State), Version: uint64(t.Version), SearchRound: int32(t.SearchRound), City: t.Quote.City,
		Tier: t.Quote.Tier, Pickup: ll(t.Quote.Pickup), Dropoff: ll(t.Quote.Dropoff), UpfrontFareSen: t.Quote.FareSen,
		FinalFareSen: t.FinalFareSen, PaymentMethod: t.PaymentMethod, ReviewFlags: t.ReviewFlags,
		CancelFeeSen: t.CancelFeeSen, CancelActor: t.CancelActor, CancelReason: t.CancelReason,
		CreatedAtMs: t.CreatedAt.UnixMilli(), UpdatedAtMs: t.UpdatedAt.UnixMilli(),
		PickupPlace: place(t.PickupPlace), DropoffPlace: place(t.DropoffPlace)}
	if !t.CompletedAt.IsZero() {
		v.CompletedAtMs = t.CompletedAt.UnixMilli()
	}
	if len(t.FinalFare) > 0 {
		// The stored breakdown is what FinalizeFare wrote; one that does not decode is left
		// out rather than failing the read (payments then sees no commission to share).
		var bd pricingv1.FareBreakdown
		if proto.Unmarshal(t.FinalFare, &bd) == nil {
			v.FinalBreakdown = &bd
		}
	}
	return v
}
