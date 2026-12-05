package domain_test

import (
	"testing"

	"github.com/h2a26/go/internal/params"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

// The code defaults seed version 1 of the set (ADR-0018), so they must pass validation
// or the service refuses to start.
func TestDefaultParamsAreValid(t *testing.T) {
	if err := params.Validator(domain.Params.Validate)(domain.DefaultParams()); err != nil {
		t.Fatal(err)
	}
}
