package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/pgdb/pgtest"
	"github.com/h2a26/go/services/ledger/internal/postings"
	"github.com/h2a26/go/services/ledger/internal/store"
	"github.com/h2a26/go/services/ledger/migrations"
)

// TestPayablesAndPayouts is TSD §5.14: the closed day's driver_payable and debt, today's
// beside them, and the payout journals keeping the books balanced.
func TestPayablesAndPayouts(t *testing.T) {
	pool := pgtest.ServicePool(t, migrations.FS)
	c := &clock{t: time.Date(2026, 12, 10, 12, 0, 0, 0, myt)}
	s := store.Store{Pool: pool, Now: c.now}
	ctx := context.Background()
	earner, debtor := uuid.NewString(), uuid.NewString()
	for _, d := range []string{earner, earner, debtor} {
		j, _ := completedAt(t, c.t, uuid.NewString(), d)
		must(s.Post(ctx, j))(t)
	}
	// The debtor owes RM 4 of cash-trip commission.
	must(s.Post(ctx, postings.Journal{Ref: "test:debt:" + debtor, Type: postings.TypeCompletion, Version: 1, OccurredAt: c.t,
		Lines: []postings.Line{{Account: postings.DriverCommissionReceivable(debtor), Side: postings.Debit, Amount: 400, Kind: postings.KindCommission},
			{Account: postings.RevenueCommission, Side: postings.Credit, Amount: 400, Kind: postings.KindCommission}}}))(t)

	_, err := s.Payables(ctx, "2026-12-10", "")
	wantReason(t, err, store.ReasonDayNotClosed)
	// Before the first journal: nothing was owed.
	if ps, err := s.Payables(ctx, "2026-12-09", ""); err != nil || len(ps) != 0 {
		t.Fatalf("before the ledger began: %v %v", ps, err)
	}
	must(s.CloseDue(ctx, time.Date(2026, 12, 11, 1, 0, 0, 0, myt), 30*time.Minute))(t)

	// A trip on the 11th moves today's balance, not the closed day's.
	c.t = time.Date(2026, 12, 11, 9, 0, 0, 0, myt)
	j, _ := completedAt(t, c.t, uuid.NewString(), earner)
	must(s.Post(ctx, j))(t)

	ps := must(s.Payables(ctx, "2026-12-10", ""))(t)
	got := map[string]store.Payable{}
	for _, p := range ps {
		got[p.DriverID] = p
	}
	if len(ps) != 2 || got[earner].ClosingPayable != 3000 || got[earner].CurrentPayable != 4500 ||
		got[debtor].ClosingPayable != 1500 || got[debtor].ClosingReceivable != 400 || got[debtor].CurrentReceivable != 400 {
		t.Fatalf("payables %+v", ps)
	}
	if after := must(s.Payables(ctx, "2026-12-10", ps[1].DriverID))(t); len(after) != 0 {
		t.Fatalf("after the last: %+v", after)
	}

	// The debtor's payout: RM 4 netted, RM 11 sent and paid with a 20 sen fee; the earner's
	// fails and comes back.
	pd, pe := uuid.NewString(), uuid.NewString()
	for _, j := range []postings.Journal{
		must(postings.PayoutReserved(&paymentsv1.PayoutRequested{PayoutId: pd, DriverId: debtor, Rail: "simrail", AmountMinor: 1100, NettingMinor: 400, AtMs: c.t.UnixMilli()}))(t),
		must(postings.PayoutPaid(&paymentsv1.PayoutSettled{PayoutId: pd, DriverId: debtor, Rail: "simrail", AmountMinor: 1100, FeeMinor: 20, AtMs: c.t.UnixMilli()}))(t),
		must(postings.PayoutReserved(&paymentsv1.PayoutRequested{PayoutId: pe, DriverId: earner, Rail: "simrail", AmountMinor: 3000, AtMs: c.t.UnixMilli()}))(t),
		must(postings.PayoutReversed(&paymentsv1.PayoutFailed{PayoutId: pe, DriverId: earner, Rail: "simrail", AmountMinor: 3000, AtMs: c.t.UnixMilli()}))(t),
	} {
		must(s.Post(ctx, j))(t)
	}
	pos := must(s.DriverPosition(ctx, debtor))(t)
	if pos.Payable != 0 || pos.Receivable != 0 {
		t.Fatalf("debtor after payout: %+v", pos)
	}
	if pos := must(s.DriverPosition(ctx, earner))(t); pos.Payable != 4500 {
		t.Fatalf("earner after a failed payout: %+v", pos)
	}
	// Statements reconcile: opening + earnings − paid + returned = closing (PAY-BR-11).
	for _, drv := range []string{earner, debtor} {
		st := must(s.DriverStatement(ctx, drv, "2026-12-10", "2026-12-11"))(t)
		sum := st.Opening - st.PaidOut + st.Returned
		for _, l := range st.Earnings {
			sum += l.Amount
		}
		if sum != st.Closing || !st.Provisional || st.Opening != 0 {
			t.Fatalf("statement of %s does not add up: %+v", drv, st)
		}
	}
	st := must(s.DriverStatement(ctx, debtor, "2026-12-10", "2026-12-11"))(t)
	if st.Closing != 0 || st.PaidOut != 1100 || st.Returned != 0 {
		t.Fatalf("debtor's statement: %+v", st)
	}
	st = must(s.DriverStatement(ctx, earner, "2026-12-11", "2026-12-11"))(t)
	if st.Opening != 3000 || st.Closing != 4500 || st.PaidOut != 3000 || st.Returned != 3000 {
		t.Fatalf("earner's statement of the 11th: %+v", st)
	}
	if _, err := s.DriverStatement(ctx, earner, "2026-12-11", "2026-12-01"); err == nil {
		t.Fatal("a period that ends before it starts")
	}

	tb := must(s.TrialBalance(ctx, "2026-12-11"))(t)
	bal := map[string]int64{}
	for _, r := range tb.Rows {
		bal[r.Entry.Key] = r.Debit - r.Credit
	}
	if tb.Debit != tb.Credit || bal[postings.PayoutClearing] != 0 || bal["bank:*"] != -1120 || bal[postings.ExpensePayoutFees] != 20 {
		t.Fatalf("trial balance %d/%d %v", tb.Debit, tb.Credit, bal)
	}
}
