package recon_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/pgdb/pgtest"
	"github.com/h2a26/go/services/payments/internal/psp"
	"github.com/h2a26/go/services/payments/internal/rails"
	"github.com/h2a26/go/services/payments/internal/rails/sim"
	"github.com/h2a26/go/services/payments/internal/recon"
	"github.com/h2a26/go/services/payments/internal/store"
	"github.com/h2a26/go/services/payments/migrations"
)

var myt = time.FixedZone("MYT", 8*60*60)

// ledger is a stand-in ledger: the journals it "posted", and the last status report.
type ledger struct {
	posted map[string]map[string]recon.JournalAmount // ref → account → amounts
	days   []recon.Day
}

func (l *ledger) LookupJournals(_ context.Context, account string, refs []string) (map[string]recon.JournalAmount, error) {
	out := map[string]recon.JournalAmount{}
	for _, r := range refs {
		if byAcct, ok := l.posted[r]; ok {
			if account == "" {
				out[r] = recon.JournalAmount{Debit: 1, Credit: 1}
				continue
			}
			out[r] = byAcct[account]
		}
	}
	return out, nil
}

func (l *ledger) ReportReconStatus(_ context.Context, days []recon.Day) error {
	l.days = days
	return nil
}

// postExpected makes the stand-in ledger post everything payments expects except skip.
func (l *ledger) postExpected(t *testing.T, pool *pgxpool.Pool, skip string) {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT external_ref, account, debit_minor, credit_minor FROM ledger_expectations`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var ref, acct string
		var d, c int64
		if err := rows.Scan(&ref, &acct, &d, &c); err != nil {
			t.Fatal(err)
		}
		if ref != skip {
			l.posted[ref] = map[string]recon.JournalAmount{acct: {Debit: d, Credit: c}}
		}
	}
}

type fixture struct {
	t      *testing.T
	ctx    context.Context
	pool   *pgxpool.Pool
	now    time.Time
	rails  *sim.Store
	ledger *ledger
	engine *recon.Engine
}

func setup(t *testing.T) *fixture {
	f := &fixture{t: t, ctx: context.Background(), now: time.Date(2026, 12, 14, 10, 0, 0, 0, myt), // a Monday
		ledger: &ledger{posted: map[string]map[string]recon.JournalAmount{}}}
	f.pool = pgtest.ServicePool(t, migrations.FS)
	if err := sim.Migrate(f.ctx, f.pool); err != nil {
		t.Fatal(err)
	}
	clock := func() time.Time { return f.now }
	f.rails = &sim.Store{Pool: f.pool, Now: clock}
	f.engine = &recon.Engine{Pool: f.pool, Ledger: f.ledger, Now: clock,
		Settlements: []rails.Settlements{sim.Settlements{Store: f.rails, Name: "devpsp"}},
		Banks:       []rails.BankStatements{sim.Bank{Store: f.rails}}}
	return f
}

// instruction records an instruction as the charge and refund code does; ref "" leaves it
// SUBMITTED, and simAmount > 0 has the stand-in PSP record the movement at that amount.
func (f *fixture) instruction(kind string, amount int64, ref string, simAmount int64) store.Instruction {
	f.t.Helper()
	id := uuid.NewString()
	in := store.Instruction{Kind: kind, Direction: store.DirIn, Rail: "devpsp", PartyType: "RIDER", PartyID: uuid.NewString(),
		Amount: amount, Key: "key:" + id, SourceType: "CHARGE", SourceID: id, LedgerRef: "charge:" + id + ":capture"}
	opKind := rails.Payment
	if kind == store.InsRefund {
		in.Direction, in.SourceType, in.LedgerRef, opKind = store.DirOut, "REFUND", "refund:"+id, rails.Refund
	}
	if err := store.SubmitInstruction(f.ctx, f.pool, in, f.now); err != nil {
		f.t.Fatal(err)
	}
	if ref != "" {
		if err := store.FinishInstruction(f.ctx, f.pool, in.Key, psp.Result{OK: true, Ref: ref}, f.now); err != nil {
			f.t.Fatal(err)
		}
	}
	if simAmount > 0 {
		if err := f.rails.RecordOp(f.ctx, "devpsp", ref, opKind, simAmount, f.now); err != nil {
			f.t.Fatal(err)
		}
	}
	return in
}

func (f *fixture) run() recon.Summary {
	f.t.Helper()
	sum, err := f.engine.Run(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	return sum
}

func (f *fixture) open() map[string]recon.Break {
	f.t.Helper()
	bs, err := f.engine.Breaks(f.ctx, "OPEN", 100)
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[string]recon.Break{}
	for _, b := range bs {
		out[b.Kind] = b
	}
	return out
}

func (f *fixture) state(in store.Instruction) string {
	f.t.Helper()
	ins, err := store.Instructions(f.ctx, f.pool, "", in.SourceID, 5)
	if err != nil || len(ins) != 1 {
		f.t.Fatalf("instruction of %s: %v %v", in.SourceID, ins, err)
	}
	return ins[0].State
}

func wantReason(t *testing.T, err error, reason string) {
	t.Helper()
	if apperr.ReasonOf(err) != reason {
		t.Fatalf("got %v, want %s", err, reason)
	}
}

// TestThreeWayReconciliation follows payments through the stand-in PSP's batch and the
// stand-in bank (TSD §5.13): matches settle, differences and strangers go to suspense as
// breaks, late things open breaks that clear themselves, and Finance resolves the rest.
func TestThreeWayReconciliation(t *testing.T) {
	f := setup(t)
	paid := f.instruction(store.InsCapture, 2000, "devpay_a", 2000)
	refund := f.instruction(store.InsRefund, 500, "devref_b", 500)
	short := f.instruction(store.InsMIT, 1500, "devpay_c", 1600) // the PSP settles RM 16 for our RM 15
	unsettled := f.instruction(store.InsCapture, 1000, "devpay_d", 0)
	stuck := f.instruction(store.InsMIT, 800, "", 0)
	if err := f.rails.RecordOp(f.ctx, "devpsp", "devpay_x", rails.Payment, 700, f.now); err != nil { // nobody's
		t.Fatal(err)
	}
	batch, err := f.rails.Cut(f.ctx, "devpsp", f.now.Add(time.Second), "2026-12-14")
	if err != nil {
		t.Fatal(err)
	}
	stray, err := f.rails.Credit(f.ctx, sim.Operating, 1234, "unknown payer")
	if err != nil {
		t.Fatal(err)
	}

	sum := f.run()
	if sum.Batches != 1 || sum.BankLines != 2 {
		t.Fatalf("first run %+v", sum)
	}
	for in, want := range map[*store.Instruction]string{&paid: "SETTLED", &refund: "SETTLED", &short: "SETTLED",
		&unsettled: "ACCEPTED", &stuck: "SUBMITTED"} {
		if got := f.state(*in); got != want {
			t.Errorf("%s %d: %s, want %s", in.Kind, in.Amount, got, want)
		}
	}
	// Fees at 1.5%: 30 on RM 20, 24 on RM 16, 11 on RM 7. Net 1970 - 500 + 1576 + 689.
	bs, err := f.engine.Batches(f.ctx, 10)
	if err != nil || len(bs) != 1 {
		t.Fatalf("batches %v %v", bs, err)
	}
	b := bs[0]
	if b.BatchID != batch || b.Net != 3735 || b.Fee != 65 || b.Unexplained != 800 || b.Lines != 4 || b.Matched != 3 ||
		b.BankRef == "" {
		t.Fatalf("batch %+v", b)
	}
	var payload []byte
	if err := f.pool.QueryRow(f.ctx, `SELECT payload FROM outbox WHERE ce_type = $1`,
		"rh.payments.v1.SettlementBatchReconciled").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var ev paymentsv1.SettlementBatchReconciled
	if err := proto.Unmarshal(payload, &ev); err != nil || ev.GetPaymentsMinor() != 3500 || ev.GetRefundsMinor() != 500 ||
		ev.GetFeesMinor() != 65 || ev.GetUnexplainedMinor() != 800 || ev.GetNetMinor() != 3735 {
		t.Fatalf("event %v %v", &ev, err)
	}
	open := f.open()
	if len(open) != 3 || open[recon.UnknownLine].Amount != 700 || open[recon.AmountMismatch].Amount != 100 ||
		open[recon.UnexplainedBank].Amount != 1234 || open[recon.UnexplainedBank].Subject != "operating:"+stray {
		t.Fatalf("open after the first run: %+v", open)
	}
	counts, err := f.engine.Counts(f.ctx, f.now)
	if err != nil || len(counts) != 3 || counts[0].Age != "0-1d" {
		t.Fatalf("counts %+v %v", counts, err)
	}
	if again := f.run(); again.Batches != 0 || again.BankLines != 0 || again.Opened != 0 {
		t.Fatalf("a second run imported again: %+v", again)
	}

	// Two hours on: the ledger has posted everything but the unsettled capture.
	f.ledger.postExpected(t, f.pool, unsettled.LedgerRef)
	f.now = f.now.Add(2 * time.Hour)
	sum = f.run()
	open = f.open()
	if open[recon.NotInLedger].Subject != unsettled.LedgerRef || open[recon.NotAccepted].Subject == "" || sum.Confirmed != 6 {
		t.Fatalf("after two hours %+v: %+v", sum, open)
	}
	f.ledger.postExpected(t, f.pool, "")
	if err := store.FinishInstruction(f.ctx, f.pool, stuck.Key, psp.Result{Code: "CARD_DECLINED"}, f.now); err != nil {
		t.Fatal(err)
	}
	if sum = f.run(); sum.Cleared != 2 {
		t.Fatalf("clearing: %+v %+v", sum, f.open())
	}

	// Four business days on (Friday), the unsettled capture is past PAY-P-18.
	f.now = time.Date(2026, 12, 18, 10, 0, 0, 0, myt)
	f.run()
	open = f.open()
	if open[recon.NotSettled].Subject == "" || len(f.ledger.days) == 0 {
		t.Fatalf("on Friday: %+v %v", open, f.ledger.days)
	}
	counts, err = f.engine.Counts(f.ctx, f.now)
	if err != nil || !slices.ContainsFunc(counts, func(c recon.Count) bool { return c.Kind == recon.UnknownLine && c.Age == "3d+" }) {
		t.Fatalf("counts on Friday %+v %v", counts, err)
	}

	// Finance resolves. Money in suspense needs the journal that moves it.
	ub := open[recon.UnexplainedBank]
	_, err = f.engine.Resolve(f.ctx, ub.ID, recon.NoAction, "", "We know who sent it", "fin1")
	wantReason(t, err, recon.ReasonAdjustmentRequired)
	_, err = f.engine.Resolve(f.ctx, ub.ID, recon.Adjusted, "adj:nope", "Moved to the driver's debt", "fin1")
	wantReason(t, err, recon.ReasonJournalNotFound)
	f.ledger.posted["adj:1"] = map[string]recon.JournalAmount{}
	got, err := f.engine.Resolve(f.ctx, ub.ID, recon.Adjusted, "adj:1", "Moved to the driver's debt", "fin1")
	if err != nil || got.State != "RESOLVED" || got.JournalRef != "adj:1" || got.ResolvedBy != "fin1" {
		t.Fatalf("%+v %v", got, err)
	}
	_, err = f.engine.Resolve(f.ctx, ub.ID, recon.Adjusted, "adj:1", "Moved to the driver's debt", "fin2")
	wantReason(t, err, recon.ReasonBreakResolved)
	_, err = f.engine.Resolve(f.ctx, open[recon.NotSettled].ID, recon.NoAction, "", "short", "fin1")
	if apperr.KindOf(err) != apperr.Invalid {
		t.Fatalf("a short note: %v", err)
	}
	if _, err := f.engine.Resolve(f.ctx, open[recon.NotSettled].ID, recon.NoAction, "", "The PSP confirmed it was voided",
		"fin1"); err != nil {
		t.Fatal(err)
	}
	_, err = f.engine.Resolve(f.ctx, uuid.NewString(), recon.NoAction, "", "No such break here", "fin1")
	wantReason(t, err, recon.ReasonBreakNotFound)
	f.run()
	var left int
	for _, d := range f.ledger.days {
		left += d.Count
	}
	if left != 2 { // the unknown line and the amount mismatch
		t.Fatalf("reported %v", f.ledger.days)
	}
}
