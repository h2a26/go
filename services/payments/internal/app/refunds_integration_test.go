package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"google.golang.org/grpc/metadata"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/services/payments/internal/app"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/store"
)

type trips map[string]*tripv1.Trip

func (t trips) Trip(_ context.Context, id string) (*tripv1.Trip, error) {
	if v, ok := t[id]; ok {
		return v, nil
	}
	return nil, apperr.New(apperr.NotFound, "TRIP_NOT_FOUND", "trip not found")
}

func (trips) FareInputs(context.Context, string) (*tripv1.GetFareInputsResponse, error) {
	return nil, apperr.New(apperr.NotFound, "TRIP_NOT_FOUND", "trip not found")
}

// reviewed is trips with fare inputs, and pricing's fare review answering from a table.
type reviewed struct {
	trips
	inputs  map[string]*tripv1.GetFareInputsResponse
	answers map[string]*pricingv1.ReviewFareResponse // by correction
	asked   []*pricingv1.ReviewFareRequest
}

func (r *reviewed) FareInputs(_ context.Context, id string) (*tripv1.GetFareInputsResponse, error) {
	if in, ok := r.inputs[id]; ok {
		return in, nil
	}
	return nil, apperr.New(apperr.NotFound, "TRIP_NOT_FOUND", "trip not found")
}

func (r *reviewed) Review(_ context.Context, q *pricingv1.ReviewFareRequest) (*pricingv1.ReviewFareResponse, error) {
	r.asked = append(r.asked, q)
	return r.answers[q.GetCorrection()], nil
}

func fare(total, commission int64) *pricingv1.FareBreakdown {
	return &pricingv1.FareBreakdown{RiderTotalMinor: total, Driver: &pricingv1.DriverLines{CommissionMinor: commission}}
}

type refundRuns struct{ started []string }

func (r *refundRuns) Refund(_ context.Context, id string) error {
	r.started = append(r.started, id)
	return nil
}

func riderCtx(id string) context.Context {
	return authn.WithClaims(context.Background(), &authn.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: id}, Role: "RIDER"})
}

func staffCtx(id string, roles string) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-staff-id", id, "x-staff-roles", roles))
}

// completed is a finished trip with a fare of total, of which commission is the platform's.
func completed(e *env, rider, method string, total, commission int64) *tripv1.Trip {
	t := &tripv1.Trip{TripId: uuid.NewString(), RiderId: rider, DriverId: uuid.NewString(), City: "kl", State: "COMPLETED",
		PaymentMethod: method, FinalFareSen: total, CompletedAtMs: e.clk.Now().UnixMilli(),
		FinalBreakdown: &pricingv1.FareBreakdown{RiderTotalMinor: total,
			Driver: &pricingv1.DriverLines{CommissionMinor: commission}}}
	return t
}

func refundEnv(t *testing.T) (*env, trips, *refundRuns) {
	e := setup(t)
	ts, runs := trips{}, &refundRuns{}
	e.svc.Trips, e.svc.RefundRuns = ts, runs
	return e, ts, runs
}

// PAY-BR-14/15/18: a card trip's refund waits for an agent, goes back to the card through
// the PSP, and the driver bears a driver-liable one net of the commission share.
func TestCardRefundGoesBackToTheCard(t *testing.T) {
	e, ts, runs := refundEnv(t)
	ctx := context.Background()
	rider := uuid.NewString()
	card := e.addCard(t, rider, "4111 1111 1111 1111")
	tr := completed(e, rider, card, 2000, 400)
	ts[tr.TripId] = tr
	if err := e.svc.TripRequested(ctx, tr.TripId, rider, card, 2000, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Authorise(ctx, tr.TripId); err != nil {
		t.Fatal(err)
	}
	e.collect(t, app.CollectInput{TripID: tr.TripId, Kind: app.CollectTrip, Amount: 2000, Schedule: make([]time.Duration, 1)})

	if _, err := e.svc.RequestRefund(riderCtx(rider), &paymentsv1.RequestRefundRequest{RequestId: "r1", TripId: tr.TripId,
		RiderId: rider, Reason: "PRICING_ERROR"}); apperr.ReasonOf(err) != domain.ReasonRefundReason {
		t.Fatalf("a rider chose an agent-only reason: %v", err)
	}
	f, err := e.svc.RequestRefund(riderCtx(rider), &paymentsv1.RequestRefundRequest{RequestId: "r2", TripId: tr.TripId,
		RiderId: rider, Reason: "ROUTE_DETOUR"})
	if err != nil || f.State != domain.RefundInReview || f.Amount != 2000 || f.Liable != domain.LiableDriver {
		t.Fatalf("%+v %v", f, err)
	}
	again, err := e.svc.RequestRefund(riderCtx(rider), &paymentsv1.RequestRefundRequest{RequestId: "r2", TripId: tr.TripId,
		RiderId: rider, Reason: "ROUTE_DETOUR"})
	if err != nil || again.ID != f.ID {
		t.Fatalf("a retried request made a second refund: %v", err)
	}
	if _, err := e.svc.RequestRefund(riderCtx(rider), &paymentsv1.RequestRefundRequest{RequestId: "r3", TripId: tr.TripId,
		RiderId: rider, Reason: "APP_ERROR"}); apperr.ReasonOf(err) != domain.ReasonRefundAlreadyOpen {
		t.Fatalf("a second open refund on the trip: %v", err)
	}
	if _, err := e.svc.GetRefund(riderCtx(uuid.NewString()), f.ID); apperr.KindOf(err) != apperr.NotFound {
		t.Fatalf("another rider read the refund: %v", err)
	}

	// cs_l1's limit is RM20 (OPS-P-01): 2000 sen is within it, 1500 is too.
	review := &paymentsv1.ReviewRefundRequest{RefundId: f.ID, Decision: "APPROVE", AmountMinor: 1500}
	if _, err := e.svc.ReviewRefund(staffCtx("agent-1", "city_ops"), review); apperr.ReasonOf(err) != domain.ReasonRefundOverLimit {
		t.Fatalf("a role without a refund limit approved: %v", err)
	}
	f, err = e.svc.ReviewRefund(staffCtx("agent-1", "cs_l1"), review)
	if err != nil || f.State != domain.RefundApproved || f.Destination != domain.DestOriginal || f.Commission != 300 ||
		len(runs.started) != 1 {
		t.Fatalf("%+v %v %v", f, err, runs.started)
	}
	if err := e.svc.PayRefund(ctx, f.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.PayRefund(ctx, f.ID); err != nil { // a retried activity does nothing more
		t.Fatal(err)
	}
	f, _ = e.svc.GetRefund(ctx, f.ID)
	if f.State != domain.RefundPaid || f.PSPRef == "" || count(t, e.pool, "rh.payments.v1.Refunded") != 1 {
		t.Fatalf("not paid once: %+v", f)
	}
	// One instruction for the money going back (PAY-BR-24), and the journal it expects.
	ins, err := store.Instructions(ctx, e.pool, "", f.ID, 5)
	if err != nil || len(ins) != 1 || ins[0].Kind != store.InsRefund || ins[0].Direction != store.DirOut ||
		ins[0].State != store.InsAccepted || ins[0].Amount != f.Amount || ins[0].ProviderRef != f.PSPRef ||
		ins[0].LedgerRef != "refund:"+f.ID {
		t.Fatalf("refund instruction %+v %v", ins, err)
	}
	var credit int64
	if err := e.pool.QueryRow(ctx, `SELECT credit_minor FROM ledger_expectations WHERE external_ref = $1`,
		"refund:"+f.ID).Scan(&credit); err != nil || credit != f.Amount {
		t.Fatalf("expected journal %d %v", credit, err)
	}
	// 500 sen are left; a second refund may take at most that.
	g, err := e.svc.RequestRefund(staffCtx("agent-2", "cs_l2"), &paymentsv1.RequestRefundRequest{RequestId: "s1",
		TripId: tr.TripId, Reason: "GOODWILL", AmountMinor: 600})
	if apperr.ReasonOf(err) != domain.ReasonRefundTooLarge {
		t.Fatalf("refunded more than was paid: %+v %v", g, err)
	}
	g, err = e.svc.RequestRefund(staffCtx("agent-2", "cs_l2"), &paymentsv1.RequestRefundRequest{RequestId: "s2",
		TripId: tr.TripId, Reason: "GOODWILL"})
	if err != nil || g.Amount != 500 || g.RequestedBy != app.ByStaff {
		t.Fatalf("%+v %v", g, err)
	}
	if _, err := e.svc.ReviewRefund(staffCtx("agent-2", "cs_l2"), &paymentsv1.ReviewRefundRequest{RefundId: g.ID,
		Decision: "APPROVE"}); apperr.ReasonOf(err) != domain.ReasonRefundOwnRequest {
		t.Fatalf("an agent approved their own request: %v", err)
	}
}

// failedTrip is a completed trip whose card had no money: the rider owes it.
func (e *env) failedTrip(t *testing.T, ts trips, rider, card string, total int64) *tripv1.Trip {
	t.Helper()
	ctx := context.Background()
	tr := completed(e, rider, card, total, total/5)
	ts[tr.TripId] = tr
	if err := e.svc.TripRequested(ctx, tr.TripId, rider, card, total, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Authorise(ctx, tr.TripId); err != nil {
		t.Fatal(err)
	}
	e.collect(t, app.CollectInput{TripID: tr.TripId, Kind: app.CollectTrip, Amount: total, Schedule: make([]time.Duration, 1)})
	return tr
}

// refundAll asks for everything left on a trip, has it approved and pays it.
func (e *env) refundAll(t *testing.T, rider, trip string, want int64) *store.Refund {
	t.Helper()
	f, err := e.svc.RequestRefund(riderCtx(rider), &paymentsv1.RequestRefundRequest{RequestId: uuid.NewString(), TripId: trip,
		RiderId: rider, Reason: "APP_ERROR"})
	if err != nil || f.Amount != want {
		t.Fatalf("request: %+v %v, want %d", f, err, want)
	}
	f, err = e.svc.ReviewRefund(staffCtx("agent-1", "cs_l2"), &paymentsv1.ReviewRefundRequest{RefundId: f.ID, Decision: "APPROVE"})
	if err != nil || f.State != domain.RefundApproved || f.Destination != domain.DestOriginal {
		t.Fatalf("approve: %+v %v", f, err)
	}
	if err := e.svc.PayRefund(context.Background(), f.ID); err != nil {
		t.Fatal(err)
	}
	if f, err = e.svc.GetRefund(context.Background(), f.ID); err != nil || f.State != domain.RefundPaid || f.PSPRef == "" {
		t.Fatalf("pay: %+v %v", f, err)
	}
	return f
}

// PAY-BR-06: trips the rider paid later from their balance are refunded to the card that
// paid it, each at most its own part of the one settlement charge.
func TestRefundOfTripsPaidLaterFromTheBalance(t *testing.T) {
	e, ts, _ := refundEnv(t)
	ctx := context.Background()
	rider := uuid.NewString()
	broke := e.addCard(t, rider, "4000 0000 0000 9995")
	a, b := e.failedTrip(t, ts, rider, broke, 1860), e.failedTrip(t, ts, rider, broke, 900)
	if _, err := e.svc.RequestRefund(riderCtx(rider), &paymentsv1.RequestRefundRequest{RequestId: "early", TripId: a.TripId,
		RiderId: rider, Reason: "APP_ERROR"}); apperr.ReasonOf(err) != domain.ReasonRefundNotRefundable {
		t.Fatalf("a trip nobody paid was refunded: %v", err)
	}
	good := e.addCard(t, rider, "5555 5555 5555 4444")
	paid, err := e.svc.PayOutstanding(ctx, &paymentsv1.PayOutstandingRequest{RequestId: uuid.NewString(), RiderId: rider, MethodId: good})
	if err != nil || paid.PaidMinor != 2760 {
		t.Fatalf("pay: %v %v", paid, err)
	}
	// More than trip b cost is refused, although the charge took more.
	if _, err := e.svc.RequestRefund(staffCtx("agent-2", "cs_l2"), &paymentsv1.RequestRefundRequest{RequestId: "more",
		TripId: b.TripId, Reason: "GOODWILL", AmountMinor: 901}); apperr.ReasonOf(err) != domain.ReasonRefundTooLarge {
		t.Fatalf("trip b took trip a's money: %v", err)
	}
	for _, x := range []struct {
		trip  string
		total int64
	}{{a.TripId, 1860}, {b.TripId, 900}} {
		f := e.refundAll(t, rider, x.trip, x.total)
		if f.ChargeID != paid.ChargeId || f.PaymentMethod != good {
			t.Fatalf("not back to the card that paid: %+v", f)
		}
		if _, err := e.svc.RequestRefund(riderCtx(rider), &paymentsv1.RequestRefundRequest{RequestId: uuid.NewString(), TripId: x.trip,
			RiderId: rider, Reason: "APP_ERROR"}); apperr.ReasonOf(err) != domain.ReasonRefundNotRefundable {
			t.Fatalf("refunded twice: %v", err)
		}
	}
	if c, err := store.ChargeByID(ctx, e.pool, paid.ChargeId); err != nil || c.Refunded != c.Captured {
		t.Fatalf("settlement charge %+v %v", c, err)
	}
}

// The same for a balance paid on the provider's page: the refund names FPX, not the card
// that failed. A fee of an earlier trip that this one could not collect is not part of it.
func TestRefundOfATripPaidLaterByFPX(t *testing.T) {
	e, ts, _ := refundEnv(t)
	ctx := context.Background()
	rider := uuid.NewString()
	tr := e.failedTrip(t, ts, rider, e.addCard(t, rider, "4000 0000 0000 9995"), 1500)
	c, err := e.svc.CreateCheckout(ctx, &paymentsv1.CreateCheckoutRequest{OwnerType: "RIDER", OwnerId: rider,
		Method: domain.MethodFPX, RequestId: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	e.payOnPage(t, c, "MBB", "pay")
	if got, err := e.svc.GetCheckout(ctx, c.ID); err != nil || got.State != domain.CheckoutPaid {
		t.Fatalf("checkout %+v %v", got, err)
	}
	tr.FinalBreakdown.Rider = &pricingv1.FareLines{CarriedMinor: 500}
	if f := e.refundAll(t, rider, tr.TripId, 1500); f.ChargeID != c.ChargeID || f.PaymentMethod != domain.MethodFPX {
		t.Fatalf("not back to FPX: %+v", f)
	}
}

// PAY-BR-18: a cash trip has no original method, so its refund is owed as a voucher and
// is written at approval, with the voucher's expiry from PAY-P-13.
func TestCashRefundIsAVoucher(t *testing.T) {
	e, ts, runs := refundEnv(t)
	rider := uuid.NewString()
	tr := completed(e, rider, app.Cash, 1200, 240)
	ts[tr.TripId] = tr
	f, err := e.svc.RequestRefund(riderCtx(rider), &paymentsv1.RequestRefundRequest{RequestId: "c1", TripId: tr.TripId,
		RiderId: rider, Reason: "WRONG_CASH_COLLECTED"})
	if err != nil || f.MethodKind != domain.KindCash {
		t.Fatalf("%+v %v", f, err)
	}
	if _, err := e.svc.ReviewRefund(staffCtx("agent-1", "cs_l1"), &paymentsv1.ReviewRefundRequest{RefundId: f.ID,
		Decision: "APPROVE", Destination: domain.DestOriginal}); apperr.ReasonOf(err) != domain.ReasonRefundDestination {
		t.Fatalf("a cash trip was refunded to a card: %v", err)
	}
	f, err = e.svc.ReviewRefund(staffCtx("agent-1", "cs_l1"), &paymentsv1.ReviewRefundRequest{RefundId: f.ID, Decision: "APPROVE"})
	if err != nil || f.State != domain.RefundPaid || f.Destination != domain.DestVoucher || len(runs.started) != 0 ||
		count(t, e.pool, "rh.payments.v1.Refunded") != 1 {
		t.Fatalf("%+v %v", f, err)
	}
}

// PAY-P-09: riders ask within the window; agents may act later.
func TestRefundWindow(t *testing.T) {
	e, ts, _ := refundEnv(t)
	rider := uuid.NewString()
	tr := completed(e, rider, app.Cash, 1200, 240)
	ts[tr.TripId] = tr
	e.clk.Advance(31 * 24 * time.Hour)
	if _, err := e.svc.RequestRefund(riderCtx(rider), &paymentsv1.RequestRefundRequest{RequestId: "w1", TripId: tr.TripId,
		RiderId: rider, Reason: "APP_ERROR"}); apperr.ReasonOf(err) != domain.ReasonRefundWindowClosed {
		t.Fatalf("%v", err)
	}
	if _, err := e.svc.RequestRefund(riderCtx(uuid.NewString()), &paymentsv1.RequestRefundRequest{RequestId: "w2",
		TripId: tr.TripId, RiderId: uuid.NewString(), Reason: "APP_ERROR"}); apperr.KindOf(err) != apperr.NotFound {
		t.Fatalf("another rider's trip was found: %v", err)
	}
	if _, err := e.svc.RequestRefund(staffCtx("agent-1", "cs_l1"), &paymentsv1.RequestRefundRequest{RequestId: "w3",
		TripId: tr.TripId, Reason: "GOODWILL"}); err != nil {
		t.Fatal(err)
	}
}

// PAY-BR-14: a fare complaint is replayed by pricing first. A difference with evidence,
// within PAY-P-11 (RM10) and reproducing the final fare is refunded without an agent;
// anything else waits for one, with the review's difference as the suggested amount.
func TestFareReview(t *testing.T) {
	e, _, runs := refundEnv(t)
	rv := &reviewed{trips: trips{}, inputs: map[string]*tripv1.GetFareInputsResponse{},
		answers: map[string]*pricingv1.ReviewFareResponse{
			domain.ReviewRouteDetour:  {Original: fare(1200, 240), Corrected: fare(900, 180), Evidence: true},
			domain.ReviewFalseWaiting: {Original: fare(1200, 240), Corrected: fare(1050, 240)},
		}}
	e.svc.Trips, e.svc.Fares = rv, rv
	trip := func(source string, final int64) *tripv1.Trip {
		tr := completed(e, uuid.NewString(), app.Cash, 1200, 240)
		rv.trips[tr.TripId] = tr
		rv.inputs[tr.TripId] = &tripv1.GetFareInputsResponse{QuoteSnapshot: []byte("q"), Source: source, FinalFareSen: final,
			ParamsVersion: "pricing@/v3", ArrivalVerified: true}
		return tr
	}
	ask := func(tr *tripv1.Trip, reason string) *store.Refund {
		t.Helper()
		f, err := e.svc.RequestRefund(riderCtx(tr.RiderId), &paymentsv1.RequestRefundRequest{RequestId: uuid.NewString(),
			TripId: tr.TripId, RiderId: tr.RiderId, Reason: reason})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	outcome := func(id string) (out string) {
		t.Helper()
		if err := e.pool.QueryRow(context.Background(), "SELECT review->>'outcome' FROM refunds WHERE id = $1", id).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	tr := trip("PRICED", 1200)
	f := ask(tr, "ROUTE_DETOUR")
	if f.State != domain.RefundPaid || f.Destination != domain.DestVoucher || f.Amount != 300 || f.Commission != 60 ||
		f.ReviewerID != app.FareReviewer || outcome(f.ID) != app.ReviewAutoApproved || len(runs.started) != 0 {
		t.Fatalf("not approved by the review: %+v", f)
	}
	if q := rv.asked[0]; q.GetParamsVersion() != "pricing@/v3" || !q.GetArrivalVerified() || string(q.GetQuoteSnapshot()) != "q" {
		t.Fatalf("review asked with %+v", q)
	}

	for _, c := range []struct {
		name, reason string
		tr           *tripv1.Trip
		amount       int64
	}{
		{"no evidence", "FALSE_WAITING", trip("PRICED", 1200), 150},
		{"replay does not reproduce", "ROUTE_DETOUR", trip("PRICED", 1250), 300},
		{"fallback fare", "ROUTE_DETOUR", trip("FALLBACK", 1200), 1200},
	} {
		f := ask(c.tr, c.reason)
		if f.State != domain.RefundInReview || f.Amount != c.amount || outcome(f.ID) != app.ReviewToAgent {
			t.Errorf("%s: %+v", c.name, f)
		}
	}
	rv.answers[domain.ReviewRouteDetour] = &pricingv1.ReviewFareResponse{Original: fare(1200, 240), Corrected: fare(100, 20),
		Evidence: true}
	if f := ask(trip("PRICED", 1200), "ROUTE_DETOUR"); f.State != domain.RefundInReview || f.Amount != 1100 {
		t.Errorf("above PAY-P-11 was approved without an agent: %+v", f)
	}
	if f := ask(trip("PRICED", 1200), "APP_ERROR"); f.State != domain.RefundInReview || f.Amount != 1200 {
		t.Errorf("a reason without a fare review: %+v", f)
	}

	// SAF-BR-16: a rider trust-safety steps up, or a check that fails, gets an agent.
	rv.answers[domain.ReviewRouteDetour] = &pricingv1.ReviewFareResponse{Original: fare(1200, 240), Corrected: fare(900, 180),
		Evidence: true}
	for _, risk := range []*fakeRisk{{decision: "STEP_UP", reasons: []string{"MANY_REFUNDS"}}, {fail: true}} {
		e.svc.Risk = risk
		f := ask(trip("PRICED", 1200), "ROUTE_DETOUR")
		var reasons string
		if err := e.pool.QueryRow(context.Background(), "SELECT review->>'risk_reasons' FROM refunds WHERE id = $1", f.ID).
			Scan(&reasons); err != nil {
			t.Fatal(err)
		}
		if f.State != domain.RefundInReview || reasons == "" || len(risk.asked) != 1 || risk.asked[0] != "REFUND" {
			t.Errorf("risk %+v: %+v, reasons %q", risk, f, reasons)
		}
	}
	e.svc.Risk = &fakeRisk{decision: "ALLOW"}
	if f := ask(trip("PRICED", 1200), "ROUTE_DETOUR"); f.State != domain.RefundPaid {
		t.Errorf("ALLOW stopped the automatic refund: %+v", f)
	}
}

// fakeRisk is trust-safety's CheckRisk answering one decision (or failing).
type fakeRisk struct {
	decision string
	reasons  []string
	fail     bool
	asked    []string
	devices  []string
}

func (f *fakeRisk) Check(_ context.Context, _, deviceID, riskContext string) (string, []string, error) {
	f.asked, f.devices = append(f.asked, riskContext), append(f.devices, deviceID)
	if f.fail {
		return "", nil, apperr.New(apperr.Unavailable, "", "trust-safety down")
	}
	return f.decision, f.reasons, nil
}
