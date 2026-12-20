package app_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/pgdb/pgtest"
	"github.com/h2a26/go/services/payments/internal/app"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/psp/devpsp"
	"github.com/h2a26/go/services/payments/internal/store"
	"github.com/h2a26/go/services/payments/migrations"
)

// noWorkflows records starts; the tests run the activities themselves.
type noWorkflows struct{ collects []app.CollectInput }

func (*noWorkflows) Authorise(context.Context, string) error { return nil }
func (w *noWorkflows) Collect(_ context.Context, in app.CollectInput) error {
	w.collects = append(w.collects, in)
	return nil
}

type ledger struct{ payable, receivable int64 }

func (l *ledger) Position(context.Context, string) (int64, int64, error) {
	return l.payable, l.receivable, nil
}

type env struct {
	svc  *app.Service
	pool *pgxpool.Pool
	page *httptest.Server
	wf   *noWorkflows
	led  *ledger
	clk  *clock.Fake
}

func setup(t *testing.T) *env {
	pool := pgtest.Pool(t, migrations.FS)
	e := &env{pool: pool, wf: &noWorkflows{}, led: &ledger{}, clk: clock.NewFake(time.Now().UTC())}
	psp := devpsp.New("")
	e.page = httptest.NewServer(psp.Handler())
	t.Cleanup(e.page.Close)
	e.svc = &app.Service{Store: store.Store{Pool: pool}, PSP: psp, Workflows: e.wf, Ledger: e.led, Clock: e.clk,
		Params: domain.DefaultParams()}
	e.svc.Params.Ref = "payments@/v5"
	return e
}

// addCard runs the hosted setup: open a session, post the card on the PSP's page, confirm.
func (e *env) addCard(t *testing.T, owner, number string) string {
	t.Helper()
	ctx := context.Background()
	sess, err := e.svc.CreateSetup(ctx, owner, "RIDER", "CARD", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ConfirmMethod(ctx, sess.ID, owner); apperr.ReasonOf(err) != domain.ReasonSetupNotDone {
		t.Fatalf("confirmed before the card was entered: %v", err)
	}
	path := sess.PSPSession[strings.Index(sess.PSPSession, "/setup/"):]
	res, err := http.PostForm(e.page.URL+path, url.Values{"number": {number}, "expiry": {"12/30"}, "cvc": {"123"}})
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("card page: %v %v", err, res.Status)
	}
	_ = res.Body.Close()
	if _, err := e.svc.ConfirmMethod(ctx, sess.ID, uuid.NewString()); apperr.KindOf(err) != apperr.NotFound {
		t.Fatalf("another owner confirmed the session: %v", err)
	}
	m, err := e.svc.ConfirmMethod(ctx, sess.ID, owner)
	if err != nil || m.Last4 != number[len(number)-4:] || m.Token == "" {
		t.Fatalf("confirm: %v %+v", err, m)
	}
	return m.ID
}

// versioned counts rows of table recorded under the test's parameter version (ADR-0018).
func versioned(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table+" WHERE params_version = 'payments@/v5'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func count(t *testing.T, pool *pgxpool.Pool, typ string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM outbox WHERE ce_type = $1", typ).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// collect runs a collection's attempts the way CollectWorkflow does, without the waits.
func (e *env) collect(t *testing.T, in app.CollectInput) {
	t.Helper()
	ctx := context.Background()
	for attempt := range in.Schedule {
		res, err := e.svc.Collect(ctx, in, attempt)
		if err != nil {
			t.Fatal(err)
		}
		if res.Done {
			return
		}
	}
	if err := e.svc.MarkUnpaid(ctx, in); err != nil {
		t.Fatal(err)
	}
}

func TestCardTripIsHeldThenCaptured(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	rider, trip := uuid.NewString(), uuid.NewString()
	card := e.addCard(t, rider, "4111 1111 1111 1111")
	if err := e.svc.TripRequested(ctx, trip, rider, card, 1800, nil); err != nil {
		t.Fatal(err)
	}
	if res, _ := e.svc.Collect(ctx, app.CollectInput{TripID: trip, Kind: app.CollectTrip, Amount: 1860}, 0); !res.Pending {
		t.Fatal("collected before the authorisation finished")
	}
	if err := e.svc.Authorise(ctx, trip); err != nil {
		t.Fatal(err)
	}
	if versioned(t, e.pool, "charges") != 1 {
		t.Fatal("the hold did not record its parameter version")
	}
	if err := e.svc.FareFinalized(ctx, trip, rider, card, 1860); err != nil || len(e.wf.collects) != 1 ||
		e.wf.collects[0].ParamsVersion != "payments@/v5" {
		t.Fatalf("no collection started, or without its schedule's version: %v", err)
	}
	e.collect(t, e.wf.collects[0])
	e.collect(t, e.wf.collects[0]) // a replayed workflow changes nothing
	status, cs, err := e.svc.TripPayment(ctx, trip)
	if err != nil || status != "PAID" || len(cs) != 1 || cs[0].Authorised != 2160 || cs[0].Captured != 1860 {
		t.Fatalf("%s %+v %v", status, cs, err)
	}
	if count(t, e.pool, "rh.payments.v1.ChargeAuthorized") != 1 || count(t, e.pool, "rh.payments.v1.ChargeCaptured") != 1 {
		t.Fatal("events")
	}
	// The capture is one instruction (PAY-BR-24); the hold moved no money and is none.
	ins, err := store.Instructions(ctx, e.pool, "", cs[0].ID, 5)
	if err != nil || len(ins) != 1 || ins[0].Kind != store.InsCapture || ins[0].State != store.InsAccepted ||
		ins[0].Amount != 1860 || ins[0].ProviderRef == "" || ins[0].LedgerRef != "charge:"+cs[0].ID+":capture" {
		t.Fatalf("instructions %+v %v", ins, err)
	}
}

// PAY-FR-04 and PAY-BR-05: a capture that keeps failing leaves the rider owing and
// blocked; paying with another card settles the trip and lifts the block.
func TestFailedCaptureBlocksUntilPaid(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	rider, trip := uuid.NewString(), uuid.NewString()
	broke := e.addCard(t, rider, "4000 0000 0000 9995")
	if err := e.svc.TripRequested(ctx, trip, rider, broke, 1800, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Authorise(ctx, trip); err != nil {
		t.Fatal(err)
	}
	e.collect(t, app.CollectInput{TripID: trip, Kind: app.CollectTrip, Amount: 1860, Schedule: make([]time.Duration, 3)})
	status, _, _ := e.svc.TripPayment(ctx, trip)
	items, blocked, owed, err := e.svc.Outstanding(ctx, rider)
	if err != nil || status != "UNPAID" || !blocked || owed != 1860 || len(items) != 1 || items[0].Kind != domain.KindFailedCharge {
		t.Fatalf("%s %v %d %+v %v", status, blocked, owed, items, err)
	}

	pay := &paymentsv1.PayOutstandingRequest{RequestId: uuid.NewString(), RiderId: rider, MethodId: broke}
	started := len(e.wf.collects)
	declined, err := e.svc.PayOutstanding(ctx, pay)
	if err != nil || declined.State != "DECLINED" {
		t.Fatalf("broke card paid: %v %v", declined, err)
	}
	// The app tells the rider they were not charged, so nothing may try that card again by
	// itself: no collection starts, and asking again returns the same answer.
	if again, err := e.svc.PayOutstanding(ctx, pay); err != nil || again.ChargeId != declined.ChargeId || again.State != "DECLINED" {
		t.Fatalf("declined payment repeated: %v %v", again, err)
	}
	if tries, err := store.Instructions(ctx, e.pool, "", declined.ChargeId, 5); err != nil || len(tries) != 1 || len(e.wf.collects) != started {
		t.Fatalf("a declined balance payment is retried: %d tries, %d collections started, %v", len(tries), len(e.wf.collects)-started, err)
	}
	good := e.addCard(t, rider, "5555 5555 5555 4444")
	pay = &paymentsv1.PayOutstandingRequest{RequestId: uuid.NewString(), RiderId: rider, MethodId: good}
	r, err := e.svc.PayOutstanding(ctx, pay)
	if err != nil || r.State != "CAPTURED" || r.PaidMinor != 1860 {
		t.Fatalf("pay: %v %v", r, err)
	}
	if again, err := e.svc.PayOutstanding(ctx, pay); err != nil || again.ChargeId != r.ChargeId {
		t.Fatalf("retry: %v %v", again, err)
	}
	if _, err := e.svc.PayOutstanding(ctx, &paymentsv1.PayOutstandingRequest{RequestId: uuid.NewString(), RiderId: rider,
		MethodId: good}); apperr.ReasonOf(err) != domain.ReasonNothingDue {
		t.Fatalf("paid twice: %v", err)
	}
	if _, blocked, _, _ := e.svc.Outstanding(ctx, rider); blocked {
		t.Fatal("still blocked")
	}
	if status, _, _ := e.svc.TripPayment(ctx, trip); status != "SETTLED" {
		t.Fatal(status)
	}
	// Every attempt is an instruction: the declines FAILED, the good card ACCEPTED.
	failed, err := store.Instructions(ctx, e.pool, store.InsFailed, "", 50)
	if err != nil || len(failed) < 2 {
		t.Fatalf("failed instructions %d %v", len(failed), err)
	}
	ok, err := store.Instructions(ctx, e.pool, "", r.ChargeId, 5)
	if err != nil || len(ok) != 1 || ok[0].Kind != store.InsMIT || ok[0].State != store.InsAccepted || ok[0].Amount != 1860 {
		t.Fatalf("settlement instruction %+v %v", ok, err)
	}
	// Blocked once, unblocked once.
	if n := count(t, e.pool, "rh.payments.v1.RiderOutstandingChanged"); n != 2 {
		t.Fatalf("%d RiderOutstandingChanged", n)
	}
}

func TestCancellationFeeComesFromTheHold(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	rider, trip := uuid.NewString(), uuid.NewString()
	card := e.addCard(t, rider, "4111111111111111")
	_ = e.svc.TripRequested(ctx, trip, rider, card, 1800, nil)
	_ = e.svc.Authorise(ctx, trip)
	e.collect(t, app.CollectInput{TripID: trip, Kind: app.CollectCancel, Amount: 500, FeePayer: "RIDER", Schedule: []time.Duration{0}})
	_, cs, _ := e.svc.TripPayment(ctx, trip)
	if len(cs) != 2 || cs[0].State != domain.Voided || cs[1].Purpose != domain.PurposeCancelFee || cs[1].Captured != 500 {
		t.Fatalf("%+v %+v", cs[0], cs[1])
	}
	if count(t, e.pool, "rh.payments.v1.ChargeVoided") != 1 {
		t.Fatal("hold not released")
	}
}

func TestDebtStatusFollowsTheLedger(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	driver := uuid.NewString()
	txn := func() string { id, _ := uuid.NewV7(); return id.String() }
	e.led.receivable = 12_000
	if err := e.svc.DriverPositionChanged(ctx, driver, txn()); err != nil {
		t.Fatal(err)
	}
	if versioned(t, e.pool, "driver_debt_status") != 1 {
		t.Fatal("the debt status did not record its parameter version")
	}
	old := txn()
	e.clk.Advance(73 * time.Hour)
	if n, err := e.svc.SweepDebt(ctx); err != nil || n != 1 {
		t.Fatalf("sweep %d %v", n, err)
	}
	e.led.payable = 5_000
	if err := e.svc.DriverPositionChanged(ctx, driver, txn()); err != nil {
		t.Fatal(err)
	}
	// cash stopped, online blocked by time, both lifted on repayment.
	if n := count(t, e.pool, "rh.payments.v1.DriverDebtStatusChanged"); n != 3 {
		t.Fatalf("%d DriverDebtStatusChanged", n)
	}
	e.led.payable = 0 // an older journal arriving late changes nothing
	if err := e.svc.DriverPositionChanged(ctx, driver, old); err != nil || count(t, e.pool, "rh.payments.v1.DriverDebtStatusChanged") != 3 {
		t.Fatalf("stale journal applied: %v", err)
	}
}

// PAY-BR-13 (TSD §5.4): a cash rider's cancellation fee is carried, the next booking
// collects it, a cancellation gives it back, a card capture pays it first and the ledger
// is told which trips it closes, a cash trip settles it, and a card that never pays owes
// only its own trip while the fee goes back to being carried.
func TestCarriedFees(t *testing.T) {
	e, ts, _ := refundEnv(t)
	ctx := context.Background()
	rider := uuid.NewString()
	card := e.addCard(t, rider, "4111 1111 1111 1111")
	states := func() map[string]string {
		items, _, _, err := e.svc.Outstanding(ctx, rider)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, it := range items {
			out[it.TripID] = it.Kind + ":" + it.State
		}
		return out
	}
	t0, t0b := uuid.NewString(), uuid.NewString()
	for range 2 { // redelivery opens it once
		if err := e.svc.TripCancelled(ctx, t0, rider, app.Cash, 500, "RIDER"); err != nil {
			t.Fatal(err)
		}
	}
	e.clk.Advance(time.Minute)
	if err := e.svc.TripCancelled(ctx, t0b, rider, app.Cash, 300, "RIDER"); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.TripCancelled(ctx, uuid.NewString(), rider, app.Cash, 400, "PLATFORM"); err != nil {
		t.Fatal(err)
	}
	items, blocked, _, _ := e.svc.Outstanding(ctx, rider)
	if len(items) != 2 || blocked || items[0].Amount != 500 || items[1].Amount != 300 {
		t.Fatalf("carried %+v blocked %v", items, blocked)
	}

	// Booked, then cancelled with no fee: the items are carried again.
	t1 := uuid.NewString()
	if err := e.svc.TripRequested(ctx, t1, rider, card, 2600, []string{t0, t0b}); err != nil {
		t.Fatal(err)
	}
	if s := states(); s[t0] != "CARRIED_FEE:COLLECTING" || s[t0b] != "CARRIED_FEE:COLLECTING" {
		t.Fatalf("collecting %v", s)
	}
	if err := e.svc.TripCancelled(ctx, t1, rider, card, 0, ""); err != nil {
		t.Fatal(err)
	}
	if s := states(); s[t0] != "CARRIED_FEE:OPEN" || s[t0b] != "CARRIED_FEE:OPEN" {
		t.Fatalf("released %v", s)
	}

	// A card trip: the capture pays both items first and names them.
	t2 := uuid.NewString()
	if err := e.svc.TripRequested(ctx, t2, rider, card, 2600, []string{t0, t0b}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Authorise(ctx, t2); err != nil {
		t.Fatal(err)
	}
	e.collect(t, app.CollectInput{TripID: t2, Kind: app.CollectTrip, Amount: 2660, Schedule: []time.Duration{0}})
	if s := states(); len(s) != 0 {
		t.Fatalf("after the capture %v", s)
	}
	var payload []byte
	if err := e.pool.QueryRow(ctx, "SELECT payload FROM outbox WHERE ce_type = 'rh.payments.v1.ChargeCaptured' AND msg_key = $1",
		[]byte(t2)).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var cap paymentsv1.ChargeCaptured
	if err := proto.Unmarshal(payload, &cap); err != nil {
		t.Fatal(err)
	}
	allocs := map[string]int64{}
	for _, a := range cap.GetAllocations() {
		allocs[a.GetTripId()] = a.GetAmountMinor()
	}
	if cap.GetAmountMinor() != 2660 || allocs[t0] != 500 || allocs[t0b] != 300 || allocs[t2] != 1860 {
		t.Fatalf("allocations %v of %d", allocs, cap.GetAmountMinor())
	}
	// A refund of the trip is at most its own fare: the carried fees were the earlier trips'.
	tr := completed(e, rider, card, 2660, 300)
	tr.TripId, tr.FinalBreakdown.Rider = t2, &pricingv1.FareLines{CarriedMinor: 800}
	ts[t2] = tr
	if f, err := e.svc.RequestRefund(riderCtx(rider), &paymentsv1.RequestRefundRequest{RequestId: "c1", TripId: t2,
		RiderId: rider, Reason: "TRIP_NOT_ENDED"}); err != nil || f.Amount != 1860 {
		t.Fatalf("refundable %+v %v", f, err)
	}

	// A cash trip settles what it collects.
	t3, t4 := uuid.NewString(), uuid.NewString()
	_ = e.svc.TripCancelled(ctx, t3, rider, app.Cash, 400, "RIDER")
	_ = e.svc.TripRequested(ctx, t4, rider, app.Cash, 2200, []string{t3})
	if err := e.svc.FareFinalized(ctx, t4, rider, app.Cash, 2200); err != nil {
		t.Fatal(err)
	}
	if s := states(); len(s) != 0 {
		t.Fatalf("after the cash trip %v", s)
	}

	// A card that never pays: the fee is carried again, the failed charge is the trip's own.
	t5, t6 := uuid.NewString(), uuid.NewString()
	broke := e.addCard(t, rider, "4000 0000 0000 9995")
	_ = e.svc.TripCancelled(ctx, t5, rider, app.Cash, 500, "RIDER")
	_ = e.svc.TripRequested(ctx, t6, rider, broke, 2300, []string{t5})
	_ = e.svc.Authorise(ctx, t6)
	e.collect(t, app.CollectInput{TripID: t6, Kind: app.CollectTrip, Amount: 2360, Schedule: make([]time.Duration, 2)})
	items, blocked, owed, _ := e.svc.Outstanding(ctx, rider)
	s := states()
	if s[t5] != "CARRIED_FEE:OPEN" || s[t6] != "FAILED_CHARGE:OPEN" || !blocked || owed != 1860 || len(items) != 2 {
		t.Fatalf("unpaid: %v blocked %v owed %d", s, blocked, owed)
	}
}

// PAY-BR-17 (TSD §5.10): an unpaid balance older than PAY-P-10 is written off in the
// accounts only; the rider still owes it and stays blocked, and paying it later is a
// recovery.
func TestWriteOffKeepsTheDebt(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	rider, trip := uuid.NewString(), uuid.NewString()
	broke := e.addCard(t, rider, "4000 0000 0000 9995")
	if err := e.svc.TripRequested(ctx, trip, rider, broke, 1800, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Authorise(ctx, trip); err != nil {
		t.Fatal(err)
	}
	e.collect(t, app.CollectInput{TripID: trip, Kind: app.CollectTrip, Amount: 1860, Schedule: make([]time.Duration, 3)})
	if n, err := e.svc.WriteOff(ctx); err != nil || n != 0 {
		t.Fatalf("written off before PAY-P-10: %d %v", n, err)
	}
	good := e.addCard(t, rider, "5555 5555 5555 4444")
	e.clk.Advance(91 * 24 * time.Hour)
	if n, err := e.svc.WriteOff(ctx); err != nil || n != 1 {
		t.Fatalf("write-off: %d %v", n, err)
	}
	if n, _ := e.svc.WriteOff(ctx); n != 0 || count(t, e.pool, "rh.payments.v1.ItemWrittenOff") != 1 {
		t.Fatal("written off twice")
	}
	items, blocked, owed, err := e.svc.Outstanding(ctx, rider)
	if err != nil || !blocked || owed != 1860 || len(items) != 1 || items[0].State != "WRITTEN_OFF" {
		t.Fatalf("after write-off: %v %d %+v %v", blocked, owed, items, err)
	}

	// A declined attempt leaves it written off; a payment is a recovery and lifts the block.
	if r, err := e.svc.PayOutstanding(ctx, &paymentsv1.PayOutstandingRequest{RequestId: uuid.NewString(), RiderId: rider,
		MethodId: broke}); err != nil || r.State != "DECLINED" {
		t.Fatalf("%v %v", r, err)
	}
	if items, _, _, _ := e.svc.Outstanding(ctx, rider); len(items) != 1 || items[0].State != "WRITTEN_OFF" {
		t.Fatalf("after a decline: %+v", items)
	}
	if r, err := e.svc.PayOutstanding(ctx, &paymentsv1.PayOutstandingRequest{RequestId: uuid.NewString(), RiderId: rider,
		MethodId: good}); err != nil || r.State != "CAPTURED" {
		t.Fatalf("%v %v", r, err)
	}
	var payload []byte
	if err := e.pool.QueryRow(ctx, "SELECT payload FROM outbox WHERE ce_type = 'rh.payments.v1.ChargeCaptured' AND msg_key = $1",
		[]byte(rider)).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var cap paymentsv1.ChargeCaptured
	if err := proto.Unmarshal(payload, &cap); err != nil || len(cap.GetAllocations()) != 1 || !cap.GetAllocations()[0].GetRecovery() {
		t.Fatalf("not marked a recovery: %+v %v", cap.GetAllocations(), err)
	}
	if _, blocked, _, _ := e.svc.Outstanding(ctx, rider); blocked {
		t.Fatal("still blocked after paying")
	}
}

// SAF-BR-06: trust-safety's STEP_UP makes the PSP ask for 3-D Secure and the card is saved
// only once it passed; DENY refuses the setup; a failing check is a step-up.
func TestCardSetupRisk(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	owner := uuid.NewString()

	e.svc.Risk = &fakeRisk{decision: "DENY", reasons: []string{"CARD_TESTING"}}
	if _, err := e.svc.CreateSetup(ctx, owner, "RIDER", "CARD", "dev-1"); apperr.ReasonOf(err) != domain.ReasonCardAddLimited {
		t.Fatalf("DENY: %v", err)
	}
	if r := e.svc.Risk.(*fakeRisk); r.asked[0] != "ADD_CARD" || r.devices[0] != "dev-1" {
		t.Fatalf("asked %v %v", r.asked, r.devices)
	}
	for _, risk := range []*fakeRisk{{decision: "STEP_UP"}, {fail: true}} {
		e.svc.Risk = risk
		sess, err := e.svc.CreateSetup(ctx, owner, "RIDER", "CARD", "dev-1")
		if err != nil {
			t.Fatal(err)
		}
		page := e.page.URL + sess.PSPSession[strings.Index(sess.PSPSession, "/setup/"):]
		post := func(path string, v url.Values) int {
			t.Helper()
			res, err := http.PostForm(page+path, v)
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			return res.StatusCode
		}
		if c := post("", url.Values{"number": {"4111111111111111"}, "expiry": {"12/30"}, "cvc": {"123"}}); c != http.StatusOK {
			t.Fatalf("card page %d", c)
		}
		if _, err := e.svc.ConfirmMethod(ctx, sess.ID, owner); apperr.ReasonOf(err) != domain.ReasonSetupNotDone {
			t.Fatalf("confirmed before 3-D Secure: %v", err)
		}
		if c := post("/3ds", url.Values{"code": {"000000"}}); c != http.StatusUnprocessableEntity {
			t.Fatalf("a wrong code: %d", c)
		}
		if c := post("/3ds", url.Values{"code": {devpsp.ThreeDSCode}}); c != http.StatusOK {
			t.Fatalf("3-D Secure page %d", c)
		}
		if m, err := e.svc.ConfirmMethod(ctx, sess.ID, owner); err != nil || m.Last4 != "1111" {
			t.Fatalf("confirm after 3-D Secure: %+v %v", m, err)
		}
	}
	// A driver's card setup is not a rider check.
	e.svc.Risk = &fakeRisk{decision: "DENY"}
	if _, err := e.svc.CreateSetup(ctx, uuid.NewString(), "DRIVER", "CARD", ""); err != nil {
		t.Fatalf("a driver's setup was checked: %v", err)
	}
}
