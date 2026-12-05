// Package domain is dispatch's rules: who may be offered a job, in what order (DSP-BR-02),
// and when an offer and a search end (DSP-BR-03, TRP-BR-08). No I/O.
package domain

import (
	"errors"
	"time"
)

// Params are the dispatch parameters (dispatch FSD §5), one set per city until the
// parameter store exists (conventions §7).
type Params struct {
	Version int32

	Candidates int // DSP-P-01: drivers asked of location per search
	// DSP-P-02: longest pickup ETA offered, per tier; DefaultMaxPickupETA otherwise.
	MaxPickupETA        map[string]time.Duration
	DefaultMaxPickupETA time.Duration
	MaxRadiusM          int // DSP-P-03

	// DSP-P-04 score weights: seconds added for a driver heading directly away from the
	// pickup, and seconds forgiven per idle minute up to a cap.
	HeadingPenaltyS  float64
	IdleBonusPerMinS float64
	IdleBonusCapS    float64

	Countdown         time.Duration // DSP-P-05: from delivery to the device
	HardCap           time.Duration // DSP-P-06: from creation
	Grace             time.Duration // DSP-P-07: accept honoured this long after expiry
	TimeoutsToOffline int           // DSP-P-08: consecutive timeouts before auto-offline
	// LockTTL bounds the driver's offered lock in valkey-geo: hard cap + grace + margin.
	LockTTL time.Duration

	SearchTimeout time.Duration // TRP-P-06: a round gives up after this (TRP-BR-08)
	// DSP-FR-05: search again after this many offers or this long, since supply moves.
	RefreshAfterOffers int
	RefreshAfter       time.Duration
	RetryEmpty         time.Duration // wait before searching again when nobody was eligible
	MaxPingAge         time.Duration // DSP-FR-02
	// An offer still ACCEPTING this long after the accept is repaired from trip (TSD §5.3).
	RepairAccepting time.Duration

	// The straight-line ETA used while maps is not there (ADR-0002 D6): distance × road
	// factor at the city's speed.
	RoadFactor float64
	SpeedMps   float64
}

// DefaultParams are the FSD defaults, with the S-04 starting weights.
func DefaultParams() Params {
	return Params{
		Version:             1,
		Candidates:          20,
		MaxPickupETA:        map[string]time.Duration{"car_xl": 15 * time.Minute},
		DefaultMaxPickupETA: 12 * time.Minute,
		MaxRadiusM:          6000,
		HeadingPenaltyS:     30,
		IdleBonusPerMinS:    10,
		IdleBonusCapS:       120,
		Countdown:           15 * time.Second,
		HardCap:             20 * time.Second,
		Grace:               2 * time.Second,
		TimeoutsToOffline:   3,
		LockTTL:             25 * time.Second,
		SearchTimeout:       3 * time.Minute,
		RefreshAfterOffers:  3,
		RefreshAfter:        20 * time.Second,
		RetryEmpty:          5 * time.Second,
		MaxPingAge:          15 * time.Second,
		RepairAccepting:     10 * time.Second,
		RoadFactor:          1.3,
		SpeedMps:            25 / 3.6,
	}
}

// MaxETA is DSP-P-02 for a tier.
func (p Params) MaxETA(tier string) time.Duration {
	if d, ok := p.MaxPickupETA[tier]; ok {
		return d
	}
	return p.DefaultMaxPickupETA
}

// Validate refuses a set that would break offers (ADR-0018: an invalid set never
// becomes active).
func (p Params) Validate() error {
	switch {
	case p.Candidates <= 0 || p.MaxRadiusM <= 0:
		return errors.New("candidates and max radius must be positive")
	case p.Countdown <= 0 || p.Countdown > p.HardCap:
		return errors.New("countdown must be positive and at most the hard cap (DSP-P-05, DSP-P-06)")
	case p.LockTTL < p.HardCap+p.Grace:
		return errors.New("LockTTL must cover HardCap + Grace, or a driver could get two offers")
	case p.SearchTimeout <= 0 || p.DefaultMaxPickupETA <= 0:
		return errors.New("SearchTimeout and DefaultMaxPickupETA must be positive")
	case p.TimeoutsToOffline <= 0 || p.RefreshAfterOffers <= 0:
		return errors.New("TimeoutsToOffline and RefreshAfterOffers must be positive")
	case p.RoadFactor < 1 || p.SpeedMps <= 0:
		return errors.New("RoadFactor must be at least 1 and SpeedMps positive")
	}
	return nil
}
