package domain

import (
	"testing"
	"time"
)

func TestParamsValidate(t *testing.T) {
	if err := DefaultParams().Validate(); err != nil {
		t.Fatalf("defaults: %v", err)
	}
	for name, change := range map[string]func(*Params){
		"no SOS ack":             func(p *Params) { p.SOSAck = 0 },
		"SOS ack over 5 minutes": func(p *Params) { p.SOSAck = 6 * time.Minute },
		"no PIN hours":           func(p *Params) { p.PinFrom = "" },
		"PIN hours not a time":   func(p *Params) { p.PinTo = "25:00" },
		"no share link expiry":   func(p *Params) { p.ShareLinkExpiry = 0 },
		"retention under a year": func(p *Params) { p.EvidenceRetention = 364 * 24 * time.Hour },
		"no hold review":         func(p *Params) { p.HoldReview = 0 },
		"P2 resolve before ack":  func(p *Params) { p.Targets[1].Resolve = p.Targets[1].Ack - time.Second },
		"P4 without ack":         func(p *Params) { p.Targets[3].Ack = 0 },
		"P1 without resolve":     func(p *Params) { p.Targets[0].Resolve = 0 },
	} {
		p := DefaultParams()
		change(&p)
		if p.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDue(t *testing.T) {
	p, at := DefaultParams(), time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	if ack, res := p.Due(1, at); ack != at.Add(p.SOSAck) || res != at.Add(p.Targets[0].Resolve) {
		t.Fatalf("P1: %v %v", ack, res)
	}
	if ack, _ := p.Due(9, at); ack != at.Add(p.Targets[3].Ack) {
		t.Fatalf("out of range priority is P4: %v", ack)
	}
	if !LeadOnlyResolve(1) || LeadOnlyResolve(2) {
		t.Fatal("only P1 is lead-only")
	}
}

func TestRiskRules(t *testing.T) {
	if err := DefaultRiskRules().Validate(); err != nil {
		t.Fatal(err)
	}
	r := DefaultRiskRules()
	r.CancelWindow = 120 * 24 * time.Hour // past SignalRetention: the purge would lose cancels
	if r.Validate() == nil {
		t.Fatal("a window past the signals' retention")
	}
}
