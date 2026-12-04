package engine

import "time"

// Params are dispatch and behaviour knobs. Dispatch values mirror the dispatch FSD
// parameters they stand in for; behaviour values are assumptions until launch data.
type Params struct {
	Candidates      int           // DSP-P-01: candidates ranked per request
	SearchRadiusM   float64       // first search radius
	MaxRadiusM      float64       // DSP-P-03: widened radius when the first finds nobody
	MaxPickupETA    time.Duration // DSP-P-02: candidates further away are not offered
	OfferTimeout    time.Duration // driver has 15 s from delivery (DSP-BR-03)
	RetryEvery      time.Duration // re-search when no candidate
	RoadFactor      float64       // straight line → road distance for ranking
	RankSpeedMps    float64       // speed used for ranking ETAs (before the hour factor)
	IdleBonusPerMin float64       // DSP-P-04-like: seconds of ETA forgiven per idle minute
	IdleBonusCapS   float64

	AcceptBase        float64       // acceptance at a short pickup
	AcceptPerMin      float64       // acceptance lost per minute of pickup ETA beyond 3
	MissRate          float64       // offers never seen (from S-01 wake-up results)
	ResponseMedian    time.Duration // driver decision time
	CancelAfterAccept float64       // share of accepted trips the driver cancels
	PatienceMedian    time.Duration // rider gives up while searching
	BoardingDwell     time.Duration
	PingAvailable     time.Duration // capacity model A5
	PingOnTrip        time.Duration
	GPSNoiseM         float64
}

// DefaultParams returns the starting values for S-04 sweeps.
func DefaultParams() Params {
	return Params{
		Candidates: 20, SearchRadiusM: 3000, MaxRadiusM: 6000, MaxPickupETA: 12 * time.Minute, OfferTimeout: 15 * time.Second, RetryEvery: 5 * time.Second,
		RoadFactor: 1.3, RankSpeedMps: 25 / 3.6, IdleBonusPerMin: 10, IdleBonusCapS: 120,
		AcceptBase: 0.85, AcceptPerMin: 0.04, MissRate: 0.05, ResponseMedian: 4 * time.Second, CancelAfterAccept: 0.03,
		PatienceMedian: 3 * time.Minute, BoardingDwell: 60 * time.Second,
		PingAvailable: 4 * time.Second, PingOnTrip: 2 * time.Second, GPSNoiseM: 5,
	}
}
