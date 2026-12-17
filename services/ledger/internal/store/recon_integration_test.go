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

// TestSettlementConservesMoney follows a card payment through capture, settlement and the
// bank (TSD §5.13): psp_clearing and settlement_clearing end at zero, the bank holds the
// net, the fee is an expense, and money nobody explained sits in suspense.
func TestSettlementConservesMoney(t *testing.T) {
	pool := pgtest.ServicePool(t, migrations.FS)
	s := store.Store{Pool: pool}
	ctx := context.Background()
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, myt)
	rider := uuid.NewString()
	charge := uuid.NewString()
	capture := must(postings.Capture(&paymentsv1.ChargeCaptured{ChargeId: charge, TripId: uuid.NewString(), RiderId: rider,
		AmountMinor: 2000, Psp: "devpsp", AtMs: at.UnixMilli()}))(t)
	must(s.Post(ctx, capture))(t)

	// The batch: the RM 20 payment at a 1.5% fee, plus a RM 3 line nobody explains.
	batch := must(postings.Settlement(&paymentsv1.SettlementBatchReconciled{Rail: "devpsp", BatchId: "devpsp-20261211-0001",
		ValueDate: "2026-12-11", PaymentsMinor: 2000, FeesMinor: 30 + 5, UnexplainedMinor: 300, NetMinor: 2000 - 35 + 300,
		AtMs: at.Add(24 * time.Hour).UnixMilli()}))(t)
	must(s.Post(ctx, batch))(t)
	bank := must(postings.BankLine(&paymentsv1.BankLineReconciled{Account: "operating", BankRef: "SB1", ValueDate: "2026-12-11",
		AmountMinor: 2265, Rail: "devpsp", BatchId: "devpsp-20261211-0001", AtMs: at.Add(25 * time.Hour).UnixMilli()}))(t)
	must(s.Post(ctx, bank))(t)
	stray := must(postings.BankLine(&paymentsv1.BankLineReconciled{Account: "operating", BankRef: "SB2", ValueDate: "2026-12-11",
		AmountMinor: 1234, AtMs: at.Add(25 * time.Hour).UnixMilli()}))(t)
	must(s.Post(ctx, stray))(t)

	tb := must(s.TrialBalance(ctx, "2026-12-11"))(t)
	if tb.Debit != tb.Credit {
		t.Fatalf("trial balance %d / %d", tb.Debit, tb.Credit)
	}
	bal := map[string]int64{}
	for _, r := range tb.Rows {
		bal[r.Entry.Key] = r.Debit - r.Credit
	}
	want := map[string]int64{"psp_clearing:*": 0, "settlement_clearing:*": 0, "bank:*": 2265 + 1234,
		postings.ExpensePSPFees: 35, postings.Suspense: -(300 + 1234), "rider_receivable:*": -2000}
	for k, v := range want {
		if bal[k] != v {
			t.Errorf("%s: %d, want %d (%v)", k, bal[k], v, bal)
		}
	}

	// The ledger leg of reconciliation: amounts per account, or the journal's total.
	found := must(s.LookupJournals(ctx, postings.PSPClearing("devpsp"),
		[]string{"charge:" + charge + ":capture", "settle:devpsp:devpsp-20261211-0001", "charge:nope:capture"}))(t)
	if len(found) != 2 || found[0].Ref != "charge:"+charge+":capture" || found[0].Debit != 2000 || found[0].Credit != 0 ||
		found[1].Credit != 2000 || found[0].AccountingDate != "2026-12-10" {
		t.Fatalf("lookup: %+v", found)
	}
	other := must(s.LookupJournals(ctx, postings.Bank("operating"), []string{"charge:" + charge + ":capture"}))(t)
	if len(other) != 1 || other[0].Debit != 0 || other[0].Credit != 0 {
		t.Fatalf("a journal that never touched the account: %+v", other)
	}
	total := must(s.LookupJournals(ctx, "", []string{"bank:operating:SB2"}))(t)
	if len(total) != 1 || total[0].Debit != 1234 || total[0].Credit != 1234 {
		t.Fatalf("total: %+v", total)
	}
}
