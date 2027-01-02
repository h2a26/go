package app_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/services/payments/internal/app"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/store"
)

func withUser(_ context.Context, id, role string) context.Context {
	return authn.WithClaims(context.Background(), &authn.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: id}, Role: role})
}

// payOnPage finishes a checkout on the stand-in's hosted page.
func (e *env) payOnPage(t *testing.T, c *app.Checkout, bank, action string) {
	t.Helper()
	page := e.page.URL + c.URL[strings.Index(c.URL, "/checkout/"):]
	res, err := http.PostForm(page, url.Values{"bank": {bank}, "action": {action}})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("page: %d", res.StatusCode)
	}
}

// TestRiderCheckout is PAY-BR-32 for a rider: the whole balance by FPX, a declined bank
// releasing the items, a lapsed checkout and a paid one settling the trip once.
func TestRiderCheckout(t *testing.T) {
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

	open := func(method string) *app.Checkout {
		t.Helper()
		c, err := e.svc.CreateCheckout(ctx, &paymentsv1.CreateCheckoutRequest{OwnerType: "RIDER", OwnerId: rider, Method: method,
			RequestId: uuid.NewString()})
		if err != nil || c.Amount != 1860 || c.Purpose != domain.PurposeRiderOutstanding || c.State != domain.CheckoutOpen {
			t.Fatalf("checkout %+v %v", c, err)
		}
		return c
	}
	if _, err := e.svc.CreateCheckout(ctx, &paymentsv1.CreateCheckoutRequest{OwnerType: "RIDER", OwnerId: rider, Method: "CASH",
		RequestId: uuid.NewString()}); apperr.ReasonOf(err) != domain.ReasonCheckoutMethod {
		t.Fatalf("a cash checkout: %v", err)
	}

	// The bank declines: the items are owed again.
	c := open(domain.MethodFPX)
	if _, err := e.svc.CreateCheckout(ctx, &paymentsv1.CreateCheckoutRequest{OwnerType: "RIDER", OwnerId: rider, Method: "FPX",
		RequestId: uuid.NewString()}); apperr.ReasonOf(err) != domain.ReasonNothingDue {
		t.Fatalf("a second checkout of items already held: %v", err)
	}
	e.payOnPage(t, c, "TESTFAIL", "pay")
	if got, err := e.svc.GetCheckout(ctx, c.ID); err != nil || got.State != domain.CheckoutFailed || got.FailureCode != "BANK_DECLINED" {
		t.Fatalf("declined: %+v %v", got, err)
	}
	if _, blocked, owed, _ := e.svc.Outstanding(ctx, rider); !blocked || owed != 1860 {
		t.Fatal("a declined checkout settled the balance")
	}

	// Left unpaid, it lapses.
	c = open(domain.MethodDuitNow)
	e.clk.Advance(31 * time.Minute)
	if n, err := e.svc.SweepCheckouts(ctx); err != nil || n != 1 {
		t.Fatalf("sweep %d %v", n, err)
	}
	if got, _ := e.svc.GetCheckout(ctx, c.ID); got.State != domain.CheckoutExpired {
		t.Fatalf("lapsed: %+v", got)
	}

	// Paid: settled once, whether the app or the sweep sees it first.
	c = open(domain.MethodFPX)
	e.payOnPage(t, c, "MBB", "pay")
	if n, err := e.svc.SweepCheckouts(ctx); err != nil || n != 1 {
		t.Fatalf("sweep %d %v", n, err)
	}
	if got, err := e.svc.GetCheckout(ctx, c.ID); err != nil || got.State != domain.CheckoutPaid || got.PSPRef == "" {
		t.Fatalf("paid: %+v %v", got, err)
	}
	if _, blocked, _, _ := e.svc.Outstanding(ctx, rider); blocked {
		t.Fatal("still blocked")
	}
	if status, _, _ := e.svc.TripPayment(ctx, trip); status != "SETTLED" {
		t.Fatal(status)
	}
	ins, err := store.Instructions(ctx, e.pool, "", c.ChargeID, 5)
	if err != nil || len(ins) != 0 {
		// The instruction's source is the checkout, not the charge.
		t.Fatalf("instructions by charge: %+v %v", ins, err)
	}
	ins, err = store.Instructions(ctx, e.pool, "", c.ID, 5)
	if err != nil || len(ins) != 1 || ins[0].Kind != store.InsCollection || ins[0].State != store.InsAccepted ||
		ins[0].LedgerRef != "charge:"+c.ChargeID+":capture" {
		t.Fatalf("collection instruction: %+v %v", ins, err)
	}
	if count(t, e.pool, "rh.payments.v1.ChargeCaptured") != 1 {
		t.Fatal("ChargeCaptured")
	}
	// Someone else's checkout is not found.
	other := withUser(ctx, uuid.NewString(), "rider")
	if _, err := e.svc.GetCheckout(other, c.ID); apperr.ReasonOf(err) != domain.ReasonCheckoutNotFound {
		t.Fatalf("another rider's checkout: %v", err)
	}
}

// TestDriverCheckout is PAY-BR-32 for a driver: any part of at least PAY-P-22, at most the
// debt; a paid one is DriverDebtPaid once.
func TestDriverCheckout(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	drv := uuid.NewString()
	req := func(amount int64) *paymentsv1.CreateCheckoutRequest {
		return &paymentsv1.CreateCheckoutRequest{OwnerType: "DRIVER", OwnerId: drv, Method: "FPX", AmountMinor: amount,
			RequestId: uuid.NewString()}
	}
	if _, err := e.svc.CreateCheckout(ctx, req(0)); apperr.ReasonOf(err) != domain.ReasonNothingDue {
		t.Fatalf("no debt: %v", err)
	}
	e.led.payable, e.led.receivable = 1_000, 13_000 // RM 120 of debt
	for _, bad := range []int64{500, 12_001} {
		if _, err := e.svc.CreateCheckout(ctx, req(bad)); apperr.ReasonOf(err) != domain.ReasonDebtAmount {
			t.Fatalf("%d: %v", bad, err)
		}
	}
	whole, err := e.svc.CreateCheckout(ctx, req(0))
	if err != nil || whole.Amount != 12_000 || whole.Purpose != domain.PurposeDriverDebt {
		t.Fatalf("whole debt: %+v %v", whole, err)
	}
	r := req(3_000)
	c, err := e.svc.CreateCheckout(ctx, r)
	if err != nil || c.Amount != 3_000 {
		t.Fatalf("part: %+v %v", c, err)
	}
	if again, err := e.svc.CreateCheckout(ctx, r); err != nil || again.ID != c.ID {
		t.Fatalf("replay: %+v %v", again, err)
	}
	if again, err := e.svc.CreateCheckout(ctx, req(3_000)); err != nil || again.ID != c.ID {
		t.Fatalf("the open page again, not a second one to pay: %+v %v", again, err)
	}
	same := req(4_000)
	ids := make(chan string, 2)
	for range 2 { // one request sent twice at once
		go func() {
			c, err := e.svc.CreateCheckout(ctx, same)
			if err != nil {
				t.Error(err)
				ids <- ""
				return
			}
			ids <- c.ID
		}()
	}
	if a, b := <-ids, <-ids; a != b {
		t.Fatalf("two checkouts for one request: %s %s", a, b)
	}
	e.payOnPage(t, c, "", "pay") // DuitNow-style: no bank chosen
	got, err := e.svc.GetCheckout(ctx, c.ID)
	if err != nil || got.State != domain.CheckoutPaid {
		t.Fatalf("paid: %+v %v", got, err)
	}
	if _, err := e.svc.GetCheckout(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := e.svc.SweepCheckouts(ctx); err != nil || n != 0 {
		t.Fatalf("sweep after paid: %d %v", n, err)
	}
	if count(t, e.pool, "rh.payments.v1.DriverDebtPaid") != 1 {
		t.Fatal("DriverDebtPaid once")
	}
	ins, err := store.Instructions(ctx, e.pool, "", c.ID, 5)
	if err != nil || len(ins) != 1 || ins[0].LedgerRef != "debt:"+c.ID+":paid" || ins[0].PartyType != "DRIVER" {
		t.Fatalf("instruction: %+v %v", ins, err)
	}
	// A rider's token cannot open a driver's checkout.
	if _, err := e.svc.CreateCheckout(withUser(ctx, drv, "rider"), req(0)); apperr.KindOf(err) != apperr.PermissionDenied {
		t.Fatalf("wrong role: %v", err)
	}
}
