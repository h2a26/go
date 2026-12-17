package domain

import (
	"cmp"
	"math"
	"slices"
	"time"

	"github.com/h2a26/go/services/dispatch/internal/geo"
)

// Candidate is a driver location found near the pickup.
type Candidate struct {
	DriverID   string
	Position   geo.Point
	DistanceM  int
	HeadingDeg uint32
	StateVer   int64
	// When the driver became available; zero if unknown (no idle bonus).
	AvailableSince time.Time
}

// Filter reasons (DSP-FR-06).
const (
	FilterExcluded       = "EXCLUDED"        // the job excludes them (e.g. the driver who cancelled)
	FilterBlocked        = "BLOCKED"         // rider and driver blocked each other (DSP-BR-06)
	FilterAlreadyOffered = "ALREADY_OFFERED" // offered this job in this round already
	FilterETATooLong     = "ETA_TOO_LONG"    // DSP-P-02
)

// Scored is a candidate with its pickup ETA and score (DSP-BR-02), or why it was filtered.
type Scored struct {
	Candidate
	ETAS            int
	HeadingPenaltyS float64
	IdleBonusS      float64
	Score           float64
	Filtered        string
}

// EstimateETAS is the straight-line pickup ETA in seconds (ADR-0002 D6 fallback).
func (p Params) EstimateETAS(distanceM float64) int {
	return int(math.Round(distanceM * p.RoadFactor / p.SpeedMps))
}

// HeadingPenalty grows from 0 for a driver heading at the pickup to HeadingPenaltyS for
// one heading directly away (a U-turn). A driver within 150 m is not penalised: they
// are there.
func (p Params) HeadingPenalty(c Candidate, pickup geo.Point) float64 {
	if geo.DistanceM(c.Position, pickup) < 150 {
		return 0
	}
	diff := math.Abs(math.Mod(geo.BearingDeg(c.Position, pickup)-float64(c.HeadingDeg)+540, 360) - 180)
	return p.HeadingPenaltyS * (1 - math.Cos(diff*math.Pi/180)) / 2
}

// IdleBonus forgives IdleBonusPerMinS seconds per minute available, up to the cap.
func (p Params) IdleBonus(availableSince, now time.Time) float64 {
	if availableSince.IsZero() || !now.After(availableSince) {
		return 0
	}
	return math.Min(now.Sub(availableSince).Minutes()*p.IdleBonusPerMinS, p.IdleBonusCapS)
}

// Rank scores candidates for a job: score = pickup ETA + heading penalty − idle bonus,
// lowest first (DSP-BR-02). etas[i] is candidate i's pickup ETA in seconds. Filtered
// candidates follow the eligible ones, so the decision log keeps them. Ties break on
// driver ID, so a decision replays the same way. Only the inputs here count: no rider or
// driver attributes beyond position, heading and idle time (REG-12). blocked are the drivers
// the rider is blocked with (DSP-BR-06).
func (p Params) Rank(j Job, cs []Candidate, etas []int, offered, blocked map[string]bool, now time.Time) []Scored {
	excluded := make(map[string]bool, len(j.Excluded))
	for _, id := range j.Excluded {
		excluded[id] = true
	}
	maxETA := int(p.MaxETA(j.Tier).Seconds())
	out := make([]Scored, len(cs))
	for i, c := range cs {
		s := Scored{Candidate: c, ETAS: etas[i]}
		switch {
		case excluded[c.DriverID]:
			s.Filtered = FilterExcluded
		case blocked[c.DriverID]:
			s.Filtered = FilterBlocked
		case offered[c.DriverID]:
			s.Filtered = FilterAlreadyOffered
		case s.ETAS > maxETA:
			s.Filtered = FilterETATooLong
		default:
			s.HeadingPenaltyS = p.HeadingPenalty(c, j.Pickup)
			s.IdleBonusS = p.IdleBonus(c.AvailableSince, now)
			s.Score = float64(s.ETAS) + s.HeadingPenaltyS - s.IdleBonusS
		}
		out[i] = s
	}
	slices.SortStableFunc(out, func(a, b Scored) int {
		if (a.Filtered == "") != (b.Filtered == "") {
			if a.Filtered == "" {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.Score, b.Score), cmp.Compare(a.DriverID, b.DriverID))
	})
	return out
}

// Eligible returns the ranked candidates that may be offered, best first.
func Eligible(ranked []Scored) []Scored {
	i := slices.IndexFunc(ranked, func(s Scored) bool { return s.Filtered != "" })
	if i < 0 {
		return ranked
	}
	return ranked[:i]
}
