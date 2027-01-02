package api

import (
	"context"

	"github.com/google/uuid"

	"github.com/h2a26/go/gen/openapi/opsapi"
	ledgerv1 "github.com/h2a26/go/gen/rh/ledger/v1"
	"github.com/h2a26/go/internal/bffkit"
)

// The ledger of record for Finance (PAY-FR-14, payments-ledger TSD §5.12). The ledger keeps
// four-eyes and the chart; the console routes, audits the changes and shapes the views.

func day(d interface{ String() string }) string { return d.String() }

func (a *API) GetTrialBalance(ctx context.Context, r opsapi.GetTrialBalanceRequestObject) (opsapi.GetTrialBalanceResponseObject, error) {
	res, err := a.Ledger.GetTrialBalance(ctx, &ledgerv1.GetTrialBalanceRequest{Date: day(r.Params.Date)})
	if err != nil {
		return nil, err
	}
	out := opsapi.TrialBalance{DebitTotalMinor: res.GetDebitTotalMinor(), CreditTotalMinor: res.GetCreditTotalMinor(), Final: res.GetFinal()}
	rows := res.GetRows()
	out.Rows = make([]struct {
		Accounts    int               `json:"accounts"`
		CreditMinor int64             `json:"credit_minor"`
		DebitMinor  int64             `json:"debit_minor"`
		Entry       opsapi.ChartEntry `json:"entry"`
	}, len(rows))
	for i, row := range rows {
		out.Rows[i].Accounts, out.Rows[i].DebitMinor, out.Rows[i].CreditMinor = int(row.GetAccounts()), row.GetDebitMinor(), row.GetCreditMinor()
		e := row.GetEntry()
		out.Rows[i].Entry = opsapi.ChartEntry{Key: e.GetKey(), Name: e.GetName(), Class: e.GetClass(), NormalSide: e.GetNormalSide(),
			ReportLine: e.GetReportLine(), GlCode: bffkit.Opt(e.GetGlCode())}
	}
	return opsapi.GetTrialBalance200JSONResponse(out), nil
}

func statementView(ls []*ledgerv1.StatementLine) []opsapi.StatementLine {
	out := make([]opsapi.StatementLine, 0, len(ls))
	for _, l := range ls {
		out = append(out, opsapi.StatementLine{Class: l.GetClass(), ReportLine: l.GetReportLine(), AmountMinor: l.GetAmountMinor()})
	}
	return out
}

func (a *API) GetStatements(ctx context.Context, r opsapi.GetStatementsRequestObject) (opsapi.GetStatementsResponseObject, error) {
	res, err := a.Ledger.GetStatements(ctx, &ledgerv1.GetStatementsRequest{FromDate: day(r.Params.From), ToDate: day(r.Params.To)})
	if err != nil {
		return nil, err
	}
	return opsapi.GetStatements200JSONResponse(opsapi.Statements{BalanceSheet: statementView(res.GetBalanceSheet()),
		AssetsMinor: res.GetAssetsMinor(), LiabilitiesMinor: res.GetLiabilitiesMinor(), EquityMinor: res.GetEquityMinor(),
		EarningsToDateMinor: res.GetEarningsToDateMinor(), ProfitAndLoss: statementView(res.GetProfitAndLoss()),
		RevenueMinor: res.GetRevenueMinor(), ExpenseMinor: res.GetExpenseMinor(), Final: res.GetFinal()}), nil
}

func (a *API) GetAccountHistory(ctx context.Context, r opsapi.GetAccountHistoryRequestObject) (opsapi.GetAccountHistoryResponseObject, error) {
	req := &ledgerv1.GetAccountHistoryRequest{AccountCode: r.Params.Account, FromDate: day(r.Params.From), ToDate: day(r.Params.To),
		PageToken: bffkit.Val(r.Params.PageToken)}
	if r.Params.PageSize != nil {
		req.PageSize = int32(*r.Params.PageSize) //nolint:gosec // the spec caps it at 200
	}
	res, err := a.Ledger.GetAccountHistory(ctx, req)
	if err != nil {
		return nil, err
	}
	out := opsapi.AccountHistory{AccountCode: res.GetAccountCode(), NormalSide: res.GetNormalSide(), OpeningMinor: res.GetOpeningMinor(),
		NextPageToken: bffkit.Opt(res.GetNextPageToken())}
	es := res.GetEntries()
	out.Entries = make([]struct {
		AccountingDate string  `json:"accounting_date"`
		AmountMinor    int64   `json:"amount_minor"`
		Direction      string  `json:"direction"`
		ExternalRef    string  `json:"external_ref"`
		LineKind       string  `json:"line_kind"`
		PostedAtMs     int64   `json:"posted_at_ms"`
		RunningMinor   int64   `json:"running_minor"`
		SubjectId      *string `json:"subject_id,omitempty"`
		Type           string  `json:"type"`
	}, len(es))
	for i, e := range es {
		o := &out.Entries[i]
		o.AccountingDate, o.AmountMinor, o.Direction, o.ExternalRef = e.GetAccountingDate(), e.GetAmountMinor(), e.GetDirection(), e.GetExternalRef()
		o.LineKind, o.PostedAtMs, o.RunningMinor, o.SubjectId, o.Type = e.GetLineKind(), e.GetPostedAtMs(), e.GetRunningMinor(), bffkit.Opt(e.GetSubjectId()), e.GetType()
	}
	return opsapi.GetAccountHistory200JSONResponse(out), nil
}

func (a *API) GetLedgerJournal(ctx context.Context, r opsapi.GetLedgerJournalRequestObject) (opsapi.GetLedgerJournalResponseObject, error) {
	res, err := a.Ledger.GetJournal(ctx, &ledgerv1.GetJournalRequest{ExternalRef: r.Params.Ref})
	if err != nil {
		return nil, err
	}
	t := res.GetTransaction()
	out := opsapi.Journal{TxnId: t.GetTxnId(), ExternalRef: t.GetExternalRef(), Type: t.GetType(), AccountingDate: t.GetAccountingDate(),
		LateFor: bffkit.Opt(t.GetLateFor()), ReversesTxnId: bffkit.Opt(t.GetReversesTxnId()), OccurredAtMs: t.GetOccurredAtMs(),
		PostedAtMs: t.GetPostedAtMs(), Entries: []opsapi.LedgerEntry{}}
	for _, e := range t.GetEntries() {
		out.Entries = append(out.Entries, opsapi.LedgerEntry{AccountCode: e.GetAccountCode(), Direction: opsapi.LedgerEntryDirection(e.GetDirection()),
			AmountMinor: e.GetAmountMinor(), LineKind: e.GetLineKind(), SubjectId: bffkit.Opt(e.GetSubjectId())})
	}
	return opsapi.GetLedgerJournal200JSONResponse(out), nil
}

func (a *API) ListLedgerDays(ctx context.Context, r opsapi.ListLedgerDaysRequestObject) (opsapi.ListLedgerDaysResponseObject, error) {
	res, err := a.Ledger.ListDays(ctx, &ledgerv1.ListDaysRequest{FromDate: day(r.Params.From), ToDate: day(r.Params.To)})
	if err != nil {
		return nil, err
	}
	out := opsapi.LedgerDays{ClosedThrough: bffkit.Opt(res.GetClosedThrough())}
	ds := res.GetDays()
	out.Days = make([]struct {
		Closed       bool   `json:"closed"`
		ClosedAtMs   *int64 `json:"closed_at_ms,omitempty"`
		CreditsMinor int64  `json:"credits_minor"`
		Date         string `json:"date"`
		DebitsMinor  int64  `json:"debits_minor"`
		Journals     int    `json:"journals"`
		LateJournals int    `json:"late_journals"`
	}, len(ds))
	for i, d := range ds {
		o := &out.Days[i]
		o.Closed, o.CreditsMinor, o.Date, o.DebitsMinor = d.GetClosed(), d.GetCreditsMinor(), d.GetDate(), d.GetDebitsMinor()
		o.Journals, o.LateJournals = int(d.GetJournals()), int(d.GetLateJournals())
		if d.GetClosed() {
			at := d.GetClosedAtMs()
			o.ClosedAtMs = &at
		}
	}
	return opsapi.ListLedgerDays200JSONResponse(out), nil
}

func adjustmentView(x *ledgerv1.Adjustment) opsapi.Adjustment {
	out := opsapi.Adjustment{AdjustmentId: x.GetId(), Kind: x.GetKind(), State: x.GetState(), Lines: []opsapi.AdjustmentLine{},
		ReversesRef: bffkit.Opt(x.GetReversesRef()), ReasonCode: x.GetReasonCode(), Note: x.GetNote(), ProposedBy: x.GetProposedBy(),
		ProposedAtMs: x.GetProposedAtMs(), DecidedBy: bffkit.Opt(x.GetDecidedBy()), DecisionNote: bffkit.Opt(x.GetDecisionNote()),
		ExternalRef: bffkit.Opt(x.GetExternalRef())}
	if x.GetDecidedAtMs() != 0 {
		at := x.GetDecidedAtMs()
		out.DecidedAtMs = &at
	}
	for _, l := range x.GetLines() {
		line := opsapi.AdjustmentLine{AccountCode: l.GetAccountCode(), Direction: opsapi.AdjustmentLineDirection(l.GetDirection()),
			AmountMinor: l.GetAmountMinor()}
		if id, err := uuid.Parse(l.GetSubjectId()); err == nil {
			line.SubjectId = &id
		}
		out.Lines = append(out.Lines, line)
	}
	return out
}

func (a *API) ListAdjustments(ctx context.Context, r opsapi.ListAdjustmentsRequestObject) (opsapi.ListAdjustmentsResponseObject, error) {
	req := &ledgerv1.ListAdjustmentsRequest{}
	if r.Params.State != nil {
		req.State = *r.Params.State
	}
	if r.Params.Limit != nil {
		req.Limit = int32(*r.Params.Limit) //nolint:gosec // the spec caps it at 100
	}
	res, err := a.Ledger.ListAdjustments(ctx, req)
	if err != nil {
		return nil, err
	}
	out := opsapi.AdjustmentList{Adjustments: []opsapi.Adjustment{}}
	for _, x := range res.GetAdjustments() {
		out.Adjustments = append(out.Adjustments, adjustmentView(x))
	}
	return opsapi.ListAdjustments200JSONResponse(out), nil
}

func (a *API) ProposeAdjustment(ctx context.Context, r opsapi.ProposeAdjustmentRequestObject) (opsapi.ProposeAdjustmentResponseObject, error) {
	b := r.Body
	req := &ledgerv1.ProposeAdjustmentRequest{RequestId: bffkit.RequestID(ctx), Kind: string(b.Kind), ReversesRef: bffkit.Val(b.ReversesRef),
		ReasonCode: string(b.ReasonCode), Note: b.Note}
	for _, l := range bffkit.Val(b.Lines) {
		line := &ledgerv1.AdjustmentLine{AccountCode: l.AccountCode, Direction: string(l.Direction), AmountMinor: l.AmountMinor}
		if l.SubjectId != nil {
			line.SubjectId = l.SubjectId.String()
		}
		req.Lines = append(req.Lines, line)
	}
	var out *ledgerv1.Adjustment
	_, err := a.act(ctx, action{Name: "ledger.adjustment.propose", SubjectType: "LEDGER", SubjectID: bffkit.Val(b.ReversesRef),
		Reason: string(b.ReasonCode), Note: b.Note}, func(ctx context.Context) (map[string]string, error) {
		res, err := a.Ledger.ProposeAdjustment(ctx, req)
		if err != nil {
			return nil, err
		}
		out = res.GetAdjustment()
		return map[string]string{"adjustment_id": out.GetId(), "kind": out.GetKind()}, nil
	})
	if err != nil {
		return nil, err
	}
	return opsapi.ProposeAdjustment200JSONResponse(adjustmentView(out)), nil
}

func (a *API) ApproveAdjustment(ctx context.Context, r opsapi.ApproveAdjustmentRequestObject) (opsapi.ApproveAdjustmentResponseObject, error) {
	id, note := r.AdjustmentId.String(), bffkit.Val(r.Body.Note)
	var out *ledgerv1.Adjustment
	_, err := a.act(ctx, action{Name: "ledger.adjustment.approve", SubjectType: "ADJUSTMENT", SubjectID: id, Note: note},
		func(ctx context.Context) (map[string]string, error) {
			res, err := a.Ledger.ApproveAdjustment(ctx, &ledgerv1.ApproveAdjustmentRequest{AdjustmentId: id, Note: note})
			if err != nil {
				return nil, err
			}
			out = res.GetAdjustment()
			return map[string]string{"state": out.GetState(), "journal": out.GetExternalRef()}, nil
		})
	if err != nil {
		return nil, err
	}
	return opsapi.ApproveAdjustment200JSONResponse(adjustmentView(out)), nil
}

func (a *API) RejectAdjustment(ctx context.Context, r opsapi.RejectAdjustmentRequestObject) (opsapi.RejectAdjustmentResponseObject, error) {
	id, note := r.AdjustmentId.String(), bffkit.Val(r.Body.Note)
	var out *ledgerv1.Adjustment
	_, err := a.act(ctx, action{Name: "ledger.adjustment.reject", SubjectType: "ADJUSTMENT", SubjectID: id, Note: note},
		func(ctx context.Context) (map[string]string, error) {
			res, err := a.Ledger.RejectAdjustment(ctx, &ledgerv1.RejectAdjustmentRequest{AdjustmentId: id, Note: note})
			if err != nil {
				return nil, err
			}
			out = res.GetAdjustment()
			return map[string]string{"state": out.GetState()}, nil
		})
	if err != nil {
		return nil, err
	}
	return opsapi.RejectAdjustment200JSONResponse(adjustmentView(out)), nil
}

func monthView(m *ledgerv1.LedgerMonth) opsapi.LedgerMonth {
	out := opsapi.LedgerMonth{Month: m.GetMonth(), State: m.GetState(), ProposedBy: m.GetProposedBy(), ProposedAtMs: m.GetProposedAtMs(),
		ApprovedBy: bffkit.Opt(m.GetApprovedBy())}
	if m.GetApprovedAtMs() != 0 {
		at := m.GetApprovedAtMs()
		out.ApprovedAtMs = &at
	}
	return out
}

func (a *API) ListLedgerMonths(ctx context.Context, _ opsapi.ListLedgerMonthsRequestObject) (opsapi.ListLedgerMonthsResponseObject, error) {
	res, err := a.Ledger.ListMonths(ctx, &ledgerv1.ListMonthsRequest{})
	if err != nil {
		return nil, err
	}
	out := opsapi.LedgerMonthList{Months: []opsapi.LedgerMonth{}}
	for _, m := range res.GetMonths() {
		out.Months = append(out.Months, monthView(m))
	}
	return opsapi.ListLedgerMonths200JSONResponse(out), nil
}

func (a *API) ProposeMonthClose(ctx context.Context, r opsapi.ProposeMonthCloseRequestObject) (opsapi.ProposeMonthCloseResponseObject, error) {
	var out *ledgerv1.LedgerMonth
	_, err := a.act(ctx, action{Name: "ledger.month.propose_close", SubjectType: "MONTH", SubjectID: r.Month},
		func(ctx context.Context) (map[string]string, error) {
			res, err := a.Ledger.ProposeMonthClose(ctx, &ledgerv1.ProposeMonthCloseRequest{Month: r.Month})
			if err != nil {
				return nil, err
			}
			out = res.GetMonth()
			return map[string]string{"state": out.GetState()}, nil
		})
	if err != nil {
		return nil, err
	}
	return opsapi.ProposeMonthClose200JSONResponse(monthView(out)), nil
}

func (a *API) ApproveMonthClose(ctx context.Context, r opsapi.ApproveMonthCloseRequestObject) (opsapi.ApproveMonthCloseResponseObject, error) {
	var out *ledgerv1.LedgerMonth
	_, err := a.act(ctx, action{Name: "ledger.month.approve_close", SubjectType: "MONTH", SubjectID: r.Month},
		func(ctx context.Context) (map[string]string, error) {
			res, err := a.Ledger.ApproveMonthClose(ctx, &ledgerv1.ApproveMonthCloseRequest{Month: r.Month})
			if err != nil {
				return nil, err
			}
			out = res.GetMonth()
			return map[string]string{"state": out.GetState()}, nil
		})
	if err != nil {
		return nil, err
	}
	return opsapi.ApproveMonthClose200JSONResponse(monthView(out)), nil
}
