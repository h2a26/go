package domain

import (
	"strings"
	"testing"
	"time"
)

// Exceptions to the waiting times: by city, by type and by pickup zone; the first that fits counts.
func TestWaitingTimes(t *testing.T) {
	p := DefaultParams()
	kul := Quote{City: "KUL", Tier: "car"}
	airport := Quote{City: "KUL", Tier: "car", PickupZones: []string{"KUL-CENTRAL", "KUL-KLIA"}}
	for _, q := range []Quote{kul, airport} {
		if grace, noShow := p.WaitingTimes(q); grace != 3*time.Minute || noShow != 5*time.Minute {
			t.Fatalf("3 minutes everywhere, airports included: %v %v", grace, noShow)
		}
	}
	p.WaitingRules = []WaitingRule{
		{Zones: []string{"KUL-KLIA", "PEN-BLP"}, Grace: 10 * time.Minute, NoShow: 15 * time.Minute},
		{City: "KUL", Tier: "car_plus", Grace: 4 * time.Minute, NoShow: 6 * time.Minute},
		{City: "JHB", Grace: 2 * time.Minute, NoShow: 5 * time.Minute},
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		q    Quote
		want time.Duration
	}{
		"no exception fits":             {kul, 3 * time.Minute},
		"from the airport":              {airport, 10 * time.Minute},
		"a type in its city":            {Quote{City: "KUL", Tier: "car_plus"}, 4 * time.Minute},
		"the same type elsewhere":       {Quote{City: "PEN", Tier: "car_plus"}, 3 * time.Minute},
		"a whole city":                  {Quote{City: "JHB", Tier: "car_plus"}, 2 * time.Minute},
		"two fit: the first one counts": {Quote{City: "KUL", Tier: "car_plus", PickupZones: []string{"KUL-KLIA"}}, 10 * time.Minute},
	} {
		if grace, _ := p.WaitingTimes(c.q); grace != c.want {
			t.Errorf("%s: %v", name, grace)
		}
	}
	// The no-show time of an exception is the one the driver gets.
	tr := Trip{State: DriverArrived, Quote: airport, DriverID: "d1", WaitingStartedAt: t0}
	if _, err := tr.CancelByDriver("d1", ReasonNoShow, 500, p, t0.Add(14*time.Minute)); err == nil {
		t.Error("a no-show before the 15 minutes of the airport")
	}
	if _, err := tr.CancelByDriver("d1", ReasonNoShow, 500, p, t0.Add(15*time.Minute)); err != nil {
		t.Error(err)
	}
}

// A slip of the pen must not reach a rider: it is refused before anyone can approve it.
func TestWaitingTimesThatMakeNoSense(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*Params)
		says   string
	}{
		"3 without a unit":                     {func(p *Params) { p.WaitingGrace = 3 }, "whole seconds"},
		"negative":                             {func(p *Params) { p.WaitingGrace = -time.Minute }, "between 0 and 1 hour"},
		"a day":                                {func(p *Params) { p.NoShowWait = 24 * time.Hour }, "between 0 and 1 hour"},
		"the driver may leave while it's free": {func(p *Params) { p.WaitingGrace = 10 * time.Minute }, "must not be before the free waiting ends"},
		"leaving at once":                      {func(p *Params) { p.WaitingGrace, p.NoShowWait = 0, 0 }, "more than 0"},
		"free cancelling for a day":            {func(p *Params) { p.FreeCancelWindow = 24 * time.Hour }, "FreeCancelWindow"},
		"an exception for everyone": {func(p *Params) {
			p.WaitingRules = []WaitingRule{{Grace: time.Minute, NoShow: 5 * time.Minute}}
		}, "name a City"},
		"an exception without its times": {func(p *Params) { p.WaitingRules = []WaitingRule{{Tier: "car_plus"}} }, "WaitingRules[0]"},
	} {
		p := DefaultParams()
		c.change(&p)
		if err := p.Validate(); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
