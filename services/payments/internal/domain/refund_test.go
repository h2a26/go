package domain_test

import (
	"testing"

	"github.com/h2a26/go/services/payments/internal/domain"
)

func TestRefundDestinations(t *testing.T) {
	p := domain.DefaultRefundParams()
	if d, err := p.Destination("kl", domain.KindCash, ""); err != nil || d != domain.DestVoucher {
		t.Fatalf("cash: %s %v", d, err)
	}
	if _, err := p.Destination("kl", domain.KindCash, domain.DestOriginal); err == nil {
		t.Fatal("a cash trip went back to a card")
	}
	if d, err := p.Destination("kl", domain.KindCash, domain.DestBank); err != nil || d != domain.DestBank {
		t.Fatalf("an agent's bank transfer for cash: %s %v", d, err)
	}
	if _, err := p.Destination("kl", domain.KindCard, domain.DestBank); err == nil {
		t.Fatal("a card refund went to a bank account")
	}
	p.Destinations.Cities = map[string]map[string][]string{"penang": {domain.KindCard: {domain.DestBank, domain.DestVoucher}}}
	if d, err := p.Destination("penang", domain.KindCard, ""); err != nil || d != domain.DestVoucher {
		t.Fatalf("bank transfer was chosen by default: %s %v", d, err)
	}
	if d, _ := p.Destination("kl", domain.KindCard, ""); d != domain.DestOriginal {
		t.Fatalf("a city's override leaked to another: %s", d)
	}
}

func TestRefundLimitsAndCatalog(t *testing.T) {
	p := domain.DefaultRefundParams()
	if !p.MayApprove([]string{"cs_l1"}, 2_000) || p.MayApprove([]string{"cs_l1"}, 2_001) ||
		!p.MayApprove([]string{"cs_l1", "finance"}, 1_000_000) || p.MayApprove([]string{"city_ops"}, 1) {
		t.Fatal("role limits")
	}
	next := domain.DefaultRefundParams()
	next.Reasons = next.Reasons[1:]
	if next.CheckChange(p) == nil {
		t.Fatal("a reason code was removed instead of retired")
	}
	next = domain.DefaultRefundParams()
	next.Reasons[0].Retired = true
	if next.CheckChange(p) != nil || next.Reasons[0].Offered(domain.AudienceRider) {
		t.Fatal("retiring a reason")
	}
	bad := domain.DefaultRefundParams()
	bad.Destinations.Default[domain.KindCash] = []string{domain.DestOriginal}
	if bad.Validate() == nil {
		t.Fatal("cash refunds to the original method were accepted")
	}
	bad = domain.DefaultRefundParams()
	bad.Reasons = append(bad.Reasons, bad.Reasons[0])
	if bad.Validate() == nil {
		t.Fatal("a duplicate reason code was accepted")
	}
	if p.CheckRoutes(func(n string) bool { return n == "devpsp" }) != nil || p.CheckRoutes(func(string) bool { return false }) == nil {
		t.Fatal("routes to unregistered adapters")
	}
}

func TestCommissionShare(t *testing.T) {
	for _, c := range []struct{ refund, comm, total, want int64 }{
		{1500, 400, 2000, 300}, {2000, 400, 2000, 400}, {1, 400, 2000, 0}, {1500, 0, 2000, 0}, {1500, 400, 0, 0},
	} {
		if got := domain.CommissionShare(c.refund, c.comm, c.total); got != c.want {
			t.Errorf("%+v: %d", c, got)
		}
	}
}

func TestDebtPayment(t *testing.T) {
	p := domain.CollectionParams{}
	for _, c := range []struct {
		debt, want, got int64
		ok              bool
	}{
		{12_000, 0, 12_000, true}, {12_000, 3_000, 3_000, true}, {12_000, 500, 0, false}, {12_000, 13_000, 0, false},
		{700, 0, 700, true}, {700, 700, 700, true}, {700, 300, 0, false}, {0, 0, 0, false}, {12_000, -5, 0, false},
	} {
		if got, ok := p.DebtPayment(c.debt, c.want); got != c.got || ok != c.ok {
			t.Errorf("debt %d want %d: %d %v", c.debt, c.want, got, ok)
		}
	}
}
