package domain

// Toll is a toll charge: a plaza pair and its amount at the time it applies.
type Toll struct {
	Entry, Exit string
	AmountMinor int64
}

// Snapshot is what FinalizeFare reads from the signed quote.
type Snapshot struct {
	City, Tier       string
	DistanceM        int
	DurationS        int // quoted (p50)
	DurationP90S     int // a range's high bound was priced at this duration
	SurgeX10         int
	IsRange          bool
	Lines, Low       Lines // the high bound, and for a range the low bound
	PlannedTolls     []Toll
	Promo            *Promo
	ReservedDiscount int64
}

// Actuals come from the map-matched trace (maps.MatchTrace). Present is false when there
// is no matched trace at all. Toll crossings carry the rate in force when crossed.
type Actuals struct {
	Present    bool
	DistanceM  int
	DurationS  int
	Confidence float64
	Crossings  []Toll
}

// DriverLines are the driver's side of a final fare.
type DriverLines struct {
	Fare, Tolls, Waiting, Topup, Commission int64
	UnreimbursedTolls                       int64 // paid by the driver, not charged (PRC-BR-09)
}

// Net is what the driver earns: fare + tolls + waiting + top-up − commission.
func (d DriverLines) Net() int64 { return d.Fare + d.Tolls + d.Waiting + d.Topup - d.Commission }

// Breakdown is a final fare. Its lines map 1:1 to ledger posting templates.
type Breakdown struct {
	Rider  Lines
	Driver DriverLines
	Flags  []string
}

// Final-fare flags.
const (
	FlagLowMatchConfidence = "LOW_MATCH_CONFIDENCE"
	FlagRangeClamped       = "RANGE_CLAMPED"
	FlagShortTrip          = "SHORT_TRIP"
	FlagUnplannedToll      = "UNPLANNED_TOLL"
	FlagDriverTopup        = "DRIVER_TOPUP"
)

// Finalize computes the final fare (TSD §5.5). It is a pure function of its inputs: the
// same snapshot, actuals, waiting time and parameter set always give the same breakdown.
// rule must be the snapshot's city and tier at the snapshot's parameter version.
func Finalize(p Params, city City, rule FareRule, s Snapshot, a Actuals, billableWaitingS int) Breakdown {
	var b Breakdown
	flag := func(f string) { b.Flags = append(b.Flags, f) }

	// 1. Low confidence: the upfront fare (high bound) stands; no recomputation, no top-up.
	lowConf := !a.Present || a.Confidence < p.MatchConfidence
	if lowConf {
		flag(FlagLowMatchConfidence)
	}
	// 2. Base: the upfront lines.
	l := s.Lines
	if !lowConf {
		act := fareLines(rule, a.DistanceM, a.DurationS, s.SurgeX10)
		withFare := func(f Lines) {
			l.Base, l.Distance, l.Time, l.MinimumAdj, l.Surge = f.Base, f.Distance, f.Time, f.MinimumAdj, f.Surge
		}
		// 3. Range: actuals, clamped to [low, high].
		if s.IsRange {
			switch {
			case act.Surged() > s.Lines.Surged():
				flag(FlagRangeClamped)
			case act.Surged() < s.Low.Surged():
				withFare(s.Low)
				flag(FlagRangeClamped)
			default:
				withFare(act)
			}
		}
		// 4. Short trip: actuals, with the upfront fare as the ceiling (PRC-BR-03).
		if float64(a.DistanceM) < p.ShortTripRatio*float64(s.DistanceM) && act.Surged() < l.Surged() {
			withFare(act)
			flag(FlagShortTrip)
		}
	}
	// 5. Destination changes arrive with RequoteForChange (not built).

	// 6. Tolls: the rider pays crossings on the planned route, at cost; others are the driver's.
	if !lowConf {
		planned := map[[2]string]int{}
		for _, t := range s.PlannedTolls {
			planned[[2]string{t.Entry, t.Exit}]++
		}
		l.Tolls = 0
		for _, c := range a.Crossings {
			k := [2]string{c.Entry, c.Exit}
			if planned[k] > 0 {
				planned[k]--
				l.Tolls += c.AmountMinor
			} else {
				b.Driver.UnreimbursedTolls += c.AmountMinor
			}
		}
		if b.Driver.UnreimbursedTolls > 0 {
			flag(FlagUnplannedToll)
		}
	}
	// 7. Waiting, at the snapshot's parameter version (PRC-BR-10).
	l.Waiting = divRound(int64(max(billableWaitingS, 0))*rule.WaitPerMinMinor, 60)

	// 8. Driver top-up: the whole excess over the quoted duration once the ratio is crossed,
	// unless the route was much longer than quoted (driver deviation). A range already pays
	// up to its p90 duration, so that is its quoted duration here.
	quoted := s.DurationS
	if s.IsRange && s.DurationP90S > quoted {
		quoted = s.DurationP90S
	}
	if !lowConf && quoted > 0 && float64(a.DurationS) > city.TopupRatio*float64(quoted) &&
		float64(a.DistanceM) <= city.DeviationRatio*float64(s.DistanceM) {
		b.Driver.Topup = divRound(int64(a.DurationS-quoted)*rule.PerMinMinor, 60)
		flag(FlagDriverTopup)
	}
	// 9. Promo: recomputed on the final lines, never above the reserved discount.
	// 9a. Carried fees stay as quoted. 10. Round.
	l = settle(l, s.Promo, s.ReservedDiscount)

	b.Rider = l
	b.Driver.Fare = l.Surged()
	b.Driver.Tolls = l.Tolls
	b.Driver.Waiting = l.Waiting
	b.Driver.Commission = divRound(l.Surged()*int64(rule.CommissionBP), 10000)
	return b
}
