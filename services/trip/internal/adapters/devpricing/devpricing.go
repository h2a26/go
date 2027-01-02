// Package devpricing stands in for the pricing service on a laptop (ADR-0015): it
// accepts any quote ID and prices a fixed KLCC → KL Sentral ride, charges a flat
// cancellation fee, and finalises every fare at the upfront price plus waiting. It is
// wired only when ENV=local; main refuses it anywhere else.
package devpricing

import (
	"context"
	"hash/fnv"
	"time"

	"google.golang.org/protobuf/proto"

	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/services/trip/internal/app"
	"github.com/h2a26/go/services/trip/internal/domain"
)

// Pricing implements app.Quotes, app.Fees and app.Fares.
type Pricing struct {
	Clock clock.Clock
	// Regions spreads quotes over dispatch regions 0..Regions-1, which must not exceed
	// the partitions of dispatch.job.requested.v1 (6 locally).
	Regions int
}

// Claim implements app.Quotes.
func (p Pricing) Claim(_ context.Context, quoteID, riderID, _ string, _ []byte) (domain.Quote, error) {
	h := fnv.New32a()
	h.Write([]byte(quoteID))
	now := p.Clock.Now()
	q := domain.Quote{ID: quoteID, RiderID: riderID, City: "KUL", Tier: "car", RegionID: int32(h.Sum32() % uint32(max(p.Regions, 1))),
		Pickup: domain.LatLng{LatE7: 31_578_000, LngE7: 1_017_119_000}, Dropoff: domain.LatLng{LatE7: 31_340_000, LngE7: 1_016_860_000},
		FareSen: 1800, ExpiresAt: now.Add(5 * time.Minute), EstDriverNetSen: 1360, DistanceM: 3500, DurationS: 900, SurgeX10: 10}
	raw, err := proto.Marshal(&pricingv1.Quote{QuoteId: quoteID, RiderId: riderID, City: q.City, Tier: q.Tier,
		Fare: &pricingv1.FareLines{BaseMinor: 300, DistanceMinor: 1050, TimeMinor: 450}, ParamsVersion: "dev",
		TotalMinor: q.FareSen, TotalLowMinor: q.FareSen, TotalHighMinor: q.FareSen, ExpiresAtMs: q.ExpiresAt.UnixMilli(),
		PickupEtaS: 240, Route: &pricingv1.RouteSummary{DistanceM: 3500, DurationS: 900}, DispatchRegionId: q.RegionID,
		SurgeMultiplier: 1, EstDriverNetMinor: q.EstDriverNetSen})
	if err != nil {
		return domain.Quote{}, err
	}
	// Unsigned: nothing verifies a stand-in quote.
	q.Snapshot, err = proto.Marshal(&pricingv1.SignedQuote{Quote: raw})
	return q, err
}

// schedule is the stand-in fee schedule: RM 5 to cancel, 30 sen a minute of waiting, 20%
// commission.
var schedule = app.FeeSchedule{CancellationFeeSen: 500, NoShowFeeSen: 500, WaitingPerMinSen: 30, CommissionBP: 2000}

// Schedule implements app.Fees.
func (Pricing) Schedule(context.Context, domain.Quote) (app.FeeSchedule, error) {
	return schedule, nil
}

// Finalize implements app.Fares the way pricing does without a map-matched trace: the
// upfront lines plus waiting (PRC-BR-04). It ignores actuals.
func (Pricing) Finalize(_ context.Context, snapshot []byte, waiting time.Duration, _ *pricingv1.Actuals) (*pricingv1.FareBreakdown, error) {
	b, err := app.Fallback(snapshot, waiting, schedule)
	if err != nil {
		return nil, err
	}
	b.Flags = []string{"LOW_MATCH_CONFIDENCE"}
	return b, nil
}
