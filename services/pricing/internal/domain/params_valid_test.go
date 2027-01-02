package domain_test

import (
	"testing"

	"github.com/h2a26/go/internal/params"
	"github.com/h2a26/go/services/pricing/internal/domain"
)

// The code defaults seed version 1 of the set (ADR-0018), so they must pass validation
// or the service refuses to start.
func TestDefaultParamsAreValid(t *testing.T) {
	if err := params.Validator(domain.Params.Validate)(domain.DefaultParams()); err != nil {
		t.Fatal(err)
	}
}

// Until drivers have ratings, Plus keeps its own fare and has Just Go's cancelling,
// no-show and waiting fees (decision S5, PRC-P-02a).
func TestPlusHasJustGosFees(t *testing.T) {
	p := domain.DefaultParams()
	plus, car := p.Rules["KUL/car_plus"], p.Rules["KUL/car"]
	if plus.CancelFeeMinor != car.CancelFeeMinor || plus.NoShowFeeMinor != car.NoShowFeeMinor ||
		plus.WaitPerMinMinor != car.WaitPerMinMinor || car.CancelFeeMinor != 500 {
		t.Fatalf("plus %+v\njust go %+v", plus, car)
	}
	if plus.BaseMinor != 250 || plus.PerKmMinor != 80 || plus.MinimumMinor != 650 {
		t.Fatalf("the Plus fare changed: %+v", plus)
	}
}
