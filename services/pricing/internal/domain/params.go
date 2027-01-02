// Package domain holds pricing's rules, free of Valkey, Postgres and Kafka: the fare
// formula (FSD §1), upfront quotes and ranges (PRC-FR-04), final fares (TSD §5.5), the
// surge step (§5.4), promo discounts (PRC-BR-11) and the parameter sets they read.
// Amounts are int64 sen; a multiplier is an int in tenths (12 = 1.2×), so no float ever
// touches money.
package domain

import (
	"fmt"
	"maps"
	"time"
)

// FareRule is one city and tier's fare table (PRC-P-02..04, 07, 10, 11).
type FareRule struct {
	BaseMinor       int64
	PerKmMinor      int64
	PerMinMinor     int64
	MinimumMinor    int64
	BookingFeeMinor int64
	CommissionBP    int32 // basis points of the surged fare
	CancelFeeMinor  int64
	NoShowFeeMinor  int64
	WaitPerMinMinor int64
	SurgeCapX10     int // PRC-P-07
}

// CurvePoint is a point of the piecewise-linear surge curve: demand/supply ratio →
// multiplier in tenths.
type CurvePoint struct {
	Ratio float64
	X10   int
}

// City is a city's service-area-wide parameters.
type City struct {
	Tiers           []string // quoted in this order
	EmergencyCapX10 int      // PRC-P-08
	SurgeWindow     time.Duration
	TopupRatio      float64 // PRC-P-12
	QuoteWeight     float64 // PRC-P-13
	NoDriverWeight  float64 // PRC-P-14
	DeviationRatio  float64 // PRC-P-16
	Curve           []CurvePoint
	// Surcharges by maps zone ID (PRC-P-09): airport and special zones.
	Surcharges map[string]int64
}

// Params is one versioned parameter set (PRC-FR-09). A fare change and its surge curve
// activate together, so both live here; FinalizeFare reads the version a quote recorded.
type Params struct {
	Version         string
	QuoteTTL        time.Duration // PRC-P-01
	SurgeEvery      time.Duration // PRC-P-05
	RangeConfidence float64       // PRC-P-15
	MatchConfidence float64       // PRC-P-17
	ShortTripRatio  float64       // PRC-BR-03: 0.7
	Cities          map[string]City
	Rules           map[string]FareRule // key city + "/" + tier
}

// Rule returns the fare table of a city and tier.
func (p Params) Rule(city, tier string) (FareRule, bool) {
	r, ok := p.Rules[city+"/"+tier]
	return r, ok
}

// City returns a city's parameters.
func (p Params) City(code string) (City, bool) {
	c, ok := p.Cities[code]
	return c, ok
}

// Illustrative values from FSD §4; the parameter store (conventions §7) replaces this
// table. Changing a value means a new version, never an edit, or FinalizeFare stops being
// reproducible for quotes already given.
var versions = map[string]Params{
	launch: {
		Version:         launch,
		QuoteTTL:        10 * time.Minute,
		SurgeEvery:      time.Minute,
		RangeConfidence: 0.6,
		MatchConfidence: 0.7,
		ShortTripRatio:  0.7,
		Cities: map[string]City{"KUL": {
			Tiers:           []string{"car", "car_plus", "car_xl"},
			EmergencyCapX10: 10,
			SurgeWindow:     5 * time.Minute,
			TopupRatio:      1.5,
			QuoteWeight:     0.3,
			NoDriverWeight:  1.0,
			DeviationRatio:  1.2,
			Curve:           []CurvePoint{{0, 10}, {1.0, 10}, {2.0, 13}, {3.0, 16}, {4.0, 20}},
			Surcharges:      map[string]int64{"KUL-KLIA": 400},
		}},
		Rules: map[string]FareRule{
			"KUL/car": {BaseMinor: 200, PerKmMinor: 65, PerMinMinor: 20, MinimumMinor: 500, BookingFeeMinor: 100,
				CommissionBP: 2000, CancelFeeMinor: 500, NoShowFeeMinor: 500, WaitPerMinMinor: 30, SurgeCapX10: 20},
			"KUL/car_plus": {BaseMinor: 250, PerKmMinor: 80, PerMinMinor: 25, MinimumMinor: 650, BookingFeeMinor: 100,
				CommissionBP: 2000, CancelFeeMinor: 600, NoShowFeeMinor: 600, WaitPerMinMinor: 38, SurgeCapX10: 20},
			"KUL/car_xl": {BaseMinor: 300, PerKmMinor: 95, PerMinMinor: 30, MinimumMinor: 800, BookingFeeMinor: 100,
				CommissionBP: 2000, CancelFeeMinor: 700, NoShowFeeMinor: 700, WaitPerMinMinor: 45, SurgeCapX10: 20},
		},
	},
}

// Current is the parameter version new quotes use; launch is the one before it.
const (
	Current = "KUL-2027-01-01"
	launch  = "KUL-2026-12-01"
)

// Since 2027-01-01 cancelling, not being there and waiting cost the same in Plus as in Just
// Go (PRC-P-02a, decided by the owner); only its fare differs.
func init() {
	p := versions[launch]
	p.Version, p.Rules = Current, maps.Clone(p.Rules)
	plus, car := p.Rules["KUL/car_plus"], p.Rules["KUL/car"]
	plus.CancelFeeMinor, plus.NoShowFeeMinor, plus.WaitPerMinMinor = car.CancelFeeMinor, car.NoShowFeeMinor, car.WaitPerMinMinor
	p.Rules["KUL/car_plus"] = plus
	versions[Current] = p
}

// DefaultParams returns the current parameter set.
func DefaultParams() Params { return versions[Current] }

// ParamsVersion returns a stored parameter set by version, for FinalizeFare and disputes.
func ParamsVersion(v string) (Params, error) {
	p, ok := versions[v]
	if !ok {
		return Params{}, fmt.Errorf("pricing: unknown parameter version %q", v)
	}
	return p, nil
}

// Validate refuses a set that could misprice (ADR-0018: an invalid set never becomes
// active): every quoted tier needs a fare table, commission is at most 100 %, surge
// caps and the curve are sane, and confidences are fractions.
func (p Params) Validate() error {
	if p.QuoteTTL <= 0 || p.SurgeEvery <= 0 {
		return fmt.Errorf("QuoteTTL and SurgeEvery must be positive")
	}
	for _, f := range []float64{p.RangeConfidence, p.MatchConfidence, p.ShortTripRatio} {
		if f < 0 || f > 1 {
			return fmt.Errorf("RangeConfidence, MatchConfidence and ShortTripRatio are fractions in [0, 1]")
		}
	}
	if len(p.Cities) == 0 {
		return fmt.Errorf("no cities")
	}
	for code, c := range p.Cities {
		if len(c.Tiers) == 0 {
			return fmt.Errorf("city %s quotes no tiers", code)
		}
		for _, tier := range c.Tiers {
			if _, ok := p.Rule(code, tier); !ok {
				return fmt.Errorf("city %s quotes %s with no fare table %s/%s", code, tier, code, tier)
			}
		}
		if c.EmergencyCapX10 < 10 || c.TopupRatio < 1 {
			return fmt.Errorf("city %s: EmergencyCapX10 must be at least 10 (1.0×) and TopupRatio at least 1", code)
		}
		for i, pt := range c.Curve {
			if pt.X10 < 10 || (i > 0 && (pt.Ratio <= c.Curve[i-1].Ratio || pt.X10 < c.Curve[i-1].X10)) {
				return fmt.Errorf("city %s: the surge curve must rise from 1.0× with increasing ratios", code)
			}
		}
	}
	for key, r := range p.Rules {
		if r.CommissionBP > 10_000 {
			return fmt.Errorf("%s: CommissionBP above 10000 (100 %%)", key)
		}
		if r.SurgeCapX10 < 10 {
			return fmt.Errorf("%s: SurgeCapX10 must be at least 10 (1.0×)", key)
		}
		if r.MinimumMinor <= 0 {
			return fmt.Errorf("%s: MinimumMinor must be positive", key)
		}
	}
	return nil
}
