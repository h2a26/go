package payouts_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/payments/internal/payouts"
	"github.com/h2a26/go/services/payments/internal/rails"
)

// rider adds a rider with a bank account ending in suffix, as driver does; "" adds none.
func (f *fixture) rider(t *testing.T, suffix string) string {
	t.Helper()
	id := uuid.NewString()
	if suffix == "" {
		return id
	}
	account := fmt.Sprintf("8%05d%s", rand.IntN(100_000), suffix)
	f.payee(t, account, fmt.Sprintf("RIDER %d", rand.IntN(1e9)))
	if _, _, err := f.svc.SetBankAccount(as("rider", id, true), "MBB", account); err != nil {
		t.Fatal(err)
	}
	return id
}

// refund stores an approved BANK_TRANSFER refund for rider and its transfer.
func (f *fixture) refund(t *testing.T, rider string, amount int64) (string, error) {
	t.Helper()
	id := uuid.NewString()
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `INSERT INTO refunds (id, trip_id, rider_id, city, payment_method, method_kind, amount_minor,
		reason_code, liable_party, destination, state, requested_by, requester_id, request_id, params_version, created_at, updated_at)
		VALUES ($1, $2, $3, 'kl', 'CASH', 'CASH', $4, 'DRIVER_NO_SHOW', 'PLATFORM', 'BANK_TRANSFER', 'APPROVED', 'STAFF', 'cs1', $6,
		'v1', $5, $5)`, id, uuid.NewString(), rider, amount, f.now, "req-"+id); err != nil {
		t.Fatal(err)
	}
	return id, pgdb.InTx(ctx, f.pool, func(tx pgx.Tx) error {
		return f.svc.CreateRefundTransfer(ctx, tx, id, rider, amount, payouts.OriginAgent, f.now)
	})
}

func (f *fixture) refundState(t *testing.T, id string) string {
	t.Helper()
	var s string
	if err := f.pool.QueryRow(context.Background(), `SELECT r.state || '/' || coalesce(r.destination, '') || '/' || t.state
		FROM refunds r JOIN refund_transfers t ON t.refund_id = r.id WHERE r.id = $1`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestRefundTransfers is PAY-BR-31 against the simulated rail: a refund paid to the rider's
// bank, one whose transfer fails and one that comes back, both becoming vouchers, and one
// that waits for its account's cool-off.
func TestRefundTransfers(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.now = time.Date(2026, 12, 16, 10, 0, 0, 0, rails.MYT)
	paid, failing, returning := f.rider(t, "0001"), f.rider(t, "0002"), f.rider(t, "0003")
	f.now = f.now.Add(48 * time.Hour) // Friday the 18th: those accounts have cooled off
	cooling := f.rider(t, "0001")

	if _, err := f.refund(t, f.rider(t, ""), 500); apperr.ReasonOf(err) != payouts.ReasonNoAccount {
		t.Fatalf("a rider without an account: %v", err)
	}
	ids := map[string]string{}
	for name, r := range map[string]string{"paid": paid, "failing": failing, "returning": returning, "cooling": cooling} {
		id, err := f.refund(t, r, 700)
		if err != nil {
			t.Fatal(name, err)
		}
		ids[name] = id
	}
	if n, err := f.svc.Send(ctx); err != nil || n != 3 {
		t.Fatalf("sent %d %v", n, err)
	}
	if s := f.refundState(t, ids["cooling"]); s != "APPROVED/BANK_TRANSFER/CREATED" {
		t.Fatalf("sent before the cool-off: %s", s)
	}

	f.now = f.now.Add(2 * time.Minute)
	if err := f.rails.ProcessPayouts(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := f.svc.Outcomes(ctx); err != nil || n != 3 {
		t.Fatalf("outcomes %d %v", n, err)
	}
	for name, want := range map[string]string{"paid": "PAID/BANK_TRANSFER/PAID", "failing": "PAID/VOUCHER/REDIRECTED",
		"returning": "PAID/BANK_TRANSFER/PAID"} {
		if s := f.refundState(t, ids[name]); s != want {
			t.Fatalf("%s: %s, want %s", name, s, want)
		}
	}

	// Monday: the returning transfer comes back and becomes a voucher too.
	f.now = f.now.Add(72 * time.Hour)
	if err := f.rails.ProcessPayouts(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := f.svc.Outcomes(ctx); err != nil || n != 1 {
		t.Fatalf("return %d %v", n, err)
	}
	if s := f.refundState(t, ids["returning"]); s != "PAID/VOUCHER/REDIRECTED" {
		t.Fatalf("returned: %s", s)
	}
	if a, _, _ := f.svc.Current(ctx, f.pool, payouts.OwnerRider, returning); a.State != payouts.AccountInvalid {
		t.Fatalf("the returning account: %+v", a)
	}
	// By now the last account has cooled off.
	if n, err := f.svc.Send(ctx); err != nil || n != 1 {
		t.Fatalf("sent after the cool-off %d %v", n, err)
	}

	for typ, want := range map[string]int{"RefundSent": 4, "RefundTransferSettled": 2, "RefundRedirected": 2} {
		if n := f.count(t, `SELECT count(*) FROM outbox WHERE ce_type = $1`, "rh.payments.v1."+typ); n != want {
			t.Errorf("%s: %d, want %d", typ, n, want)
		}
	}
	if n := f.count(t, `SELECT count(*) FROM outbox WHERE ce_type = 'rh.payments.v1.RefundRedirected'
		AND topic = 'payment.payout.lifecycle.v1'`); n != 2 {
		t.Errorf("redirects on the payout topic: %d", n)
	}
	// sent ×4, paid ×2, redirected ×2 (from clearing for the failure, from the bank for the return).
	if n := f.count(t, `SELECT count(*) FROM ledger_expectations WHERE external_ref LIKE 'refund:%'`); n != 8 {
		t.Fatalf("refund expectations: %d", n)
	}
	if n := f.count(t, `SELECT count(*) FROM ledger_expectations WHERE external_ref = $1 AND account = 'bank:operating'
		AND credit_minor = 720`, "refund:"+ids["paid"]+":paid"); n != 1 {
		t.Fatal("the paid refund's bank expectation with the fee")
	}
}
