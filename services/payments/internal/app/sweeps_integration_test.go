package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/payments/internal/app"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/psp"
	"github.com/h2a26/go/services/payments/internal/store"
)

// flaky is the stand-in PSP with two faults: the answer to a charge is lost after the money
// moved, and refunds are declined while declineRefunds is set.
type flaky struct {
	psp.PSP
	loseCharge, declineRefunds bool
	refundKeys                 []string
}

func (f *flaky) ChargeMIT(ctx context.Context, token string, amount int64, key string) (psp.Result, error) {
	res, err := f.PSP.ChargeMIT(ctx, token, amount, key)
	if f.loseCharge && err == nil {
		return psp.Result{}, errors.New("connection reset")
	}
	return res, err
}

func (f *flaky) Refund(ctx context.Context, ref string, amount int64, key string) (psp.Result, error) {
	f.refundKeys = append(f.refundKeys, key)
	if f.declineRefunds {
		return psp.Result{Code: "TRY_LATER"}, nil
	}
	return f.PSP.Refund(ctx, ref, amount, key)
}

// PAY-BR-05: a balance payment whose answer was lost is finished by the sweep, once, and
// the rider is free to book. Asking again with the same request gets the same answer.
func TestALostBalancePaymentIsFinished(t *testing.T) {
	e, ts, _ := refundEnv(t)
	ctx := context.Background()
	rider := uuid.NewString()
	e.failedTrip(t, ts, rider, e.addCard(t, rider, "4000 0000 0000 9995"), 1860)
	good := e.addCard(t, rider, "5555 5555 5555 4444")
	p := &flaky{PSP: e.svc.PSP, loseCharge: true}
	e.svc.PSP = p
	pay := &paymentsv1.PayOutstandingRequest{RequestId: uuid.NewString(), RiderId: rider, MethodId: good}
	if _, err := e.svc.PayOutstanding(ctx, pay); err == nil {
		t.Fatal("a lost answer was reported as a result")
	}
	p.loseCharge = false
	if n, err := e.svc.SweepSettlements(ctx); err != nil || n != 0 {
		t.Fatalf("swept a payment that may still be running: %d %v", n, err)
	}
	e.clk.Advance(6 * time.Minute)
	if n, err := e.svc.SweepSettlements(ctx); err != nil || n != 1 {
		t.Fatalf("sweep: %d %v", n, err)
	}
	if _, blocked, owed, err := e.svc.Outstanding(ctx, rider); err != nil || blocked || owed != 0 {
		t.Fatalf("still blocked for %d: %v", owed, err)
	}
	if n, err := e.svc.SweepSettlements(ctx); err != nil || n != 0 {
		t.Fatalf("swept twice: %d %v", n, err)
	}
	r, err := e.svc.PayOutstanding(ctx, pay)
	if err != nil || r.State != "CAPTURED" || r.PaidMinor != 1860 {
		t.Fatalf("the same request afterwards: %v %v", r, err)
	}
	if n := count(t, e.pool, "rh.payments.v1.ChargeCaptured"); n != 1 {
		t.Fatalf("%d ChargeCaptured", n)
	}
	if ins, err := store.Instructions(ctx, e.pool, "", r.ChargeId, 5); err != nil || len(ins) != 1 || ins[0].State != store.InsAccepted {
		t.Fatalf("instructions %+v %v", ins, err)
	}
	pay.MethodId = e.addCard(t, rider, "4111 1111 1111 1111")
	if _, err := e.svc.PayOutstanding(ctx, pay); apperr.ReasonOf(err) != "IDEMPOTENCY_KEY_REUSED" {
		t.Fatalf("the request with another card: %v", err)
	}
}

// PAY-BR-18: a card refund the PSP declines goes back to the agents, and approving it
// again is a new try: the PSP would repeat its answer for the first key.
func TestADeclinedRefundCanBeApprovedAgain(t *testing.T) {
	e, ts, runs := refundEnv(t)
	ctx := context.Background()
	rider := uuid.NewString()
	card := e.addCard(t, rider, "4111 1111 1111 1111")
	tr := e.failedTrip(t, ts, rider, card, 2000) // this card has money, so the trip is paid
	p := &flaky{PSP: e.svc.PSP, declineRefunds: true}
	e.svc.PSP = p
	f, err := e.svc.RequestRefund(riderCtx(rider), &paymentsv1.RequestRefundRequest{RequestId: uuid.NewString(), TripId: tr.TripId,
		RiderId: rider, Reason: "APP_ERROR"})
	if err != nil {
		t.Fatal(err)
	}
	approve := &paymentsv1.ReviewRefundRequest{RefundId: f.ID, Decision: "APPROVE"}
	if _, err := e.svc.ReviewRefund(staffCtx("agent-1", "cs_l2"), approve); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.PayRefund(ctx, f.ID); err != nil {
		t.Fatal(err)
	}
	if f, _ = e.svc.GetRefund(ctx, f.ID); f.State != domain.RefundInReview {
		t.Fatalf("declined: %+v", f)
	}
	p.declineRefunds = false
	if _, err := e.svc.ReviewRefund(staffCtx("agent-1", "cs_l2"), approve); err != nil || len(runs.started) != 2 {
		t.Fatalf("approved again: %v, runs %v", err, runs.started)
	}
	if err := e.svc.PayRefund(ctx, f.ID); err != nil {
		t.Fatal(err)
	}
	if f, _ = e.svc.GetRefund(ctx, f.ID); f.State != domain.RefundPaid {
		t.Fatalf("not paid: %+v", f)
	}
	if len(p.refundKeys) != 2 || p.refundKeys[0] != "refund:"+f.ID || p.refundKeys[1] != "refund:"+f.ID+":2" {
		t.Fatalf("keys %v", p.refundKeys)
	}
	if n := count(t, e.pool, "rh.payments.v1.Refunded"); n != 1 {
		t.Fatalf("%d Refunded", n)
	}
}

// failingRuns is a workflow engine that is away.
type failingRuns struct{}

func (failingRuns) Refund(context.Context, string) error { return errors.New("temporal is away") }

// An approval made while the workflow engine is away stands, and the sweep starts its payment.
func TestAnApprovedRefundIsAlwaysStarted(t *testing.T) {
	e, ts, runs := refundEnv(t)
	ctx := context.Background()
	rider := uuid.NewString()
	tr := e.failedTrip(t, ts, rider, e.addCard(t, rider, "4111 1111 1111 1111"), 2000)
	f, err := e.svc.RequestRefund(riderCtx(rider), &paymentsv1.RequestRefundRequest{RequestId: uuid.NewString(), TripId: tr.TripId,
		RiderId: rider, Reason: "APP_ERROR"})
	if err != nil {
		t.Fatal(err)
	}
	e.svc.RefundRuns = failingRuns{}
	if f, err = e.svc.ReviewRefund(staffCtx("agent-1", "cs_l2"), &paymentsv1.ReviewRefundRequest{RefundId: f.ID,
		Decision: "APPROVE"}); err != nil || f.State != domain.RefundApproved {
		t.Fatalf("%+v %v", f, err)
	}
	e.svc.RefundRuns = runs
	if n, err := e.svc.SweepRefunds(ctx); err != nil || n != 0 {
		t.Fatalf("swept at once: %d %v", n, err)
	}
	e.clk.Advance(6 * time.Minute)
	if n, err := e.svc.SweepRefunds(ctx); err != nil || n != 1 || len(runs.started) != 1 || runs.started[0] != f.ID {
		t.Fatalf("sweep: %d %v %v", n, err, runs.started)
	}
	if err := e.svc.PayRefund(ctx, f.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := e.svc.SweepRefunds(ctx); err != nil || n != 0 {
		t.Fatalf("swept a paid refund: %d %v", n, err)
	}
}

// A fare a promo or voucher covers in full takes no money: the hold goes back and nobody
// is charged 0, asked again or blocked.
func TestACoveredFareTakesNoMoney(t *testing.T) {
	for name, upfront := range map[string]int64{"covered at the quote": 0, "covered at the end": 900} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			ctx := context.Background()
			rider, trip := uuid.NewString(), uuid.NewString()
			if err := e.svc.TripRequested(ctx, trip, rider, e.addCard(t, rider, "4111 1111 1111 1111"), upfront, nil); err != nil {
				t.Fatal(err)
			}
			if err := e.svc.Authorise(ctx, trip); err != nil {
				t.Fatal(err)
			}
			res, err := e.svc.Collect(ctx, app.CollectInput{TripID: trip, Kind: app.CollectTrip, Schedule: make([]time.Duration, 1)}, 0)
			if err != nil || !res.Done {
				t.Fatalf("%+v %v", res, err)
			}
			c, err := store.TripCharge(ctx, e.pool, trip, domain.PurposeTrip)
			if err != nil || c.State != domain.Voided || c.Captured != 0 {
				t.Fatalf("%+v %v", c, err)
			}
			if n := count(t, e.pool, "rh.payments.v1.ChargeCaptured"); n != 0 {
				t.Fatalf("%d ChargeCaptured", n)
			}
			if _, blocked, _, _ := e.svc.Outstanding(ctx, rider); blocked {
				t.Fatal("blocked for a fare of nothing")
			}
		})
	}
}
