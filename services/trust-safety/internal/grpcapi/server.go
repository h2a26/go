// Package grpcapi serves rh.safety.v1.SafetyService (trust-safety TSD §2).
package grpcapi

import (
	"context"
	"time"

	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	"github.com/h2a26/go/services/trust-safety/internal/app"
	"github.com/h2a26/go/services/trust-safety/internal/store"
)

// Server adapts app.Service to gRPC.
type Server struct {
	safetyv1.UnimplementedSafetyServiceServer
	App *app.Service
}

func ms(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return t.UnixMilli()
}

func link(l app.Link) *safetyv1.ShareLink {
	if l.Token == "" {
		return nil // the live link was kept (SAF-BR-17)
	}
	return &safetyv1.ShareLink{Token: l.Token, ExpiresAtMs: ms(l.Expires)}
}

// CaseView is a case on the wire.
func CaseView(c store.Case) *safetyv1.Case {
	return &safetyv1.Case{CaseId: c.ID, Kind: c.Kind, Priority: int32(c.Priority), State: c.State, TripId: c.TripID, //nolint:gosec // 1..4
		SubjectRiderId: c.RiderID, SubjectDriverId: c.DriverID, Assignee: c.Assignee, OpenedAtMs: c.Opened.UnixMilli(),
		SlaAckByMs: c.AckBy.UnixMilli(), SlaResolveByMs: c.ResolveBy.UnixMilli(), AckedAtMs: ms(c.Acked),
		ResolvedAtMs: ms(c.ResolvedAt), ResolutionCode: c.Resolution, EscalatedAtMs: ms(c.Escalated), ParamsVersion: c.ParamsVersion,
		PurgeAfterMs: ms(c.PurgeAfter), PurgedAtMs: ms(c.Purged), LegalHold: c.LegalHold}
}

func (s *Server) RaiseSos(ctx context.Context, r *safetyv1.RaiseSosRequest) (*safetyv1.RaiseSosResponse, error) {
	c, l, err := s.App.RaiseSos(ctx, r.GetTripId(), r.GetUserId(), r.GetRole(), r.GetPoint())
	if err != nil {
		return nil, err
	}
	return &safetyv1.RaiseSosResponse{CaseId: c.ID, ShareLink: link(l)}, nil
}

func (s *Server) RespondRideCheck(ctx context.Context, r *safetyv1.RespondRideCheckRequest) (*safetyv1.RespondRideCheckResponse, error) {
	id, err := s.App.RespondRideCheck(ctx, r.GetCheckId(), r.GetUserId(), r.GetAnswer())
	if err != nil {
		return nil, err
	}
	return &safetyv1.RespondRideCheckResponse{CaseId: id}, nil
}

func (s *Server) ReportIssue(ctx context.Context, r *safetyv1.ReportIssueRequest) (*safetyv1.ReportIssueResponse, error) {
	c, err := s.App.ReportIssue(ctx, r.GetTripId(), r.GetUserId(), r.GetCategory(), r.GetText())
	if err != nil {
		return nil, err
	}
	return &safetyv1.ReportIssueResponse{CaseId: c.ID}, nil
}

func (s *Server) ReportLostItem(ctx context.Context, r *safetyv1.ReportLostItemRequest) (*safetyv1.ReportLostItemResponse, error) {
	c, err := s.App.ReportLostItem(ctx, r.GetTripId(), r.GetRiderId(), r.GetDescription())
	if err != nil {
		return nil, err
	}
	return &safetyv1.ReportLostItemResponse{CaseId: c.ID}, nil
}

func (s *Server) BlockDriver(ctx context.Context, r *safetyv1.BlockDriverRequest) (*safetyv1.BlockDriverResponse, error) {
	if err := s.App.BlockDriver(ctx, r.GetTripId(), r.GetRiderId()); err != nil {
		return nil, err
	}
	return &safetyv1.BlockDriverResponse{}, nil
}

func (s *Server) GetBlocks(ctx context.Context, r *safetyv1.GetBlocksRequest) (*safetyv1.GetBlocksResponse, error) {
	ids, err := s.App.GetBlocks(ctx, r.GetRiderId())
	if err != nil {
		return nil, err
	}
	return &safetyv1.GetBlocksResponse{DriverIds: ids}, nil
}

func dataRequest(d store.DataRequest) *safetyv1.DataRequest {
	out := &safetyv1.DataRequest{RequestId: d.ID, Authority: d.Authority, Reference: d.Reference, Scope: d.Scope,
		CaseId: d.CaseID, Note: d.Note, ApprovedBy: d.ApprovedBy, CreatedAtMs: d.Created.UnixMilli()}
	if d.Disclosed != nil {
		out.DisclosedAtMs = d.Disclosed.UnixMilli()
	}
	return out
}

func (s *Server) RecordDataRequest(ctx context.Context, r *safetyv1.RecordDataRequestRequest) (*safetyv1.RecordDataRequestResponse, error) {
	d, err := s.App.RecordDataRequest(ctx, r.GetAuthority(), r.GetReference(), r.GetScope(), r.GetCaseId(), r.GetNote())
	if err != nil {
		return nil, err
	}
	return &safetyv1.RecordDataRequestResponse{Request: dataRequest(d)}, nil
}

func (s *Server) MarkDisclosed(ctx context.Context, r *safetyv1.MarkDisclosedRequest) (*safetyv1.MarkDisclosedResponse, error) {
	d, err := s.App.MarkDisclosed(ctx, r.GetRequestId())
	if err != nil {
		return nil, err
	}
	return &safetyv1.MarkDisclosedResponse{Request: dataRequest(d)}, nil
}

func (s *Server) ListDataRequests(ctx context.Context, _ *safetyv1.ListDataRequestsRequest) (*safetyv1.ListDataRequestsResponse, error) {
	ds, err := s.App.DataRequests(ctx)
	if err != nil {
		return nil, err
	}
	out := &safetyv1.ListDataRequestsResponse{}
	for _, d := range ds {
		out.Requests = append(out.Requests, dataRequest(d))
	}
	return out, nil
}

func (s *Server) CreateShareLink(ctx context.Context, r *safetyv1.CreateShareLinkRequest) (*safetyv1.CreateShareLinkResponse, error) {
	l, err := s.App.CreateShareLink(ctx, r.GetTripId(), r.GetUserId())
	if err != nil {
		return nil, err
	}
	return &safetyv1.CreateShareLinkResponse{ShareLink: link(l)}, nil
}

func (s *Server) RevokeShareLink(ctx context.Context, r *safetyv1.RevokeShareLinkRequest) (*safetyv1.RevokeShareLinkResponse, error) {
	return &safetyv1.RevokeShareLinkResponse{}, s.App.RevokeShareLink(ctx, r.GetTripId(), r.GetUserId())
}

func (s *Server) ResolveShareLink(ctx context.Context, r *safetyv1.ResolveShareLinkRequest) (*safetyv1.ResolveShareLinkResponse, error) {
	t, err := s.App.ResolveShareLink(ctx, r.GetToken())
	if err != nil {
		return nil, err
	}
	return &safetyv1.ResolveShareLinkResponse{TripId: t.TripID, ExpiresAtMs: ms(t.Expires), State: t.State, DriverId: t.DriverID,
		ArrivesAtMs: ms(t.Arrives)}, nil
}

func (s *Server) CheckRisk(ctx context.Context, r *safetyv1.CheckRiskRequest) (*safetyv1.CheckRiskResponse, error) {
	d, reasons, err := s.App.CheckRisk(ctx, r.GetSubjectType(), r.GetSubjectId(), r.GetDeviceId(), r.GetContext())
	if err != nil {
		return nil, err
	}
	return &safetyv1.CheckRiskResponse{Decision: d, Reasons: reasons}, nil
}

func (s *Server) ListCases(ctx context.Context, r *safetyv1.ListCasesRequest) (*safetyv1.ListCasesResponse, error) {
	cs, err := s.App.Cases(ctx, r.GetState(), int(r.GetLimit()))
	if err != nil {
		return nil, err
	}
	out := &safetyv1.ListCasesResponse{}
	for _, c := range cs {
		out.Cases = append(out.Cases, CaseView(c))
	}
	return out, nil
}

func (s *Server) GetCase(ctx context.Context, r *safetyv1.GetCaseRequest) (*safetyv1.GetCaseResponse, error) {
	c, tl, fs, err := s.App.Case(ctx, r.GetCaseId())
	if err != nil {
		return nil, err
	}
	out := &safetyv1.GetCaseResponse{Case: CaseView(c)}
	for _, e := range tl {
		out.Timeline = append(out.Timeline, &safetyv1.CaseEvent{Seq: int32(e.Seq), Type: e.Type, Actor: e.Actor, //nolint:gosec // small
			Text: e.Text, AtMs: e.At.UnixMilli()})
	}
	for _, f := range fs {
		out.Flags = append(out.Flags, &safetyv1.Flag{FlagId: f.ID, SubjectType: f.SubjectType, SubjectId: f.SubjectID,
			Flag: f.Flag, Action: f.Action, Reason: f.Reason, Cleared: f.Cleared != nil, ClearedBy: f.ClearedBy,
			CreatedAtMs: f.Created.UnixMilli()})
	}
	return out, nil
}

func (s *Server) AssignCase(ctx context.Context, r *safetyv1.AssignCaseRequest) (*safetyv1.AssignCaseResponse, error) {
	c, err := s.App.Assign(ctx, r.GetCaseId(), r.GetAssignee())
	if err != nil {
		return nil, err
	}
	return &safetyv1.AssignCaseResponse{Case: CaseView(c)}, nil
}

func (s *Server) AckCase(ctx context.Context, r *safetyv1.AckCaseRequest) (*safetyv1.AckCaseResponse, error) {
	c, err := s.App.Ack(ctx, r.GetCaseId())
	if err != nil {
		return nil, err
	}
	return &safetyv1.AckCaseResponse{Case: CaseView(c)}, nil
}

func (s *Server) AddNote(ctx context.Context, r *safetyv1.AddNoteRequest) (*safetyv1.AddNoteResponse, error) {
	c, err := s.App.AddNote(ctx, r.GetCaseId(), r.GetText())
	if err != nil {
		return nil, err
	}
	return &safetyv1.AddNoteResponse{Case: CaseView(c)}, nil
}

func (s *Server) ResolveCase(ctx context.Context, r *safetyv1.ResolveCaseRequest) (*safetyv1.ResolveCaseResponse, error) {
	c, err := s.App.Resolve(ctx, r.GetCaseId(), r.GetResolutionCode(), r.GetKeepSuspension())
	if err != nil {
		return nil, err
	}
	return &safetyv1.ResolveCaseResponse{Case: CaseView(c)}, nil
}

func (s *Server) TakeAction(ctx context.Context, r *safetyv1.TakeActionRequest) (*safetyv1.TakeActionResponse, error) {
	c, err := s.App.TakeAction(ctx, r.GetCaseId(), r.GetAction(), r.GetReason())
	if err != nil {
		return nil, err
	}
	return &safetyv1.TakeActionResponse{Case: CaseView(c)}, nil
}

func (s *Server) ClearFlag(ctx context.Context, r *safetyv1.ClearFlagRequest) (*safetyv1.ClearFlagResponse, error) {
	c, err := s.App.ClearFlag(ctx, r.GetFlagId(), r.GetReason())
	if err != nil {
		return nil, err
	}
	return &safetyv1.ClearFlagResponse{Case: CaseView(c)}, nil
}

func (s *Server) GetCaseEvidence(ctx context.Context, r *safetyv1.GetCaseEvidenceRequest) (*safetyv1.GetCaseEvidenceResponse, error) {
	items, purged, err := s.App.Evidence(ctx, r.GetCaseId())
	if err != nil {
		return nil, err
	}
	out := &safetyv1.GetCaseEvidenceResponse{PurgedAtMs: ms(purged)}
	for _, it := range items {
		out.Items = append(out.Items, &safetyv1.Evidence{Seq: int32(it.Seq), Source: it.Source, Phase: it.Phase, //nolint:gosec // small
			Sha256: it.SHA256Hex(), SizeBytes: it.Size, CapturedAtMs: it.Captured.UnixMilli(), Content: it.Content})
	}
	return out, nil
}

func holdView(h store.Hold) *safetyv1.LegalHold {
	return &safetyv1.LegalHold{HoldId: h.ID, CaseId: h.CaseID, Reason: h.Reason, AuthorityRef: h.AuthorityRef,
		PlacedBy: h.PlacedBy, PlacedAtMs: h.Placed.UnixMilli(), ReviewByMs: h.ReviewBy.UnixMilli(), LiftedBy: h.LiftedBy,
		LiftedAtMs: ms(h.Lifted)}
}

func (s *Server) PlaceLegalHold(ctx context.Context, r *safetyv1.PlaceLegalHoldRequest) (*safetyv1.PlaceLegalHoldResponse, error) {
	h, err := s.App.PlaceHold(ctx, r.GetCaseId(), r.GetReason(), r.GetAuthorityRef())
	if err != nil {
		return nil, err
	}
	return &safetyv1.PlaceLegalHoldResponse{Hold: holdView(h)}, nil
}

func (s *Server) RenewLegalHold(ctx context.Context, r *safetyv1.RenewLegalHoldRequest) (*safetyv1.RenewLegalHoldResponse, error) {
	h, err := s.App.RenewHold(ctx, r.GetHoldId(), r.GetNote())
	if err != nil {
		return nil, err
	}
	return &safetyv1.RenewLegalHoldResponse{Hold: holdView(h)}, nil
}

func (s *Server) LiftLegalHold(ctx context.Context, r *safetyv1.LiftLegalHoldRequest) (*safetyv1.LiftLegalHoldResponse, error) {
	h, err := s.App.LiftHold(ctx, r.GetHoldId(), r.GetReason())
	if err != nil {
		return nil, err
	}
	return &safetyv1.LiftLegalHoldResponse{Hold: holdView(h)}, nil
}

func (s *Server) ListLegalHolds(ctx context.Context, r *safetyv1.ListLegalHoldsRequest) (*safetyv1.ListLegalHoldsResponse, error) {
	hs, err := s.App.Holds(ctx, r.GetReviewDue(), r.GetCaseId())
	if err != nil {
		return nil, err
	}
	out := &safetyv1.ListLegalHoldsResponse{}
	for _, h := range hs {
		out.Holds = append(out.Holds, holdView(h))
	}
	return out, nil
}
