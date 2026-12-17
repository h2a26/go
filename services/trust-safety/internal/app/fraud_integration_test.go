//go:build integration

package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/trust-safety/internal/domain"
	"github.com/h2a26/go/services/trust-safety/internal/store"
)

func check(t *testing.T, e *env, rider, device, riskContext string) string {
	t.Helper()
	d, _, err := e.svc.CheckRisk(context.Background(), domain.SubjectRider, rider, device, riskContext)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// riderFraud is the open FRAUD cases about a rider (no driver).
func riderFraud(t *testing.T, e *env, rider string) []store.Case {
	t.Helper()
	cs, err := store.ListCases(context.Background(), e.pool, false, 200)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.Case
	for _, c := range cs {
		if c.Kind == domain.KindFraud && c.RiderID == rider && c.DriverID == "" {
			out = append(out, c)
		}
	}
	return out
}

// SAF-BR-06: card-setup attempts per rider and per device: STEP_UP from the third, DENY with
// one P4 case from the sixth; the window ages them out.
func TestCardTesting(t *testing.T) {
	e := setup(t)
	rider, device := uuid.NewString(), "dev-"+uuid.NewString()
	want := []string{"ALLOW", "ALLOW", "STEP_UP", "STEP_UP", "STEP_UP", "DENY", "DENY"}
	for i, w := range want {
		if got := check(t, e, rider, device, domain.RiskAddCard); got != w {
			t.Fatalf("attempt %d: %s, want %s", i+1, got, w)
		}
	}
	cs := riderFraud(t, e, rider)
	if len(cs) != 1 || cs[0].Priority != 4 || cs[0].Signal != domain.SignalCards {
		t.Fatalf("cases %+v", cs)
	}
	// The device's count denies a fresh account on it too.
	if got := check(t, e, uuid.NewString(), device, domain.RiskAddCard); got != "DENY" {
		t.Fatalf("another rider on the device: %s", got)
	}
	e.clk.Advance(25 * time.Hour)
	if got := check(t, e, rider, device, domain.RiskAddCard); got != "ALLOW" {
		t.Fatalf("after the window: %s", got)
	}
}

// SAF-BR-16: a rider's refund requests: STEP_UP from the third, never DENY.
func TestRefundChecks(t *testing.T) {
	e := setup(t)
	rider := uuid.NewString()
	for i, w := range []string{"ALLOW", "ALLOW", "STEP_UP", "STEP_UP", "STEP_UP", "STEP_UP", "STEP_UP"} {
		if got := check(t, e, rider, "", domain.RiskRefund); got != w {
			t.Fatalf("request %d: %s, want %s", i+1, got, w)
		}
	}
	if len(riderFraud(t, e, rider)) != 0 {
		t.Fatal("refund requests opened a case")
	}
}

// SAF-BR-05: from the third rider account on a device (or the twentieth in a number range),
// the new rider's promos are blocked under one P4 case; an agent may clear a promo block but
// not a suspension.
func TestSignups(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	device, at := "dev-"+uuid.NewString(), e.clk.Now()
	promoFlags := func(rider string) []store.Flag {
		t.Helper()
		fs, err := store.OpenFlags(ctx, e.pool, domain.SubjectRider, rider, domain.ActionBlockPromo)
		if err != nil {
			t.Fatal(err)
		}
		return fs
	}
	riders := []string{uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()}
	for i, r := range riders {
		for range 2 { // a redelivery counts once
			if err := e.svc.AccountCreated(ctx, r, "RIDER", device, "601234", at); err != nil {
				t.Fatal(err)
			}
		}
		if n := len(promoFlags(r)); (i < 2 && n != 0) || (i >= 2 && n != 1) {
			t.Fatalf("rider %d: %d promo flags", i+1, n)
		}
	}
	if err := e.svc.AccountCreated(ctx, uuid.NewString(), "DRIVER", device, "601234", at); err != nil {
		t.Fatal(err)
	}
	f3, f4 := promoFlags(riders[2])[0], promoFlags(riders[3])[0]
	if f3.CaseID != f4.CaseID {
		t.Fatal("two cases for one device")
	}
	c := caseOf(t, e, f3.CaseID)
	if c.Priority != 4 || c.RiderID != "" || c.DriverID != "" || len(c.Signal) <= len(domain.SignalDeviceAccounts) {
		t.Fatalf("case %+v", c)
	}
	if count(t, e.pool, "rh.safety.v1.RiskFlagged") != 2 {
		t.Fatal("RiskFlagged not sent for pricing")
	}
	if _, err := e.svc.ClearFlag(staff("agent-1", domain.RoleAgent), f3.ID, "same family"); err != nil {
		t.Fatalf("an agent clearing a promo block: %v", err)
	}
	if len(promoFlags(riders[2])) != 0 {
		t.Fatal("not cleared")
	}

	// A number range: the 20th account in a day, on different devices.
	for i := range 20 {
		r := uuid.NewString()
		if err := e.svc.AccountCreated(ctx, r, "RIDER", "d-"+uuid.NewString(), "609999", at); err != nil {
			t.Fatal(err)
		}
		if n := len(promoFlags(r)); (i < 19 && n != 0) || (i == 19 && n != 1) {
			t.Fatalf("range account %d: %d flags", i+1, n)
		}
	}

	// A suspension stays lead-only.
	driver := uuid.NewString()
	if err := e.svc.MockLocation(ctx, driver); err != nil {
		t.Fatal(err)
	}
	fs, _ := store.OpenFlags(ctx, e.pool, domain.SubjectDriver, driver, domain.ActionSuspendDriver)
	if _, err := e.svc.ClearFlag(staff("agent-1", domain.RoleAgent), fs[0].ID, "x"); apperr.ReasonOf(err) != domain.ReasonLeadOnly {
		t.Fatalf("an agent cleared a suspension: %v", err)
	}
}
