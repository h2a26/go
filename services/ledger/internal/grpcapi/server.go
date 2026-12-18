// Package grpcapi serves rh.ledger.v1.LedgerService (payments-ledger TSD §2.2): balances,
// driver positions, earnings and journals, and Finance's ledger of record (§5.12). Posting
// happens from the consumers and, over gRPC, only through an approved adjustment.
package grpcapi

import (
	"context"
	"time"

	ledgerv1 "github.com/h2a26/go/gen/rh/ledger/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/ledger/internal/chart"
	"github.com/h2a26/go/services/ledger/internal/postings"
	"github.com/h2a26/go/services/ledger/internal/store"
)

// MaxEarningsDays bounds one GetEarnings range.
const MaxEarningsDays = 93

// Server implements ledgerv1.LedgerServiceServer.
type Server struct {
	ledgerv1.UnimplementedLedgerServiceServer
	Store store.Store
}

func (s *Server) GetBalances(ctx context.Context, r *ledgerv1.GetBalancesRequest) (*ledgerv1.GetBalancesResponse, error) {
	if len(r.GetAccountCodes()) == 0 || len(r.GetAccountCodes()) > 100 {
		return nil, apperr.New(apperr.Invalid, "", "1 to 100 account codes")
	}
	bs, err := s.Store.Balances(ctx, r.GetAccountCodes())
	if err != nil {
		return nil, err
	}
	out := &ledgerv1.GetBalancesResponse{}
	for _, b := range bs {
		out.Balances = append(out.Balances, &ledgerv1.Balance{AccountCode: b.Code, BalanceMinor: b.Amount, NormalSide: string(b.Normal)})
	}
	return out, nil
}

func (s *Server) GetDriverPosition(ctx context.Context, r *ledgerv1.GetDriverPositionRequest) (*ledgerv1.GetDriverPositionResponse, error) {
	p, err := s.Store.DriverPosition(ctx, r.GetDriverId())
	if err != nil {
		return nil, err
	}
	return &ledgerv1.GetDriverPositionResponse{PayableMinor: p.Payable, CommissionReceivableMinor: p.Receivable,
		NetMinor: p.Payable - p.Receivable}, nil
}

func (s *Server) GetEarnings(ctx context.Context, r *ledgerv1.GetEarningsRequest) (*ledgerv1.GetEarningsResponse, error) {
	from, err1 := time.Parse(time.DateOnly, r.GetFromDate())
	to, err2 := time.Parse(time.DateOnly, r.GetToDate())
	if err1 != nil || err2 != nil || to.Before(from) || to.Sub(from) > MaxEarningsDays*24*time.Hour {
		return nil, apperr.New(apperr.Invalid, "", "from_date and to_date are YYYY-MM-DD, in order, at most 93 days apart")
	}
	if _, err := postings.Describe(postings.DriverPayable(r.GetDriverId())); err != nil {
		return nil, apperr.New(apperr.Invalid, "", "driver_id is not a UUID")
	}
	rows, err := s.Store.Earnings(ctx, r.GetDriverId(), r.GetFromDate(), r.GetToDate())
	if err != nil {
		return nil, err
	}
	out := &ledgerv1.GetEarningsResponse{}
	totals := map[string]*ledgerv1.EarningsLine{}
	var day *ledgerv1.EarningsDay
	for _, row := range rows {
		if day == nil || day.Date != row.Date {
			day = &ledgerv1.EarningsDay{Date: row.Date}
			out.Days = append(out.Days, day)
		}
		day.Lines = append(day.Lines, &ledgerv1.EarningsLine{Kind: row.Kind, AmountMinor: row.Amount})
		day.Trips += int32(row.Trips)
		out.Trips += int32(row.Trips)
		if !postings.Memo(row.Kind) {
			day.NetMinor += row.Amount
			out.NetMinor += row.Amount
		}
		t, ok := totals[row.Kind]
		if !ok {
			t = &ledgerv1.EarningsLine{Kind: row.Kind}
			totals[row.Kind] = t
			out.Totals = append(out.Totals, t)
		}
		t.AmountMinor += row.Amount
	}
	return out, nil
}

func (s *Server) GetJournal(ctx context.Context, r *ledgerv1.GetJournalRequest) (*ledgerv1.GetJournalResponse, error) {
	t, err := s.Store.Journal(ctx, r.GetExternalRef())
	if err != nil {
		return nil, err
	}
	return &ledgerv1.GetJournalResponse{Transaction: t}, nil
}

// Ledger of record (slice E1, TSD §5.12). The policy lets only Finance staff call these;
// the staff member is the call's staff identity.

// maxReportDays bounds a report's date range.
const maxReportDays = 366

func dateRange(from, to string) error {
	f, err1 := time.Parse(time.DateOnly, from)
	t, err2 := time.Parse(time.DateOnly, to)
	if err1 != nil || err2 != nil || t.Before(f) || t.Sub(f) > maxReportDays*24*time.Hour {
		return apperr.New(apperr.Invalid, "", "from_date and to_date are YYYY-MM-DD, in order, at most 366 days apart")
	}
	return nil
}

func adjustmentProto(a store.Adjustment) *ledgerv1.Adjustment {
	out := &ledgerv1.Adjustment{Id: a.ID, Kind: a.Kind, State: a.State, ReversesRef: a.ReversesRef, ReasonCode: a.Reason,
		Note: a.Note, ProposedBy: a.ProposedBy, ProposedAtMs: a.ProposedAt.UnixMilli(), DecidedBy: a.DecidedBy,
		DecisionNote: a.DecisionNote}
	if a.DecidedAt != nil {
		out.DecidedAtMs = a.DecidedAt.UnixMilli()
	}
	if a.State == store.StatePosted {
		out.ExternalRef = a.Ref()
	}
	for _, l := range a.Lines {
		out.Lines = append(out.Lines, &ledgerv1.AdjustmentLine{AccountCode: l.Account, Direction: l.Side, AmountMinor: l.Amount, SubjectId: l.Subject})
	}
	return out
}

func (s *Server) ProposeAdjustment(ctx context.Context, r *ledgerv1.ProposeAdjustmentRequest) (*ledgerv1.ProposeAdjustmentResponse, error) {
	a := store.Adjustment{RequestID: r.GetRequestId(), Kind: r.GetKind(), ReversesRef: r.GetReversesRef(), Reason: r.GetReasonCode(),
		Note: r.GetNote(), ProposedBy: grpcx.StaffID(ctx)}
	for _, l := range r.GetLines() {
		a.Lines = append(a.Lines, store.AdjustmentLine{Account: l.GetAccountCode(), Side: l.GetDirection(), Amount: l.GetAmountMinor(), Subject: l.GetSubjectId()})
	}
	out, err := s.Store.ProposeAdjustment(ctx, a)
	if err != nil {
		return nil, err
	}
	return &ledgerv1.ProposeAdjustmentResponse{Adjustment: adjustmentProto(out)}, nil
}

func (s *Server) ApproveAdjustment(ctx context.Context, r *ledgerv1.ApproveAdjustmentRequest) (*ledgerv1.ApproveAdjustmentResponse, error) {
	out, err := s.Store.ApproveAdjustment(ctx, grpcx.StaffID(ctx), r.GetAdjustmentId(), r.GetNote())
	if err != nil {
		return nil, err
	}
	return &ledgerv1.ApproveAdjustmentResponse{Adjustment: adjustmentProto(out)}, nil
}

func (s *Server) RejectAdjustment(ctx context.Context, r *ledgerv1.RejectAdjustmentRequest) (*ledgerv1.RejectAdjustmentResponse, error) {
	out, err := s.Store.RejectAdjustment(ctx, grpcx.StaffID(ctx), r.GetAdjustmentId(), r.GetNote())
	if err != nil {
		return nil, err
	}
	return &ledgerv1.RejectAdjustmentResponse{Adjustment: adjustmentProto(out)}, nil
}

func (s *Server) ListAdjustments(ctx context.Context, r *ledgerv1.ListAdjustmentsRequest) (*ledgerv1.ListAdjustmentsResponse, error) {
	switch r.GetState() {
	case "", store.StatePending, store.StatePosted, store.StateRejected:
	default:
		return nil, apperr.New(apperr.Invalid, "", "state is PENDING, POSTED or REJECTED")
	}
	as, err := s.Store.Adjustments(ctx, r.GetState(), int(r.GetLimit()))
	if err != nil {
		return nil, err
	}
	out := &ledgerv1.ListAdjustmentsResponse{}
	for _, a := range as {
		out.Adjustments = append(out.Adjustments, adjustmentProto(a))
	}
	return out, nil
}

func entryProto(e chart.Entry) *ledgerv1.ChartEntry {
	return &ledgerv1.ChartEntry{Key: e.Key, Name: e.Name, Class: e.Class, NormalSide: string(postings.NormalSide(e.Class)),
		ReportLine: e.ReportLine, GlCode: e.GLCode}
}

func (s *Server) GetTrialBalance(ctx context.Context, r *ledgerv1.GetTrialBalanceRequest) (*ledgerv1.GetTrialBalanceResponse, error) {
	if _, err := time.Parse(time.DateOnly, r.GetDate()); err != nil {
		return nil, apperr.New(apperr.Invalid, "", "date is YYYY-MM-DD")
	}
	t, err := s.Store.TrialBalance(ctx, r.GetDate())
	if err != nil {
		return nil, err
	}
	out := &ledgerv1.GetTrialBalanceResponse{DebitTotalMinor: t.Debit, CreditTotalMinor: t.Credit, Final: t.Final}
	for _, row := range t.Rows {
		out.Rows = append(out.Rows, &ledgerv1.TrialBalanceRow{Entry: entryProto(row.Entry), Accounts: int32(row.Accounts),
			DebitMinor: row.Debit, CreditMinor: row.Credit})
	}
	return out, nil
}

func statementLines(ls []store.Line) []*ledgerv1.StatementLine {
	out := make([]*ledgerv1.StatementLine, 0, len(ls))
	for _, l := range ls {
		out = append(out, &ledgerv1.StatementLine{Class: l.Class, ReportLine: l.ReportLine, AmountMinor: l.Amount})
	}
	return out
}

func (s *Server) GetStatements(ctx context.Context, r *ledgerv1.GetStatementsRequest) (*ledgerv1.GetStatementsResponse, error) {
	if err := dateRange(r.GetFromDate(), r.GetToDate()); err != nil {
		return nil, err
	}
	st, err := s.Store.Statements(ctx, r.GetFromDate(), r.GetToDate())
	if err != nil {
		return nil, err
	}
	return &ledgerv1.GetStatementsResponse{BalanceSheet: statementLines(st.BalanceSheet), AssetsMinor: st.Assets,
		LiabilitiesMinor: st.Liabilities, EquityMinor: st.Equity, EarningsToDateMinor: st.EarningsToDate,
		ProfitAndLoss: statementLines(st.ProfitAndLoss), RevenueMinor: st.Revenue, ExpenseMinor: st.Expense, Final: st.Final}, nil
}

func (s *Server) GetAccountHistory(ctx context.Context, r *ledgerv1.GetAccountHistoryRequest) (*ledgerv1.GetAccountHistoryResponse, error) {
	if err := dateRange(r.GetFromDate(), r.GetToDate()); err != nil {
		return nil, err
	}
	h, err := s.Store.AccountHistory(ctx, r.GetAccountCode(), r.GetFromDate(), r.GetToDate(), r.GetPageToken(), int(r.GetPageSize()))
	if err != nil {
		return nil, err
	}
	out := &ledgerv1.GetAccountHistoryResponse{AccountCode: r.GetAccountCode(), NormalSide: string(h.Normal), OpeningMinor: h.Opening,
		NextPageToken: h.Next}
	for _, e := range h.Entries {
		out.Entries = append(out.Entries, &ledgerv1.HistoryEntry{ExternalRef: e.Ref, Type: e.Type, AccountingDate: e.AccountingDate,
			PostedAtMs: e.PostedAt.UnixMilli(), Direction: e.Side, AmountMinor: e.Amount, LineKind: e.Kind, SubjectId: e.Subject,
			RunningMinor: e.Running})
	}
	return out, nil
}

func (s *Server) ListDays(ctx context.Context, r *ledgerv1.ListDaysRequest) (*ledgerv1.ListDaysResponse, error) {
	if err := dateRange(r.GetFromDate(), r.GetToDate()); err != nil {
		return nil, err
	}
	days, err := s.Store.Days(ctx, r.GetFromDate(), r.GetToDate())
	if err != nil {
		return nil, err
	}
	through, err := s.Store.ClosedThrough(ctx)
	if err != nil {
		return nil, err
	}
	out := &ledgerv1.ListDaysResponse{ClosedThrough: through}
	for _, d := range days {
		day := &ledgerv1.LedgerDay{Date: d.Date, Closed: d.Closed, Journals: int32(d.Journals), LateJournals: int32(d.Late),
			DebitsMinor: d.Debits, CreditsMinor: d.Credits}
		if d.Closed {
			day.ClosedAtMs = d.ClosedAt.UnixMilli()
		}
		out.Days = append(out.Days, day)
	}
	return out, nil
}

func monthProto(m store.Month) *ledgerv1.LedgerMonth {
	out := &ledgerv1.LedgerMonth{Month: m.Month, State: m.State, ProposedBy: m.ProposedBy, ProposedAtMs: m.ProposedAt.UnixMilli(),
		ApprovedBy: m.ApprovedBy}
	if m.ApprovedAt != nil {
		out.ApprovedAtMs = m.ApprovedAt.UnixMilli()
	}
	return out
}

func (s *Server) ProposeMonthClose(ctx context.Context, r *ledgerv1.ProposeMonthCloseRequest) (*ledgerv1.ProposeMonthCloseResponse, error) {
	m, err := s.Store.ProposeMonthClose(ctx, grpcx.StaffID(ctx), r.GetMonth())
	if err != nil {
		return nil, err
	}
	return &ledgerv1.ProposeMonthCloseResponse{Month: monthProto(m)}, nil
}

func (s *Server) ApproveMonthClose(ctx context.Context, r *ledgerv1.ApproveMonthCloseRequest) (*ledgerv1.ApproveMonthCloseResponse, error) {
	m, err := s.Store.ApproveMonthClose(ctx, grpcx.StaffID(ctx), r.GetMonth())
	if err != nil {
		return nil, err
	}
	return &ledgerv1.ApproveMonthCloseResponse{Month: monthProto(m)}, nil
}

func (s *Server) ListMonths(ctx context.Context, _ *ledgerv1.ListMonthsRequest) (*ledgerv1.ListMonthsResponse, error) {
	ms, err := s.Store.Months(ctx)
	if err != nil {
		return nil, err
	}
	out := &ledgerv1.ListMonthsResponse{}
	for _, m := range ms {
		out.Months = append(out.Months, monthProto(m))
	}
	return out, nil
}

// LookupJournals is reconciliation's ledger leg (TSD §5.13), for payments.
func (s *Server) LookupJournals(ctx context.Context, r *ledgerv1.LookupJournalsRequest) (*ledgerv1.LookupJournalsResponse, error) {
	found, err := s.Store.LookupJournals(ctx, r.GetAccountCode(), r.GetExternalRefs())
	if err != nil {
		return nil, err
	}
	out := &ledgerv1.LookupJournalsResponse{}
	for _, j := range found {
		out.Found = append(out.Found, &ledgerv1.JournalAmount{ExternalRef: j.Ref, DebitMinor: j.Debit, CreditMinor: j.Credit,
			AccountingDate: j.AccountingDate})
	}
	return out, nil
}

// ReportReconStatus keeps payments' open breaks for month close (PAY-BR-26).
func (s *Server) ReportReconStatus(ctx context.Context, r *ledgerv1.ReportReconStatusRequest) (*ledgerv1.ReportReconStatusResponse, error) {
	days := make([]store.ReconDay, 0, len(r.GetDays()))
	for _, d := range r.GetDays() {
		days = append(days, store.ReconDay{Date: d.GetDate(), Count: int(d.GetOpenBreaks()), Minor: d.GetOpenMinor()})
	}
	if err := s.Store.ReportReconStatus(ctx, days); err != nil {
		return nil, err
	}
	return &ledgerv1.ReportReconStatusResponse{}, nil
}

// GetPayables serves payments' daily payout batch (TSD §5.14).
func (s *Server) GetPayables(ctx context.Context, r *ledgerv1.GetPayablesRequest) (*ledgerv1.GetPayablesResponse, error) {
	ps, err := s.Store.Payables(ctx, r.GetDay(), r.GetAfterDriverId())
	if err != nil {
		return nil, err
	}
	out := &ledgerv1.GetPayablesResponse{}
	for _, p := range ps {
		out.Payables = append(out.Payables, &ledgerv1.Payable{DriverId: p.DriverID, ClosingPayableMinor: p.ClosingPayable,
			ClosingReceivableMinor: p.ClosingReceivable, CurrentPayableMinor: p.CurrentPayable, CurrentReceivableMinor: p.CurrentReceivable})
	}
	if len(ps) == store.PayablesPage {
		out.NextAfterDriverId = ps[len(ps)-1].DriverID
	}
	return out, nil
}

// GetDriverStatement serves driver-bff's statements (TSD §5.14, PAY-BR-10, 11).
func (s *Server) GetDriverStatement(ctx context.Context, r *ledgerv1.GetDriverStatementRequest) (*ledgerv1.GetDriverStatementResponse, error) {
	st, err := s.Store.DriverStatement(ctx, r.GetDriverId(), r.GetFrom(), r.GetTo())
	if err != nil {
		return nil, err
	}
	out := &ledgerv1.GetDriverStatementResponse{OpeningMinor: st.Opening, ClosingMinor: st.Closing,
		PayoutsPaidMinor: st.PaidOut, PayoutsReturnedMinor: st.Returned, DebtPaidMinor: st.DebtPaid, Provisional: st.Provisional}
	for _, l := range st.Earnings {
		out.Earnings = append(out.Earnings, &ledgerv1.DriverStatementLine{Kind: l.Kind, AmountMinor: l.Amount})
	}
	for _, l := range st.Deductions {
		out.Deductions = append(out.Deductions, &ledgerv1.DriverStatementLine{Kind: l.Kind, AmountMinor: l.Amount})
	}
	return out, nil
}
