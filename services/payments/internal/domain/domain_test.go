package domain

import (
	"slices"
	"testing"
	"time"
)

func TestTransitions(t *testing.T) {
	for _, c := range []struct {
		from, to State
		ok       bool
	}{
		{Authorizing, Authorized, true}, {Authorized, Captured, true}, {Retrying, Unpaid, true}, {Unpaid, Settled, true},
		{Captured, Voided, false}, {Voided, Captured, false}, {Authorizing, Captured, false}, {Unpaid, Captured, false},
	} {
		if err := Transition(c.from, c.to); (err == nil) != c.ok {
			t.Errorf("%s → %s: %v", c.from, c.to, err)
		}
	}
}

func TestHoldRoundsUp(t *testing.T) {
	if h := DefaultParams().Hold(1801); h != 2162 {
		t.Fatal(h)
	}
}

// PAY-BR-09: cash stops above RM 100 at once; online stops after 3 days above it, and a
// repayment below the limit lifts both.
func TestDebtStatus(t *testing.T) {
	p := DefaultParams()
	p.Ref = "payments@/v2"
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	d, changed := p.Evaluate(NoDebt, 0, 9_000, t0)
	if changed || !d.CashAllowed || d.NetDebt != 9_000 || d.ParamsVersion != "payments@/v2" {
		t.Fatalf("under the limit: %+v %v", d, changed)
	}
	d, changed = p.Evaluate(d, 500, 10_600, t0)
	if !changed || d.CashAllowed || d.OnlineBlocked || !d.OverLimitSince.Equal(t0) {
		t.Fatalf("over the limit: %+v %v", d, changed)
	}
	d, changed = p.Evaluate(d, 500, 10_700, t0.Add(71*time.Hour))
	if changed || d.OnlineBlocked || !d.OverLimitSince.Equal(t0) {
		t.Fatalf("still within PAY-P-06: %+v %v", d, changed)
	}
	d, changed = p.Evaluate(d, 500, 10_700, t0.Add(72*time.Hour))
	if !changed || !d.OnlineBlocked {
		t.Fatalf("after PAY-P-06: %+v %v", d, changed)
	}
	d, changed = p.Evaluate(d, 5_000, 10_700, t0.Add(73*time.Hour))
	if !changed || !d.CashAllowed || d.OnlineBlocked || !d.OverLimitSince.IsZero() {
		t.Fatalf("repaid: %+v %v", d, changed)
	}
}

func TestBlocking(t *testing.T) {
	p := DefaultParams()
	if b, _ := p.Blocking([]Item{{Kind: KindCarriedFee, Amount: 1_500}}); b {
		t.Fatal("carried fees under the limit block")
	}
	if b, amt := p.Blocking([]Item{{Kind: KindCarriedFee, Amount: 1_500}, {Kind: KindCarriedFee, Amount: 1_000}}); !b || amt != 2_500 {
		t.Fatal("carried fees over the limit do not block")
	}
	if b, amt := p.Blocking([]Item{{Kind: KindFailedCharge, Amount: 1_860}, {Kind: KindCarriedFee, Amount: 500}}); !b || amt != 1_860 {
		t.Fatalf("failed charge: %v %d", b, amt)
	}
}

func TestAllocateCarried(t *testing.T) {
	items := []Item{{TripID: "a", Amount: 500}, {TripID: "b", Amount: 300}}
	for _, tc := range []struct {
		amount, rest int64
		paid         []string
	}{
		{2_000, 1_200, []string{"a", "b"}},
		{600, 100, []string{"a"}},
		{400, 100, []string{"b"}}, // a does not fit whole; b does
		{200, 200, nil},
	} {
		paid, rest := AllocateCarried(tc.amount, items)
		var ids []string
		for _, p := range paid {
			ids = append(ids, p.TripID)
		}
		if rest != tc.rest || !slices.Equal(ids, tc.paid) {
			t.Fatalf("%d: paid %v rest %d", tc.amount, ids, rest)
		}
	}
}
