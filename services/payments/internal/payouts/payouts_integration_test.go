package payouts_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/metadata"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/payments/internal/payouts"
	"github.com/h2a26/go/services/payments/internal/rails"
	"github.com/h2a26/go/services/payments/internal/rails/sim"
	"github.com/h2a26/go/services/payments/internal/recon"
)

// ledger is a stand-in ledger: the closed days and each driver's balances.
type ledger struct {
	closed map[string]bool
	ps     []payouts.Payable
	behind bool // it has not posted the payouts' journals yet
}

func (l *ledger) Posted(_ context.Context, refs []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, r := range refs {
		out[r] = !l.behind
	}
	return out, nil
}

func (l *ledger) Payables(_ context.Context, day, after string) ([]payouts.Payable, string, error) {
	if !l.closed[day] {
		return nil, "", apperr.New(apperr.FailedPrecondition, payouts.ReasonDayNotClosed, day)
	}
	var out []payouts.Payable
	for _, p := range l.ps {
		if p.DriverID > after {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b payouts.Payable) int { return compare(a.DriverID, b.DriverID) })
	return out, "", nil
}

func compare(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// books is reconciliation's stand-in ledger, which has posted nothing.
type books struct{}

func (books) LookupJournals(context.Context, string, []string) (map[string]recon.JournalAmount, error) {
	return map[string]recon.JournalAmount{}, nil
}
func (books) ReportReconStatus(context.Context, []recon.Day) error { return nil }

func staffCtx(id, roles string) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-staff-id", id, "x-staff-roles", roles))
}

// driver adds a driver with a payout account in their name whose number ends in suffix
// (sim: 0002 fails, 0003 comes back), added at the fixture's time; "" adds none.
func (f *fixture) driver(t *testing.T, suffix string) string {
	t.Helper()
	id := uuid.NewString()
	if suffix == "" {
		return id
	}
	holder := fmt.Sprintf("DRIVER %d", rand.IntN(1e9))
	account := fmt.Sprintf("7%05d%s", rand.IntN(100_000), suffix)
	f.names[id] = holder
	f.payee(t, account, holder)
	if _, _, err := f.svc.SetBankAccount(as("driver", id, true), "MBB", account); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *fixture) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestPayoutCycle is PAY-BR-28..30 end to end against the simulated rail: the batch of a
// closed day, each skip reason, netting, a hold that comes after the batch, a payment, a
// failure and a return, and the bank lines they cause matched without being posted.
func TestPayoutCycle(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	l := &ledger{closed: map[string]bool{}}
	f.svc.Ledger = l
	f.now = time.Date(2026, 12, 18, 10, 0, 0, 0, rails.MYT) // a Friday; the batch is of Thursday the 17th

	// Accounts added two days ago have cooled off.
	f.now = f.now.Add(-48 * time.Hour)
	paid, failing, returning, held, below, netted, later := f.driver(t, "0001"), f.driver(t, "0002"), f.driver(t, "0003"),
		f.driver(t, "0001"), f.driver(t, "0001"), f.driver(t, "0001"), f.driver(t, "0001")
	f.now = f.now.Add(48 * time.Hour)
	cooling, none := f.driver(t, "0001"), f.driver(t, "")

	l.ps = []payouts.Payable{
		{DriverID: paid, ClosingPayable: 9000, CurrentPayable: 9500, ClosingReceivable: 500, CurrentReceivable: 700},
		{DriverID: failing, ClosingPayable: 5000, CurrentPayable: 5000},
		{DriverID: returning, ClosingPayable: 3000, CurrentPayable: 3000},
		{DriverID: held, ClosingPayable: 4000, CurrentPayable: 4000},
		{DriverID: below, ClosingPayable: 800, CurrentPayable: 800},
		{DriverID: netted, ClosingPayable: 600, CurrentPayable: 600, ClosingReceivable: 900, CurrentReceivable: 900},
		// A reversal since the close: only what is still owed is paid.
		{DriverID: later, ClosingPayable: 5000, CurrentPayable: 2000},
		{DriverID: cooling, ClosingPayable: 2000, CurrentPayable: 2000},
		{DriverID: none, ClosingPayable: 4000, CurrentPayable: 4000, ClosingReceivable: 1000, CurrentReceivable: 1000},
		// Nothing owed: no payout at all.
		{DriverID: uuid.NewString(), ClosingPayable: 100, CurrentPayable: -50},
	}
	finance, finance2, lead := staffCtx("fin-1", "finance"), staffCtx("fin-2", "finance"), staffCtx("lead-1", "safety_lead")
	hold, err := f.svc.PlaceHold(lead, held, "FRAUD_REVIEW", "card fraud ring under review")
	if err != nil || hold.Source != payouts.HoldSafety || hold.State != payouts.HoldOpen {
		t.Fatalf("hold: %+v %v", hold, err)
	}

	// Not before the ledger has closed the day, then once.
	if day, err := f.svc.Batch(ctx); err != nil || day != "" {
		t.Fatalf("batch of an open day: %q %v", day, err)
	}
	l.closed["2026-12-17"] = true
	if day, err := f.svc.Batch(ctx); err != nil || day != "2026-12-17" {
		t.Fatalf("batch: %q %v", day, err)
	}
	if day, err := f.svc.Batch(ctx); err != nil || day != "" {
		t.Fatalf("a second batch: %q %v", day, err)
	}
	ps, batch, err := f.svc.ListPayouts(finance, "2026-12-17", "", 100)
	if err != nil || batch == nil || batch.Drivers != 9 || batch.Skipped != 4 || batch.Created != 4 ||
		batch.Amount != 8500+5000+3000+2000 || batch.Netting != 500+600+1000 {
		t.Fatalf("batch %+v %v", batch, err)
	}
	by := map[string]payouts.Payout{}
	for _, p := range ps {
		by[p.DriverID] = p
	}
	for drv, want := range map[string]string{paid: "CREATED/", failing: "CREATED/", returning: "CREATED/", later: "CREATED/",
		held: "SKIPPED/HOLD", below: "SKIPPED/BELOW_MINIMUM", netted: "NETTED/", cooling: "SKIPPED/COOL_OFF",
		none: "SKIPPED/NO_ACCOUNT"} {
		if got := by[drv].State + "/" + by[drv].SkipReason; got != want {
			t.Errorf("%s: %s, want %s", drv, got, want)
		}
	}
	if p := by[paid]; p.Available != 9000 || p.Netting != 500 || p.Amount != 8500 {
		t.Fatalf("paid: %+v", p)
	}
	if p := by[none]; p.Netting != 1000 || p.Amount != 0 {
		t.Fatalf("no account, debt still netted: %+v", p)
	}
	// Reserved: the four to send, the netted one and the debt of the one without an account;
	// a skip with nothing to net is not.
	if n := f.count(t, `SELECT count(*) FROM outbox WHERE ce_type = 'rh.payments.v1.PayoutRequested'`); n != 6 {
		t.Fatalf("PayoutRequested: %d", n)
	}

	// A hold after the batch stops a payout not yet sent; the money goes back to the driver.
	if _, err := f.svc.PlaceHold(finance, later, "DOCUMENT_CHECK", "licence expiry being checked"); err != nil {
		t.Fatal(err)
	}
	if n, err := f.svc.Send(ctx); err != nil || n != 3 {
		t.Fatalf("sent %d %v", n, err)
	}
	if p := payout(t, f, later); p.State != payouts.PayoutCancelled || p.FailureReason != payouts.ReasonHeld {
		t.Fatalf("held after the batch: %+v", p)
	}

	// The rail pays within a minute: one paid, one fails, one paid that comes back.
	f.now = f.now.Add(2 * time.Minute)
	if err := f.rails.ProcessPayouts(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := f.svc.Outcomes(ctx); err != nil || n != 3 {
		t.Fatalf("outcomes %d %v", n, err)
	}
	if n, err := f.svc.Outcomes(ctx); err != nil || n != 0 {
		t.Fatalf("read again: %d %v", n, err)
	}
	if p := payout(t, f, paid); p.State != payouts.PayoutPaid || p.Fee != 20 || p.ValueDate != "2026-12-18" {
		t.Fatalf("paid: %+v", p)
	}
	if p := payout(t, f, failing); p.State != payouts.PayoutFailed || p.FailureReason != "ACCOUNT_CLOSED" {
		t.Fatalf("failed: %+v", p)
	}
	if a, _, _ := f.svc.Current(ctx, f.pool, payouts.OwnerDriver, failing); a.State != payouts.AccountInvalid {
		t.Fatalf("the failed account: %+v", a)
	}
	// The bank lines of the transfers are matched, not posted and not unexplained.
	engine := &recon.Engine{Pool: f.pool, Ledger: books{}, Now: func() time.Time { return f.now },
		Banks: []rails.BankStatements{sim.Bank{Store: f.rails}}}
	if _, err := engine.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT count(*) FROM bank_lines WHERE instruction_id IS NOT NULL`); n != 4 {
		t.Fatalf("matched bank lines: %d", n)
	}
	if n := f.count(t, `SELECT count(*) FROM recon_breaks WHERE kind = 'UNEXPLAINED_BANK_LINE'`); n != 0 {
		t.Fatalf("payout lines unexplained: %d", n)
	}
	if n := f.count(t, `SELECT count(*) FROM outbox WHERE ce_type = 'rh.payments.v1.BankLineReconciled'`); n != 0 {
		t.Fatalf("payout lines posted: %d", n)
	}

	// Monday: the returning account's money comes back.
	f.now = f.now.Add(72 * time.Hour)
	if err := f.rails.ProcessPayouts(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := f.svc.Outcomes(ctx); err != nil || n != 1 {
		t.Fatalf("return %d %v", n, err)
	}
	if p := payout(t, f, returning); p.State != payouts.PayoutReturned {
		t.Fatalf("returned: %+v", p)
	}
	if _, err := engine.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT count(*) FROM payment_instructions WHERE return_bank_ref IS NOT NULL`); n != 1 {
		t.Fatalf("matched returns: %d", n)
	}
	for typ, want := range map[string]int{"PayoutSettled": 2, "PayoutFailed": 2, "PayoutReturned": 1} {
		if n := f.count(t, `SELECT count(*) FROM outbox WHERE ce_type = $1`, "rh.payments.v1."+typ); n != want {
			t.Errorf("%s: %d, want %d", typ, n, want)
		}
	}
	// What reconciliation expects the ledger to post.
	if n := f.count(t, `SELECT count(*) FROM ledger_expectations WHERE external_ref LIKE 'payout:%'`); n != 6+2+2+1 {
		t.Fatalf("payout expectations: %d", n)
	}
	if n := f.count(t, `SELECT count(*) FROM ledger_expectations WHERE external_ref = $1 AND account = 'bank:operating'
		AND credit_minor = 8520`, "payout:"+by[paid].ID+":paid"); n != 1 {
		t.Fatal("the paid journal's bank credit is the amount and the fee")
	}

	// The driver sees their own payouts; staff see the day.
	mine, _, err := f.svc.ListPayouts(ctx, "", paid, 10)
	if err != nil || len(mine) != 1 || mine[0].Last4 == "" {
		t.Fatalf("driver's payouts: %+v %v", mine, err)
	}

	// Releasing takes two Finance users.
	if _, err := f.svc.ApproveHoldRelease(finance, hold.ID); apperr.ReasonOf(err) != payouts.ReasonReleaseNotRequested {
		t.Fatalf("approve before a request: %v", err)
	}
	if h, err := f.svc.RequestHoldRelease(finance, hold.ID, "review closed, no fraud found"); err != nil || h.State != payouts.HoldReleaseRequested {
		t.Fatalf("request: %+v %v", h, err)
	}
	if _, err := f.svc.ApproveHoldRelease(finance, hold.ID); apperr.ReasonOf(err) != payouts.ReasonSameStaff {
		t.Fatalf("one person released a hold: %v", err)
	}
	if h, err := f.svc.ApproveHoldRelease(finance2, hold.ID); err != nil || h.State != payouts.HoldReleased || h.ReleasedBy != "fin-2" {
		t.Fatalf("release: %+v %v", h, err)
	}
	if _, err := f.svc.RequestHoldRelease(finance, hold.ID, "again"); apperr.ReasonOf(err) != payouts.ReasonHoldReleased {
		t.Fatalf("a released hold: %v", err)
	}
	if _, err := f.svc.ApproveHoldRelease(finance2, uuid.NewString()); apperr.ReasonOf(err) != payouts.ReasonHoldNotFound {
		t.Fatalf("no hold: %v", err)
	}
}

// TestABatchWaitsForTheLastPayout: two days' batches made close together, as after an
// outage, with the ledger still behind. Its balances show the first day's money again, so
// the second batch must leave that driver out; the day after that pays what is left.
func TestABatchWaitsForTheLastPayout(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	l := &ledger{closed: map[string]bool{"2026-12-17": true, "2026-12-18": true, "2026-12-19": true}}
	f.svc.Ledger = l
	f.now = time.Date(2026, 12, 16, 10, 0, 0, 0, rails.MYT)
	paid, fresh := f.driver(t, "0001"), f.driver(t, "0001")
	l.ps = []payouts.Payable{{DriverID: paid, ClosingPayable: 9000, CurrentPayable: 9000, ClosingReceivable: 100, CurrentReceivable: 100}}
	batch := func(now time.Time, want string) {
		t.Helper()
		f.now = now
		if day, err := f.svc.Batch(ctx); err != nil || day != want {
			t.Fatalf("batch: %q %v, want %s", day, err, want)
		}
	}
	batch(time.Date(2026, 12, 18, 10, 0, 0, 0, rails.MYT), "2026-12-17")
	l.behind = true
	l.ps = append(l.ps, payouts.Payable{DriverID: fresh, ClosingPayable: 3000, CurrentPayable: 3000})
	batch(time.Date(2026, 12, 19, 10, 0, 0, 0, rails.MYT), "2026-12-18")
	states := func(driver string) (out []string) {
		ps, _, err := f.svc.ListPayouts(ctx, "", driver, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range ps {
			out = append(out, fmt.Sprintf("%s %s%s %d-%d", p.Day, p.State, p.SkipReason, p.Amount, p.Netting))
		}
		return out
	}
	if got := states(paid); !slices.Equal(got, []string{"2026-12-18 SKIPPEDLEDGER_PENDING 0-0", "2026-12-17 CREATED 8900-100"}) {
		t.Fatalf("the driver whose payout is not posted: %v", got)
	}
	if got := states(fresh); !slices.Equal(got, []string{"2026-12-18 CREATED 3000-0"}) {
		t.Fatalf("another driver: %v", got)
	}
	l.behind = false
	l.ps = []payouts.Payable{{DriverID: paid, ClosingPayable: 1500, CurrentPayable: 1500}}
	batch(time.Date(2026, 12, 20, 10, 0, 0, 0, rails.MYT), "2026-12-19")
	if got := states(paid); got[0] != "2026-12-19 CREATED 1500-0" {
		t.Fatalf("once it is posted: %v", got)
	}
}

// TestRiskHolds is the pay-risk consumer: a HOLD_PAYOUT flag holds once, and clearing it
// leaves one Finance approval to release.
func TestRiskHolds(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	drv, flag := uuid.NewString(), uuid.NewString()
	for range 2 {
		if err := f.svc.ApplyRiskFlag(ctx, payouts.RiskFlag{FlagID: flag, DriverID: drv, Reason: "PAYOUT_VELOCITY"}); err != nil {
			t.Fatal(err)
		}
	}
	hs, err := f.svc.ListHolds(ctx, drv, "", 10)
	if err != nil || len(hs) != 1 || hs[0].Source != payouts.HoldRisk || hs[0].ExternalRef != flag || hs[0].State != payouts.HoldOpen {
		t.Fatalf("risk holds: %+v %v", hs, err)
	}
	if err := f.svc.ApplyRiskFlag(ctx, payouts.RiskFlag{FlagID: flag, DriverID: drv, Cleared: true}); err != nil {
		t.Fatal(err)
	}
	h, err := f.svc.ApproveHoldRelease(staffCtx("fin-1", "finance"), hs[0].ID)
	if err != nil || h.State != payouts.HoldReleased || h.ReleaseRequestedBy != payouts.TrustSafety {
		t.Fatalf("release after the flag cleared: %+v %v", h, err)
	}
	if hs, _ := f.svc.ListHolds(ctx, drv, "", 10); len(hs) != 0 {
		t.Fatalf("still held: %+v", hs)
	}
}

func payout(t *testing.T, f *fixture, driver string) payouts.Payout {
	t.Helper()
	ps, _, err := f.svc.ListPayouts(context.Background(), "", driver, 1)
	if err != nil || len(ps) != 1 {
		t.Fatalf("payout of %s: %v %v", driver, ps, err)
	}
	return ps[0]
}
