package grpcapi

import (
	"context"
	"time"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/payments/internal/recon"
	"github.com/h2a26/go/services/payments/internal/store"
)

// Reconciliation (slice E2, TSD §5.13): Finance through ops-bff.

func limitOf(n int32) int {
	if n <= 0 || n > 200 {
		return 50
	}
	return int(n)
}

func ms(t time.Time) int64 {
	if t.IsZero() || t.Unix() <= 0 {
		return 0
	}
	return t.UnixMilli()
}

func (s *Server) ListInstructions(ctx context.Context, r *paymentsv1.ListInstructionsRequest) (*paymentsv1.ListInstructionsResponse, error) {
	ins, err := store.Instructions(ctx, s.App.Store.Pool, r.GetState(), r.GetSourceId(), limitOf(r.GetLimit()))
	if err != nil {
		return nil, err
	}
	out := &paymentsv1.ListInstructionsResponse{}
	for _, i := range ins {
		out.Instructions = append(out.Instructions, &paymentsv1.Instruction{InstructionId: i.ID, Kind: i.Kind, Direction: i.Direction,
			Rail: i.Rail, PartyType: i.PartyType, PartyId: i.PartyID, AmountMinor: i.Amount, State: i.State, SourceType: i.SourceType,
			SourceId: i.SourceID, LedgerRef: i.LedgerRef, ProviderRef: i.ProviderRef, FailureCode: i.FailureCode,
			AcceptedAtMs: ms(i.AcceptedAt), BatchId: i.BatchID, ValueDate: i.ValueDate, CreatedAtMs: ms(i.CreatedAt)})
	}
	return out, nil
}

func (s *Server) ListSettlementBatches(ctx context.Context, r *paymentsv1.ListSettlementBatchesRequest) (*paymentsv1.ListSettlementBatchesResponse, error) {
	bs, err := s.Recon.Batches(ctx, limitOf(r.GetLimit()))
	if err != nil {
		return nil, err
	}
	out := &paymentsv1.ListSettlementBatchesResponse{}
	for _, b := range bs {
		out.Batches = append(out.Batches, &paymentsv1.SettlementBatch{Rail: b.Rail, BatchId: b.BatchID, ValueDate: b.ValueDate,
			GrossMinor: b.Gross, FeeMinor: b.Fee, NetMinor: b.Net, UnexplainedMinor: b.Unexplained, Lines: int32(b.Lines),
			MatchedLines: int32(b.Matched), BankAccount: b.BankAccount, BankRef: b.BankRef, ImportedAtMs: ms(b.ImportedAt)})
	}
	return out, nil
}

func breakProto(b recon.Break) *paymentsv1.ReconBreak {
	return &paymentsv1.ReconBreak{BreakId: b.ID, Kind: b.Kind, Rail: b.Rail, Subject: b.Subject, AmountMinor: b.Amount,
		SubjectDate: b.SubjectDate, DetectedAtMs: ms(b.DetectedAt), State: b.State, Resolution: b.Resolution,
		JournalRef: b.JournalRef, Note: b.Note, ResolvedBy: b.ResolvedBy, ResolvedAtMs: ms(b.ResolvedAt),
		Suspense: recon.Suspense(b.Kind)}
}

func (s *Server) ListBreaks(ctx context.Context, r *paymentsv1.ListBreaksRequest) (*paymentsv1.ListBreaksResponse, error) {
	bs, err := s.Recon.Breaks(ctx, r.GetState(), limitOf(r.GetLimit()))
	if err != nil {
		return nil, err
	}
	counts, err := s.Recon.Counts(ctx, time.Now())
	if err != nil {
		return nil, err
	}
	last, err := s.Recon.LastRun(ctx)
	if err != nil {
		return nil, err
	}
	out := &paymentsv1.ListBreaksResponse{LastRunAtMs: ms(last)}
	for _, b := range bs {
		out.Breaks = append(out.Breaks, breakProto(b))
	}
	for _, c := range counts {
		out.Open = append(out.Open, &paymentsv1.BreakCount{Kind: c.Kind, Age: c.Age, Count: int32(c.Count), AmountMinor: c.Amount})
	}
	return out, nil
}

func (s *Server) ResolveBreak(ctx context.Context, r *paymentsv1.ResolveBreakRequest) (*paymentsv1.ResolveBreakResponse, error) {
	b, err := s.Recon.Resolve(ctx, r.GetBreakId(), r.GetResolution(), r.GetJournalRef(), r.GetNote(), grpcx.StaffID(ctx))
	if err != nil {
		return nil, err
	}
	return &paymentsv1.ResolveBreakResponse{Break: breakProto(b)}, nil
}

func (s *Server) RunReconciliation(ctx context.Context, _ *paymentsv1.RunReconciliationRequest) (*paymentsv1.RunReconciliationResponse, error) {
	sum, err := s.Recon.Run(ctx)
	if err != nil {
		return nil, err
	}
	return &paymentsv1.RunReconciliationResponse{BatchesImported: int32(sum.Batches), BankLinesImported: int32(sum.BankLines),
		JournalsConfirmed: int32(sum.Confirmed), BreaksOpened: int32(sum.Opened), BreaksCleared: int32(sum.Cleared),
		OpenBreaks: int32(sum.Open), AtMs: sum.At.UnixMilli()}, nil
}
