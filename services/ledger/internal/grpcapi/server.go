// Package grpcapi serves rh.ledger.v1.LedgerService (payments-ledger TSD §2.2): balances,
// driver positions, earnings and journals. Posting happens only from the consumers.
package grpcapi

import (
	"context"
	"time"

	ledgerv1 "github.com/h2a26/go/gen/rh/ledger/v1"
	"github.com/h2a26/go/internal/apperr"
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
