package domain_test

import (
	"testing"
	"time"

	"github.com/h2a26/go/internal/params"
	"github.com/h2a26/go/services/identity/internal/domain"
)

// The code defaults seed version 1 of the set (ADR-0018), so they must pass validation
// or the service refuses to start.
func TestDefaultParamsAreValid(t *testing.T) {
	if err := params.Validator(domain.Params.Validate)(domain.DefaultParams()); err != nil {
		t.Fatal(err)
	}
}

// A change that would let a revocation expire before the tokens it revokes is refused.
func TestParamsGuardRevocation(t *testing.T) {
	for name, change := range map[string]func(*domain.Params){
		"access ttl over the cap":     func(p *domain.Params) { p.AccessTTL = 2 * time.Hour },
		"grace shorter than the cap":  func(p *domain.Params) { p.IncidentGrace = 30 * time.Minute },
		"resend after the code dies":  func(p *domain.Params) { p.ResendAfter = p.OTPValidity },
		"no attempts":                 func(p *domain.Params) { p.OTPAttempts = 0 },
		"no devices":                  func(p *domain.Params) { p.MaxRiderDevices = 0 },
		"family shorter than a token": func(p *domain.Params) { p.FamilyLifetime = p.AccessTTL },
	} {
		p := domain.DefaultParams()
		change(&p)
		if p.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
