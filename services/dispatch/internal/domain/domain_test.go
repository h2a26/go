package domain

import (
	"testing"
	"time"

	"github.com/h2a26/go/services/dispatch/internal/geo"
)

var t0 = time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)

// FSD §7: an offer delivered 6 s after creation shows 14 s, because the hard cap (20 s
// from creation) is sooner than the 15 s countdown.
func TestOfferTimesFSDExample(t *testing.T) {
	p := DefaultParams()
	hardCap, expires := p.NewOfferTimes(t0)
	if !hardCap.Equal(t0.Add(20*time.Second)) || !expires.Equal(hardCap) {
		t.Fatalf("new offer: %v %v", hardCap, expires)
	}
	delivered := t0.Add(6 * time.Second)
	e := p.ExpiresAfterDelivery(delivered, hardCap)
	if got := Remaining(e, delivered); got != 14*time.Second {
		t.Fatalf("remaining at delivery = %v, want 14s", got)
	}
	// Delivered quickly: the countdown decides.
	if e := p.ExpiresAfterDelivery(t0.Add(time.Second), hardCap); !e.Equal(t0.Add(16 * time.Second)) {
		t.Fatalf("fast delivery expires %v", e)
	}
	// Grace: honoured up to expiry + 2 s, not a millisecond later.
	if !p.AcceptableAt(e, e.Add(2*time.Second)) || p.AcceptableAt(e, e.Add(2*time.Second+time.Millisecond)) {
		t.Fatal("grace boundary")
	}
	if Remaining(e, e.Add(time.Second)) != 0 {
		t.Fatal("remaining after expiry must be 0")
	}
}

func TestHeadingPenaltyAndIdleBonus(t *testing.T) {
	p := DefaultParams()
	pickup := geo.FromDeg(3.1390, 101.6869)
	south := geo.FromDeg(3.1300, 101.6869) // ~1 km south: the pickup is due north (0°)
	if got := p.HeadingPenalty(Candidate{Position: south, HeadingDeg: 0}, pickup); got > 0.01 {
		t.Fatalf("heading straight at the pickup: %v", got)
	}
	if got := p.HeadingPenalty(Candidate{Position: south, HeadingDeg: 180}, pickup); got < 29.9 {
		t.Fatalf("heading directly away: %v", got)
	}
	if got := p.HeadingPenalty(Candidate{Position: south, HeadingDeg: 90}, pickup); got < 14.9 || got > 15.1 {
		t.Fatalf("heading across: %v", got)
	}
	near := geo.FromDeg(3.1385, 101.6869) // ~55 m
	if got := p.HeadingPenalty(Candidate{Position: near, HeadingDeg: 180}, pickup); got != 0 {
		t.Fatalf("within 150 m: %v", got)
	}
	if got := p.IdleBonus(t0.Add(-3*time.Minute), t0); got != 30 {
		t.Fatalf("3 idle minutes: %v", got)
	}
	if got := p.IdleBonus(t0.Add(-time.Hour), t0); got != 120 {
		t.Fatalf("cap: %v", got)
	}
	if got := p.IdleBonus(time.Time{}, t0); got != 0 {
		t.Fatalf("unknown: %v", got)
	}
}

func TestRank(t *testing.T) {
	p := DefaultParams()
	pickup := geo.FromDeg(3.1390, 101.6869)
	j := Job{Tier: "car", Pickup: pickup, Excluded: []string{"x"}}
	cs := []Candidate{
		{DriverID: "far", Position: geo.FromDeg(3.1300, 101.6869)},
		{DriverID: "near", Position: geo.FromDeg(3.1380, 101.6869)},
		{DriverID: "idle", Position: geo.FromDeg(3.1350, 101.6869), AvailableSince: t0.Add(-10 * time.Minute)},
		{DriverID: "x", Position: pickup},
		{DriverID: "offered", Position: pickup},
		{DriverID: "toofar", Position: geo.FromDeg(3.2000, 101.6869)},
		{DriverID: "tie", Position: geo.FromDeg(3.1380, 101.6869)},
	}
	etas := []int{300, 60, 200, 0, 0, 13 * 60, 60}
	ranked := p.Rank(j, cs, etas, map[string]bool{"offered": true}, nil, t0)
	var order []string
	for _, s := range ranked {
		order = append(order, s.DriverID+":"+s.Filtered)
	}
	// Scores: near 60, tie 60 (driver ID breaks it), idle 200 − 100 bonus = 100, far 300;
	// the filtered follow by driver ID.
	want := []string{"near:", "tie:", "idle:", "far:", "offered:ALREADY_OFFERED", "toofar:ETA_TOO_LONG", "x:EXCLUDED"}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order = %v, want %v", order, want)
		}
	}
	if e := Eligible(ranked); len(e) != 4 {
		t.Fatalf("eligible = %d", len(e))
	}
	// DSP-BR-06: a blocked driver is filtered and stays in the log.
	for _, s := range p.Rank(j, cs, etas, nil, map[string]bool{"near": true}, t0) {
		if s.DriverID == "near" && s.Filtered != FilterBlocked {
			t.Fatalf("blocked driver ranked: %+v", s)
		}
	}
	if p.MaxETA("car_xl") != 15*time.Minute || p.MaxETA("car") != 12*time.Minute {
		t.Fatal("DSP-P-02")
	}
	// 1 km straight line at 25 km/h with the 1.3 road factor: 187 s.
	if got := p.EstimateETAS(1000); got != 187 {
		t.Fatalf("estimate = %d", got)
	}
}

func TestJobOrder(t *testing.T) {
	a := Job{ID: "a", RequestedAt: t0}
	b := Job{ID: "b", RequestedAt: t0.Add(-time.Second)}
	c := Job{ID: "c", RequestedAt: t0, Priority: true}
	if !c.Before(b) || !b.Before(a) || a.Before(b) {
		t.Fatal("priority first, then oldest")
	}
}
