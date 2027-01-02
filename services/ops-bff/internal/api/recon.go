package api

import (
	"context"

	"github.com/h2a26/go/gen/openapi/opsapi"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/bffkit"
)

// Reconciliation for Finance (PAY-FR-10, PAY-BR-24..26, payments-ledger TSD §5.13).
// Payments matches and keeps the breaks; the console routes, audits the changes and
// shapes the views.

func limit32(l *int) int32 {
	if l == nil {
		return 0
	}
	return int32(*l) //nolint:gosec // the spec caps it at 200
}

func (a *API) ListInstructions(ctx context.Context, r opsapi.ListInstructionsRequestObject) (opsapi.ListInstructionsResponseObject, error) {
	req := &paymentsv1.ListInstructionsRequest{State: bffkit.Val(r.Params.State), Limit: limit32(r.Params.Limit)}
	if r.Params.SourceId != nil {
		req.SourceId = r.Params.SourceId.String()
	}
	res, err := a.Payments.ListInstructions(ctx, req)
	if err != nil {
		return nil, err
	}
	out := opsapi.InstructionList{Instructions: []opsapi.Instruction{}}
	for _, i := range res.GetInstructions() {
		out.Instructions = append(out.Instructions, opsapi.Instruction{InstructionId: i.GetInstructionId(), Kind: i.GetKind(),
			Direction: i.GetDirection(), Rail: i.GetRail(), PartyType: i.GetPartyType(), PartyId: i.GetPartyId(),
			AmountMinor: i.GetAmountMinor(), State: i.GetState(), SourceType: i.GetSourceType(), SourceId: i.GetSourceId(),
			LedgerRef: i.GetLedgerRef(), ProviderRef: bffkit.Opt(i.GetProviderRef()), FailureCode: bffkit.Opt(i.GetFailureCode()),
			AcceptedAtMs: bffkit.Opt(i.GetAcceptedAtMs()), BatchId: bffkit.Opt(i.GetBatchId()), ValueDate: bffkit.Opt(i.GetValueDate()),
			CreatedAtMs: i.GetCreatedAtMs()})
	}
	return opsapi.ListInstructions200JSONResponse(out), nil
}

func (a *API) ListSettlementBatches(ctx context.Context, r opsapi.ListSettlementBatchesRequestObject) (opsapi.ListSettlementBatchesResponseObject, error) {
	res, err := a.Payments.ListSettlementBatches(ctx, &paymentsv1.ListSettlementBatchesRequest{Limit: limit32(r.Params.Limit)})
	if err != nil {
		return nil, err
	}
	out := opsapi.SettlementBatchList{Batches: []opsapi.SettlementBatch{}}
	for _, b := range res.GetBatches() {
		out.Batches = append(out.Batches, opsapi.SettlementBatch{Rail: b.GetRail(), BatchId: b.GetBatchId(), ValueDate: b.GetValueDate(),
			GrossMinor: b.GetGrossMinor(), FeeMinor: b.GetFeeMinor(), NetMinor: b.GetNetMinor(), UnexplainedMinor: b.GetUnexplainedMinor(),
			Lines: int(b.GetLines()), MatchedLines: int(b.GetMatchedLines()), BankAccount: bffkit.Opt(b.GetBankAccount()),
			BankRef: bffkit.Opt(b.GetBankRef()), ImportedAtMs: b.GetImportedAtMs()})
	}
	return opsapi.ListSettlementBatches200JSONResponse(out), nil
}

func breakView(b *paymentsv1.ReconBreak) opsapi.ReconBreak {
	return opsapi.ReconBreak{BreakId: b.GetBreakId(), Kind: b.GetKind(), Rail: b.GetRail(), Subject: b.GetSubject(),
		AmountMinor: b.GetAmountMinor(), SubjectDate: b.GetSubjectDate(), DetectedAtMs: b.GetDetectedAtMs(), State: b.GetState(),
		Resolution: bffkit.Opt(b.GetResolution()), JournalRef: bffkit.Opt(b.GetJournalRef()), Note: bffkit.Opt(b.GetNote()),
		ResolvedBy: bffkit.Opt(b.GetResolvedBy()), ResolvedAtMs: bffkit.Opt(b.GetResolvedAtMs()), Suspense: b.GetSuspense()}
}

func (a *API) ListReconBreaks(ctx context.Context, r opsapi.ListReconBreaksRequestObject) (opsapi.ListReconBreaksResponseObject, error) {
	res, err := a.Payments.ListBreaks(ctx, &paymentsv1.ListBreaksRequest{State: bffkit.Val(r.Params.State), Limit: limit32(r.Params.Limit)})
	if err != nil {
		return nil, err
	}
	out := opsapi.ReconBreakList{Breaks: []opsapi.ReconBreak{}, Open: []opsapi.BreakCount{}, LastRunAtMs: bffkit.Opt(res.GetLastRunAtMs())}
	for _, b := range res.GetBreaks() {
		out.Breaks = append(out.Breaks, breakView(b))
	}
	for _, c := range res.GetOpen() {
		out.Open = append(out.Open, opsapi.BreakCount{Kind: c.GetKind(), Age: c.GetAge(), Count: int(c.GetCount()), AmountMinor: c.GetAmountMinor()})
	}
	return opsapi.ListReconBreaks200JSONResponse(out), nil
}

func (a *API) ResolveReconBreak(ctx context.Context, r opsapi.ResolveReconBreakRequestObject) (opsapi.ResolveReconBreakResponseObject, error) {
	id, b := r.BreakId.String(), r.Body
	var out *paymentsv1.ReconBreak
	_, err := a.act(ctx, action{Name: "recon.break.resolve", SubjectType: "RECON_BREAK", SubjectID: id, Reason: b.Resolution, Note: b.Note},
		func(ctx context.Context) (map[string]string, error) {
			res, err := a.Payments.ResolveBreak(ctx, &paymentsv1.ResolveBreakRequest{BreakId: id, Resolution: b.Resolution,
				JournalRef: bffkit.Val(b.JournalRef), Note: b.Note})
			if err != nil {
				return nil, err
			}
			out = res.GetBreak()
			return map[string]string{"kind": out.GetKind(), "resolution": out.GetResolution(), "journal": out.GetJournalRef()}, nil
		})
	if err != nil {
		return nil, err
	}
	return opsapi.ResolveReconBreak200JSONResponse(breakView(out)), nil
}

func (a *API) RunReconciliation(ctx context.Context, _ opsapi.RunReconciliationRequestObject) (opsapi.RunReconciliationResponseObject, error) {
	var res *paymentsv1.RunReconciliationResponse
	_, err := a.act(ctx, action{Name: "recon.run", SubjectType: "RECON", SubjectID: "all"},
		func(ctx context.Context) (map[string]string, error) {
			var err error
			res, err = a.Payments.RunReconciliation(ctx, &paymentsv1.RunReconciliationRequest{})
			return nil, err
		})
	if err != nil {
		return nil, err
	}
	return opsapi.RunReconciliation200JSONResponse(opsapi.ReconRun{BatchesImported: int(res.GetBatchesImported()),
		BankLinesImported: int(res.GetBankLinesImported()), JournalsConfirmed: int(res.GetJournalsConfirmed()),
		BreaksOpened: int(res.GetBreaksOpened()), BreaksCleared: int(res.GetBreaksCleared()), OpenBreaks: int(res.GetOpenBreaks()),
		AtMs: res.GetAtMs()}), nil
}
