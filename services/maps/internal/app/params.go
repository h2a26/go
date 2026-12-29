package app

import (
	"errors"
	"time"

	"github.com/h2a26/go/internal/mapmatch"
)

// Band is the stage-0 ETA correction for an hour of the week (maps TSD §5.3, ADR-0002 D4):
// a multiplier on Valhalla's free-flow duration, the p90 over p50 ratio, and the
// confidence that the actual duration lands within ±20% of p50.
type Band struct {
	Multiplier, P90Factor, Confidence float64
}

// Params are maps' tunables. They are code until the parameter store exists (maps TSD §8).
type Params struct {
	// Peak, Shoulder, OffPeak and Weekend are the stage-0 bands. Placeholders until spike
	// S-02 §3.4 fits them from test drives; their confidence below PRC-P-15 (0.6) makes
	// pricing quote a range at peak, as the TSD intends for launch.
	Peak, Shoulder, OffPeak, Weekend Band
	// RoadFactor turns straight-line distance into road distance in the fallback (TSD §6).
	RoadFactor float64
	// DefaultSpeedKmh is the fallback speed outside every city.
	DefaultSpeedKmh float64
	// MaxMatrix caps sources × targets (TSD §2).
	MaxMatrix int
	// Deadlines for Valhalla calls; past them Route and Matrix fall back.
	RouteTimeout, MatrixTimeout, MatchTimeout time.Duration
	// RouteCacheTTL keeps identical building-pair routes (TSD §5.1).
	RouteCacheTTL time.Duration
	// TurnsEnabled sends a route's turns to those who ask (TSD §5.8). Off until spike S-05's
	// drives pass, and the switch when an error in the map turns out dangerous.
	TurnsEnabled bool
	Match        mapmatch.Params
	// ETAModelVersion names the bands above in every answer.
	ETAModelVersion string
}

// DefaultParams returns the launch values.
func DefaultParams() Params {
	return Params{
		Peak:            Band{Multiplier: 1.35, P90Factor: 1.6, Confidence: 0.5},
		Shoulder:        Band{Multiplier: 1.15, P90Factor: 1.45, Confidence: 0.65},
		OffPeak:         Band{Multiplier: 1.0, P90Factor: 1.3, Confidence: 0.75},
		Weekend:         Band{Multiplier: 1.05, P90Factor: 1.35, Confidence: 0.7},
		RoadFactor:      1.3,
		DefaultSpeedKmh: 25,
		MaxMatrix:       50,
		RouteTimeout:    800 * time.Millisecond,
		MatrixTimeout:   500 * time.Millisecond,
		MatchTimeout:    10 * time.Second,
		RouteCacheTTL:   2 * time.Minute,
		Match:           mapmatch.DefaultParams(),
		ETAModelVersion: "stage0-placeholder-1",
	}
}

// myt is Malaysia time, for the hour bands; every city is in it.
var myt = time.FixedZone("MYT", 8*3600)

// band picks the band for a departure time: weekday 07–10 and 17–20 are peak, the hour
// either side shoulder.
func (p Params) band(t time.Time) Band {
	l := t.In(myt)
	if wd := l.Weekday(); wd == time.Saturday || wd == time.Sunday {
		return p.Weekend
	}
	switch h := l.Hour(); {
	case h >= 7 && h < 10, h >= 17 && h < 20:
		return p.Peak
	case h == 6 || h == 10 || h == 16 || h == 20:
		return p.Shoulder
	}
	return p.OffPeak
}

// Validate refuses a set that would break routing (ADR-0018).
func (p Params) Validate() error {
	for _, b := range []Band{p.Peak, p.Shoulder, p.OffPeak, p.Weekend} {
		if b.Multiplier <= 0 || b.P90Factor < 1 || b.Confidence > 1 {
			return errors.New("bands need a positive multiplier, P90Factor at least 1 and a confidence in [0, 1]")
		}
	}
	if p.RoadFactor < 1 || p.DefaultSpeedKmh <= 0 || p.MaxMatrix <= 0 ||
		p.RouteTimeout <= 0 || p.MatrixTimeout <= 0 || p.MatchTimeout <= 0 {
		return errors.New("RoadFactor at least 1; speed, matrix size and timeouts positive")
	}
	return nil
}
