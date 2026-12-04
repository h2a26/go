// Package grpcapi serves rh.dispatch.v1.DispatchService (dispatch TSD §3). Which service
// may call which RPC (driver-bff: AcceptOffer, DeclineOffer, GetActiveOffer; ops-bff:
// ExplainJob) is the mesh's authorization policy (ADR-0005), not built locally.
package grpcapi

import (
	"context"
	"time"

	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	"github.com/h2a26/go/services/dispatch/internal/app"
)

// Server implements dispatchv1.DispatchServiceServer.
type Server struct {
	dispatchv1.UnimplementedDispatchServiceServer
	App *app.Service
}

func (s *Server) AcceptOffer(ctx context.Context, r *dispatchv1.AcceptOfferRequest) (*dispatchv1.AcceptOfferResponse, error) {
	tripID, err := s.App.AcceptOffer(ctx, r.GetOfferId(), r.GetDriverId(), r.GetRequestId())
	if err != nil {
		return nil, err
	}
	return &dispatchv1.AcceptOfferResponse{TripId: tripID}, nil
}

func (s *Server) DeclineOffer(ctx context.Context, r *dispatchv1.DeclineOfferRequest) (*dispatchv1.DeclineOfferResponse, error) {
	if err := s.App.DeclineOffer(ctx, r.GetOfferId(), r.GetDriverId(), r.GetReason()); err != nil {
		return nil, err
	}
	return &dispatchv1.DeclineOfferResponse{}, nil
}

func (s *Server) GetActiveOffer(ctx context.Context, r *dispatchv1.GetActiveOfferRequest) (*dispatchv1.GetActiveOfferResponse, error) {
	o, left, state, err := s.App.ActiveOffer(ctx, r.GetDriverId())
	if err != nil {
		return nil, err
	}
	return &dispatchv1.GetActiveOfferResponse{Offer: o, RemainingMs: left.Milliseconds(), State: state}, nil
}

func (s *Server) ExplainJob(ctx context.Context, r *dispatchv1.ExplainJobRequest) (*dispatchv1.ExplainJobResponse, error) {
	j, offers, ds, err := s.App.Explain(ctx, r.GetJobId())
	if err != nil {
		return nil, err
	}
	out := &dispatchv1.ExplainJobResponse{Decisions: ds, Job: &dispatchv1.JobView{JobId: j.ID, SearchRound: j.Round, State: j.State,
		RegionId: j.RegionID, Tier: j.Tier, Priority: j.Priority, DeadlineAtMs: j.DeadlineAt.UnixMilli(), CreatedAtMs: j.CreatedAt.UnixMilli()}}
	for _, o := range offers {
		out.Offers = append(out.Offers, &dispatchv1.OfferView{OfferId: o.ID, SearchRound: o.Round, DriverId: o.DriverID,
			State: o.State, PickupEtaS: uint32(o.PickupETAS), Score: o.Score, CreatedAtMs: o.CreatedAt.UnixMilli(),
			DeliveredAtMs: ms(o.DeliveredAt), ExpiresAtMs: o.ExpiresAt.UnixMilli(),
			ClosedAtMs: ms(o.ClosedAt), Reason: o.Reason})
	}
	return out, nil
}

// ms is t in epoch ms, or 0 when unset.
func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}
