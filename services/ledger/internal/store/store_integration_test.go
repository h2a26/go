package store_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/pgdb/pgtest"
	"github.com/h2a26/go/services/ledger/internal/postings"
	"github.com/h2a26/go/services/ledger/internal/store"
	"github.com/h2a26/go/services/ledger/migrations"
)

func completion(t *testing.T, rider, driver, method string) (postings.Journal, string) {
	t.Helper()
	trip := uuid.NewString()
	j, err := postings.Completion(&tripv1.FareFinalized{TripId: trip, RiderId: rider, DriverId: driver, PaymentMethod: method,
		AtMs: time.Date(2026, 12, 4, 17, 30, 0, 0, time.UTC).UnixMilli(),
		Breakdown: &pricingv1.FareBreakdown{RiderTotalMinor: 1860,
			Rider:  &pricingv1.FareLines{BaseMinor: 300, DistanceMinor: 1050, TimeMinor: 450, WaitingMinor: 60},
			Driver: &pricingv1.DriverLines{FareMinor: 1800, WaitingMinor: 60, CommissionMinor: 360}, DriverNetMinor: 1500}})
	if err != nil {
		t.Fatal(err)
	}
	return j, trip
}

func TestPostingIsIdempotentBalancedAndOrderFree(t *testing.T) {
	pool := pgtest.ServicePool(t, migrations.FS)
	s := store.Store{Pool: pool}
	ctx := context.Background()
	rider, driver := uuid.NewString(), uuid.NewString()
	done, trip := completion(t, rider, driver, "pm-1")

	// The capture is consumed before the completion journal (different topics, §5.6).
	capture, err := postings.Capture(&paymentsv1.ChargeCaptured{ChargeId: uuid.NewString(), TripId: trip, RiderId: rider,
		Psp: "devpsp", AmountMinor: 1860})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Post(ctx, capture); err != nil {
		t.Fatal(err)
	}
	var open int64
	if err := pool.QueryRow(ctx, "SELECT open_minor FROM receivable_items WHERE trip_id = $1", trip).Scan(&open); err != nil || open != -1860 {
		t.Fatalf("receivable before completion: %d %v", open, err)
	}

	// Ten redeliveries of the completion at once post it once.
	var wg sync.WaitGroup
	results := make([]store.Posted, 10)
	for i := range results {
		wg.Go(func() {
			var err error
			if results[i], err = s.Post(ctx, done); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	fresh := 0
	for _, r := range results {
		if !r.Replay {
			fresh++
		}
		if r.TxnID != results[0].TxnID {
			t.Fatal("replays returned different transactions")
		}
	}
	if fresh != 1 {
		t.Fatalf("%d fresh postings", fresh)
	}

	var closed bool
	if err := pool.QueryRow(ctx, "SELECT open_minor, closed_at IS NOT NULL FROM receivable_items WHERE trip_id = $1", trip).
		Scan(&open, &closed); err != nil || open != 0 || !closed {
		t.Fatalf("receivable after completion: %d %v %v", open, closed, err)
	}
	bs, err := s.Balances(ctx, []string{postings.RiderReceivable(rider), postings.RevenueCommission, postings.PSPClearing("devpsp")})
	if err != nil || bs[0].Amount != 0 || bs[1].Amount != 360 || bs[2].Amount != 1860 {
		t.Fatalf("balances %+v %v", bs, err)
	}
	if p, err := s.DriverPosition(ctx, driver); err != nil || p.Payable != 1500 || p.Receivable != 0 {
		t.Fatalf("position %+v %v", p, err)
	}
	// 01:30 MYT on the 5th.
	rows, err := s.Earnings(ctx, driver, "2026-12-05", "2026-12-05")
	if err != nil || len(rows) != 3 {
		t.Fatalf("earnings %+v %v", rows, err)
	}
	j, err := s.Journal(ctx, done.Ref)
	if err != nil || len(j.Entries) != len(done.Lines) || j.TemplateVersion != postings.TemplateVersion {
		t.Fatalf("journal %v %v", j, err)
	}
	if tb, err := s.NetOfAllEntries(ctx); err != nil || tb != 0 {
		t.Fatalf("trial balance %d %v", tb, err)
	}
	var n int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM outbox WHERE ce_type = 'rh.ledger.v1.JournalPosted'").Scan(&n); err != nil || n != 2 {
		t.Fatalf("%d JournalPosted %v", n, err)
	}
}

func TestCashTripPutsTheDriverInDebt(t *testing.T) {
	pool := pgtest.ServicePool(t, migrations.FS)
	s := store.Store{Pool: pool}
	ctx := context.Background()
	driver := uuid.NewString()
	j, _ := completion(t, uuid.NewString(), driver, "CASH")
	if _, err := s.Post(ctx, j); err != nil {
		t.Fatal(err)
	}
	if p, err := s.DriverPosition(ctx, driver); err != nil || p.Payable != 0 || p.Receivable != 360 {
		t.Fatalf("position %+v %v", p, err)
	}
}

func TestEntriesAreInsertOnlyAndBalanced(t *testing.T) {
	pool := pgtest.ServicePool(t, migrations.FS)
	s := store.Store{Pool: pool}
	ctx := context.Background()
	j, _ := completion(t, uuid.NewString(), uuid.NewString(), "pm-1")
	if _, err := s.Post(ctx, j); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE ledger_entries SET amount_minor = 1"); err == nil {
		t.Fatal("entry updated")
	}
	if _, err := pool.Exec(ctx, "DELETE FROM journal_refs"); err == nil {
		t.Fatal("ref deleted")
	}
	if _, err := pool.Exec(ctx, "TRUNCATE ledger_entries, journal_transactions, journal_refs"); err == nil {
		t.Fatal("journal truncated")
	}
	// A one-sided entry fails at commit, whatever wrote it.
	_, err := pool.Exec(ctx, `WITH t AS (INSERT INTO journal_transactions (id, external_ref, type, template_version, occurred_at, posted_at)
		VALUES ($1, 'x', 'X', 1, now(), now()) RETURNING id)
		INSERT INTO ledger_entries (txn_id, line, account_id, direction, amount_minor, line_kind)
		SELECT t.id, 1, (SELECT id FROM accounts LIMIT 1), 'D', 5, 'X' FROM t`, uuid.New())
	if err == nil {
		t.Fatal("unbalanced transaction committed")
	}
}

// TSD §5.8: a ledger that follows the templates passes every check; a voucher used before
// its refund is posted, or a trip paid twice, is found once it has lasted past Settle.
func TestInvariants(t *testing.T) {
	pool := pgtest.ServicePool(t, migrations.FS)
	s := store.Store{Pool: pool}
	ctx := context.Background()
	rider, driver := uuid.NewString(), uuid.NewString()
	done, trip := completion(t, rider, driver, "pm-1")
	capture := func(amount int64) postings.Journal {
		j, err := postings.Capture(&paymentsv1.ChargeCaptured{ChargeId: uuid.NewString(), TripId: trip, RiderId: rider,
			Psp: "devpsp", AmountMinor: amount, AtMs: time.Now().UnixMilli()})
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	for _, j := range []postings.Journal{done, capture(1860)} {
		if _, err := s.Post(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	later := time.Now().Add(2 * store.Settle)
	if vs, _, err := s.Invariants(ctx, later); err != nil || len(vs) != 0 {
		t.Fatalf("a clean ledger: %+v %v", vs, err)
	}

	// The same trip captured twice, and a voucher used with no voucher issued.
	refund := uuid.NewString()
	used, err := postings.Completion(&tripv1.FareFinalized{TripId: uuid.NewString(), RiderId: rider, DriverId: driver,
		PaymentMethod: "CASH", AtMs: time.Now().UnixMilli(), Breakdown: &pricingv1.FareBreakdown{RiderTotalMinor: 0,
			VoucherRefundId: refund, Rider: &pricingv1.FareLines{BaseMinor: 1000, VoucherMinor: 1000},
			Driver: &pricingv1.DriverLines{FareMinor: 1000, CommissionMinor: 200}, DriverNetMinor: 800}})
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range []postings.Journal{capture(1860), used} {
		if _, err := s.Post(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	if vs, _, _ := s.Invariants(ctx, time.Now()); len(vs) != 0 {
		t.Fatalf("flagged before Settle: %+v", vs)
	}
	vs, _, err := s.Invariants(ctx, later)
	got := map[string]string{}
	for _, v := range vs {
		got[v.Check] = v.Subject
	}
	if err != nil || len(vs) != 2 || got[store.CheckOverpaid] != trip || got[store.CheckNegativeAccount] != postings.VoucherLiability(refund) {
		t.Fatalf("violations %+v %v", vs, err)
	}
}
