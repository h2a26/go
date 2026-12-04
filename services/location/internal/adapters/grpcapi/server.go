// Package grpcapi serves rh.location.v1.LocationService (location TSD §2).
//
// Positions are P1 personal data (TSD §10): only dispatch, pricing, trip and ops-bff may
// read them. Which service is calling is the mesh's to establish (ADR-0005 authorization
// policy, not built locally); what this server enforces is that no end-user token
// reaches the position RPCs, since no rider or driver may query them, even through a BFF
// that forwards its caller's token. GetViewport is anonymous and jittered, so open.
package grpcapi

import (
	"context"
	"time"

	"google.golang.org/grpc/metadata"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/location/internal/app"
	"github.com/h2a26/go/services/location/internal/domain"
	"github.com/h2a26/go/services/location/internal/geo"
)

// Server implements locationv1.LocationServiceServer.
type Server struct {
	locationv1.UnimplementedLocationServiceServer
	App    *app.Service
	Params domain.Params
}

// internalOnly refuses calls that carry an end user's token.
func internalOnly(ctx context.Context) error {
	if md, ok := metadata.FromIncomingContext(ctx); ok && len(md.Get("authorization")) > 0 {
		return apperr.New(apperr.PermissionDenied, "INTERNAL_API", "positions are not available to end users")
	}
	return nil
}

func point(ll *commonv1.LatLng) geo.Point {
	return geo.Point{LatE7: ll.GetLatE7(), LngE7: ll.GetLngE7()}
}

func ll(p geo.Point) *commonv1.LatLng { return &commonv1.LatLng{LatE7: p.LatE7, LngE7: p.LngE7} }

// bounded returns v if set, def otherwise, and refuses values outside [lo, hi].
func bounded(name string, v, def, lo, hi int64) (int64, error) {
	if v == 0 {
		return def, nil
	}
	if v < lo || v > hi {
		return 0, apperr.New(apperr.Invalid, "", name+" out of range")
	}
	return v, nil
}

func (s *Server) Nearby(ctx context.Context, r *locationv1.NearbyRequest) (*locationv1.NearbyResponse, error) {
	if err := internalOnly(ctx); err != nil {
		return nil, err
	}
	limit, err := bounded("limit", int64(r.GetLimit()), int64(s.Params.NearbyLimit), 1, 100)
	if err != nil {
		return nil, err
	}
	age, err := bounded("max_age_ms", int64(r.GetMaxAgeMs()), s.Params.NearbyMaxAge.Milliseconds(), 1, 60_000)
	if err != nil {
		return nil, err
	}
	radius, err := bounded("max_radius_m", int64(r.GetMaxRadiusM()), int64(s.Params.NearbyRadiusM), 100, int64(s.Params.MaxRadiusM))
	if err != nil {
		return nil, err
	}
	cs, rings, err := s.App.Nearby(ctx, app.NearbyQuery{Point: point(r.GetPoint()), Tier: r.GetTier(), Limit: int(limit),
		MaxAge: time.Duration(age) * time.Millisecond, RadiusM: float64(radius), CashOnly: r.GetCashOnly()})
	if err != nil {
		return nil, err
	}
	now := time.Now()
	out := &locationv1.NearbyResponse{Rings: int32(rings)}
	for _, c := range cs {
		out.Drivers = append(out.Drivers, &locationv1.NearbyDriver{DriverId: c.DriverID, Position: ll(geo.Point{LatE7: c.LatE7, LngE7: c.LngE7}),
			DistanceM: int32(c.DistanceM), HeadingDeg: c.HeadingDeg, AgeMs: now.Sub(c.At).Milliseconds(), StateVer: c.Ver,
			TierMask: c.TierMask, CashOk: c.CashOK, StateSinceMs: msOrZero(c.StateAt)})
	}
	return out, nil
}

func (s *Server) NearbySupply(ctx context.Context, r *locationv1.NearbySupplyRequest) (*locationv1.NearbySupplyResponse, error) {
	if err := internalOnly(ctx); err != nil {
		return nil, err
	}
	per, err := bounded("per_tier", int64(r.GetPerTier()), int64(s.Params.SupplyPerTier), 1, 20)
	if err != nil {
		return nil, err
	}
	radius, err := bounded("max_radius_m", int64(r.GetMaxRadiusM()), int64(s.Params.NearbyRadiusM), 100, int64(s.Params.MaxRadiusM))
	if err != nil {
		return nil, err
	}
	by, err := s.App.NearbySupply(ctx, point(r.GetPoint()), r.GetTiers(), int(per), float64(radius))
	if err != nil {
		return nil, err
	}
	tiers := r.GetTiers()
	if len(tiers) == 0 {
		for t := range by {
			tiers = append(tiers, t)
		}
	}
	now := time.Now()
	out := &locationv1.NearbySupplyResponse{}
	for _, t := range tiers {
		ts := &locationv1.TierSupply{Tier: t}
		for _, c := range by[t] {
			ts.Candidates = append(ts.Candidates, &locationv1.SupplyCandidate{Position: ll(geo.Point{LatE7: c.LatE7, LngE7: c.LngE7}),
				DistanceM: int32(c.DistanceM), AgeMs: now.Sub(c.At).Milliseconds()})
		}
		out.Tiers = append(out.Tiers, ts)
	}
	return out, nil
}

func (s *Server) GetPosition(ctx context.Context, r *locationv1.GetPositionRequest) (*locationv1.GetPositionResponse, error) {
	if err := internalOnly(ctx); err != nil {
		return nil, err
	}
	if r.GetDriverId() == "" {
		return nil, apperr.New(apperr.Invalid, "", "driver_id is required")
	}
	p, err := s.App.Position(ctx, r.GetDriverId())
	if err != nil {
		return nil, err
	}
	return &locationv1.GetPositionResponse{Position: ll(geo.Point{LatE7: p.LatE7, LngE7: p.LngE7}), AccuracyM: p.AccuracyM,
		HeadingDeg: p.HeadingDeg, SpeedDmps: p.SpeedDmps, AtMs: p.At.UnixMilli(), Seq: p.Seq}, nil
}

func (s *Server) GetTrace(ctx context.Context, r *locationv1.GetTraceRequest) (*locationv1.GetTraceResponse, error) {
	if err := internalOnly(ctx); err != nil {
		return nil, err
	}
	if r.GetTripId() == "" {
		return nil, apperr.New(apperr.Invalid, "", "trip_id is required")
	}
	wait, err := bounded("wait_ms", int64(r.GetWaitMs()), 0, 0, s.Params.TraceMaxWait.Milliseconds())
	if err != nil {
		return nil, err
	}
	pts, hi, complete, err := s.App.Trace(ctx, r.GetTripId(), r.GetUntilSeq(), time.Duration(wait)*time.Millisecond)
	if err != nil {
		return nil, err
	}
	out := &locationv1.GetTraceResponse{HighSeq: hi, Complete: complete}
	for _, p := range pts {
		out.Points = append(out.Points, &locationv1.TracePoint{Seq: p.Seq, Position: ll(geo.Point{LatE7: p.LatE7, LngE7: p.LngE7}),
			AtMs: p.AtMs, AccuracyM: p.AccuracyM})
	}
	return out, nil
}

func (s *Server) GetViewport(ctx context.Context, r *locationv1.GetViewportRequest) (*locationv1.GetViewportResponse, error) {
	v, err := s.App.Viewport(ctx, r.GetH3Res8(), r.GetTier())
	if err != nil {
		return nil, err
	}
	return &locationv1.GetViewportResponse{Viewport: v}, nil
}

func msOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}
