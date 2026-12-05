package params

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	paramsv1 "github.com/h2a26/go/gen/rh/params/v1"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/outbox"
)

// Outbox announces activations through the service's transactional outbox.
func Outbox(service string) Emitter {
	return func(ctx context.Context, tx pgx.Tx, ev *paramsv1.ParamsActivated) error {
		return outbox.Write(ctx, tx, outbox.Message{Topic: Topic, Key: service + "/" + ev.GetName() + "@" + ev.GetScope(), Payload: ev})
	}
}

// Server is rh.params.v1.ParamsService over a Store. The caller allowlist and staff
// roles are the service's policy (internal/rpcpolicy: ops-bff, role admin); the staff
// member's ID is the proposer or approver.
type Server struct {
	paramsv1.UnimplementedParamsServiceServer
	Store *Store
}

func (s *Server) ListSets(ctx context.Context, _ *paramsv1.ListSetsRequest) (*paramsv1.ListSetsResponse, error) {
	rs, err := s.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	out := &paramsv1.ListSetsResponse{}
	for _, r := range rs {
		out.Sets = append(out.Sets, toProto(r))
	}
	return out, nil
}

func (s *Server) GetSet(ctx context.Context, r *paramsv1.GetSetRequest) (*paramsv1.GetSetResponse, error) {
	rec, err := s.Store.Get(ctx, r.GetName(), r.GetScope(), r.GetVersion())
	if err != nil {
		return nil, err
	}
	return &paramsv1.GetSetResponse{Set: toProto(rec)}, nil
}

func (s *Server) Propose(ctx context.Context, r *paramsv1.ProposeRequest) (*paramsv1.ProposeResponse, error) {
	p := Proposal{Name: r.GetName(), Scope: r.GetScope(), Patch: []byte(r.GetBodyJson()), Reason: r.GetReason()}
	if ms := r.GetActivateAtMs(); ms > 0 {
		p.ActivateAt = time.UnixMilli(ms).UTC()
	}
	rec, err := s.Store.Propose(ctx, grpcx.StaffID(ctx), p)
	if err != nil {
		return nil, err
	}
	return &paramsv1.ProposeResponse{Set: toProto(rec)}, nil
}

func (s *Server) Approve(ctx context.Context, r *paramsv1.ApproveRequest) (*paramsv1.ApproveResponse, error) {
	rec, err := s.Store.Approve(ctx, grpcx.StaffID(ctx), r.GetName(), r.GetScope(), r.GetVersion())
	if err != nil {
		return nil, err
	}
	return &paramsv1.ApproveResponse{Set: toProto(rec)}, nil
}

func (s *Server) Reject(ctx context.Context, r *paramsv1.RejectRequest) (*paramsv1.RejectResponse, error) {
	rec, err := s.Store.Reject(ctx, grpcx.StaffID(ctx), r.GetName(), r.GetScope(), r.GetVersion(), r.GetReason())
	if err != nil {
		return nil, err
	}
	return &paramsv1.RejectResponse{Set: toProto(rec)}, nil
}

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func toProto(r Record) *paramsv1.ParamSet {
	return &paramsv1.ParamSet{Name: r.Name, Scope: r.Scope, Version: r.Version, State: r.State, BodyJson: string(r.Body),
		FourEyes: r.FourEyes, ProposedBy: r.ProposedBy, ProposedAtMs: ms(r.ProposedAt), Reason: r.Reason,
		DecidedBy: r.DecidedBy, DecidedAtMs: ms(r.DecidedAt), ActivateAtMs: ms(r.ActivateAt), ActivatedAtMs: ms(r.ActivatedAt),
		VersionRef: r.Ref(), DecisionReason: r.DecisionReason, BaseVersion: r.BaseVersion}
}
