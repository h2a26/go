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

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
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
	sess, err := e.svc.CreateSetup(ctx, owner, "RIDER", "CARD")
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
	if err := e.svc.TripRequested(ctx, trip, rider, card, 1800); err != nil {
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
	if err := e.svc.FareFinalized(ctx, trip, card, 1860); err != nil || len(e.wf.collects) != 1 ||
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
}

// PAY-FR-04 and PAY-BR-05: a capture that keeps failing leaves the rider owing and
// blocked; paying with another card settles the trip and lifts the block.
func TestFailedCaptureBlocksUntilPaid(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	rider, trip := uuid.NewString(), uuid.NewString()
	broke := e.addCard(t, rider, "4000 0000 0000 9995")
	if err := e.svc.TripRequested(ctx, trip, rider, broke, 1800); err != nil {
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
	if r, err := e.svc.PayOutstanding(ctx, pay); err != nil || r.State != "DECLINED" {
		t.Fatalf("broke card paid: %v %v", r, err)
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
	_ = e.svc.TripRequested(ctx, trip, rider, card, 1800)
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
