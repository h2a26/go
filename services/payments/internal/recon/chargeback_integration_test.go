package recon_test

import (
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/services/payments/internal/app"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/rails"
	"github.com/h2a26/go/services/payments/internal/rails/sim"
	"github.com/h2a26/go/services/payments/internal/recon"
	"github.com/h2a26/go/services/payments/internal/store"
)

type fnClock func() time.Time

func (f fnClock) Now() time.Time { return f() }

// settled cuts the stand-in's batch and reconciles it, returning the batch's event.
func (f *fixture) settled(batches int) *paymentsv1.SettlementBatchReconciled {
	f.t.Helper()
	f.now = f.now.Add(time.Hour)
	if id, err := f.rails.Cut(f.ctx, "devpsp", f.now, rails.Day(f.now)); err != nil || id == "" {
		f.t.Fatalf("cut %q %v", id, err)
	}
	f.ledger.postExpected(f.t, f.pool, "")
	f.run()
	rows, err := f.pool.Query(f.ctx, `SELECT payload FROM outbox WHERE ce_type = $1 ORDER BY id`, "rh.payments.v1.SettlementBatchReconciled")
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	var all [][]byte
	for rows.Next() {
		var p []byte
		if err := rows.Scan(&p); err != nil {
			f.t.Fatal(err)
		}
		all = append(all, p)
	}
	if len(all) != batches {
		f.t.Fatalf("%d settlement events, want %d", len(all), batches)
	}
	var ev paymentsv1.SettlementBatchReconciled
	if err := proto.Unmarshal(all[len(all)-1], &ev); err != nil {
		f.t.Fatal(err)
	}
	return &ev
}

func (f *fixture) instructionsOf(source string) []store.Instruction {
	f.t.Helper()
	ins, err := store.Instructions(f.ctx, f.pool, "", source, 5)
	if err != nil {
		f.t.Fatal(err)
	}
	return ins
}

// TestChargebackSettles is slice E4b's money (PAY-BR-33): a dispute's debit and fee leave
// psp_clearing on one settlement line, a won case's reversal comes back on another, an
// accepted one is lost at once; every line matches an instruction.
func TestChargebackSettles(t *testing.T) {
	f := setup(t)
	svc := &app.Service{Store: store.Store{Pool: f.pool}, Clock: fnClock(func() time.Time { return f.now }),
		Params: domain.DefaultParams()}
	svc.Disputes = sim.Disputes{Store: f.rails, Name: "devpsp"}
	f.instruction(store.InsCapture, 2_000, "devpay_cb1", 2_000)
	f.instruction(store.InsCapture, 1_000, "devpay_cb2", 1_000)

	if _, _, err := f.rails.OpenDispute(f.ctx, "devpsp", "devpay_none", "FRAUD", "WIN", 0); err == nil {
		t.Fatal("a dispute of a payment the PSP never made")
	}
	if _, _, err := f.rails.OpenDispute(f.ctx, "devpsp", "devpay_cb1", "FRAUD", "WIN", 2_001); err == nil {
		t.Fatal("a dispute larger than the payment")
	}
	won, due, err := f.rails.OpenDispute(f.ctx, "devpsp", "devpay_cb1", "FRAUD", "WIN", 0)
	if err != nil || !due.After(f.now) {
		t.Fatal(err)
	}
	if _, _, err := f.rails.OpenDispute(f.ctx, "devpsp", "devpay_cb1", "FRAUD", "WIN", 0); err == nil {
		t.Fatal("a payment disputed twice")
	}
	if n, err := svc.ApplyDisputes(f.ctx); err != nil || n != 1 {
		t.Fatalf("apply %d %v", n, err)
	}
	if n, err := svc.ApplyDisputes(f.ctx); err != nil || n != 0 {
		t.Fatalf("applied again %d %v", n, err)
	}
	cbs, err := svc.ListChargebacks(f.ctx, domain.ChargebackOpen, 10)
	if err != nil || len(cbs) != 1 || cbs[0].CaseID != won || cbs[0].Amount != 2_000 || cbs[0].Fee != 1_500 {
		t.Fatalf("chargebacks %+v %v", cbs, err)
	}
	cb := cbs[0]
	ins := f.instructionsOf(cb.ID)
	if len(ins) != 1 || ins[0].Kind != store.InsChargeback || ins[0].State != store.InsAccepted || ins[0].ProviderRef != won ||
		ins[0].PartyType != "PLATFORM" {
		t.Fatalf("debit instruction %+v", ins)
	}

	// The batch: the payments, their fees, and the dispute's amount with its fee.
	ev := f.settled(1)
	if ev.GetPaymentsMinor() != 3_000 || ev.GetFeesMinor() != 45 || ev.GetChargebacksMinor() != 3_500 ||
		ev.GetUnexplainedMinor() != 0 || ev.GetNetMinor() != 3_000-45-3_500 {
		t.Fatalf("first batch %v", ev)
	}
	if ins := f.instructionsOf(cb.ID); ins[0].State != store.InsSettled {
		t.Fatalf("debit not settled: %+v", ins)
	}
	for _, b := range f.open() {
		if b.Kind == recon.UnknownLine || b.Kind == recon.AmountMismatch {
			t.Fatalf("break %+v", b)
		}
	}

	// Contested and won a day later: the amount comes back, the fee does not.
	if got, err := svc.SubmitChargeback(f.ctx, cb.ID); err != nil || got.State != domain.ChargebackSubmitted || got.AnsweredBy == "" {
		t.Fatalf("submit %+v %v", got, err)
	}
	if _, err := svc.AcceptChargeback(f.ctx, cb.ID); err == nil {
		t.Fatal("accepted after submitting")
	}
	f.now = f.now.Add(25 * time.Hour)
	if err := f.rails.DecideDisputes(f.ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := svc.ApplyDisputes(f.ctx); err != nil || n != 1 {
		t.Fatalf("apply won %d %v", n, err)
	}
	if got, _ := svc.GetChargeback(f.ctx, cb.ID); got.State != domain.ChargebackWon || got.ClosedAt.IsZero() {
		t.Fatalf("won %+v", got)
	}
	ins = f.instructionsOf(cb.ID)
	if len(ins) != 2 || ins[0].Kind != store.InsChargebackReversal || ins[0].LedgerRef != "cb:"+cb.ID+":won" {
		t.Fatalf("reversal %+v", ins)
	}
	ev = f.settled(2)
	if ev.GetChargebacksMinor() != -2_000 || ev.GetUnexplainedMinor() != 0 || ev.GetNetMinor() != 2_000 {
		t.Fatalf("second batch %v", ev)
	}

	// Accepted: lost at once, nothing comes back.
	lost, _, err := f.rails.OpenDispute(f.ctx, "devpsp", "devpay_cb2", "NOT_RECEIVED", "WIN", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApplyDisputes(f.ctx); err != nil {
		t.Fatal(err)
	}
	cbs, _ = svc.ListChargebacks(f.ctx, domain.ChargebackOpen, 10)
	if len(cbs) != 1 || cbs[0].CaseID != lost {
		t.Fatalf("open %+v", cbs)
	}
	if got, err := svc.AcceptChargeback(f.ctx, cbs[0].ID); err != nil || got.State != domain.ChargebackAccepted {
		t.Fatalf("accept %+v %v", got, err)
	}
	if n, err := svc.ApplyDisputes(f.ctx); err != nil || n != 1 {
		t.Fatalf("apply lost %d %v", n, err)
	}
	if got, _ := svc.GetChargeback(f.ctx, cbs[0].ID); got.State != domain.ChargebackLost {
		t.Fatalf("lost %+v", got)
	}
	var n int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM ledger_expectations WHERE external_ref = $1 AND account = 'dispute_clearing:devpsp'
		AND credit_minor = 1000`, "cb:"+cbs[0].ID+":lost").Scan(&n); err != nil || n != 1 {
		t.Fatalf("lost expectation %d %v", n, err)
	}
	if count := func(typ string) (c int) {
		_ = f.pool.QueryRow(f.ctx, `SELECT count(*) FROM outbox WHERE ce_type = $1`, typ).Scan(&c)
		return
	}; count("rh.payments.v1.ChargebackOpened") != 2 || count("rh.payments.v1.ChargebackClosed") != 2 {
		t.Fatal("chargeback events")
	}
}
