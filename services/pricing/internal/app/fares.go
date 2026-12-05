package app

import (
	"context"
	"log/slog"
	"time"

	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/pricing/internal/domain"
)

// FeeSchedule is a city and tier's fees at the current parameter version (TSD §5.6).
type FeeSchedule struct {
	CancelFee, NoShowFee, WaitPerMin int64
	CommissionBP                     int32
	ParamsVersion                    string
}

// Fees returns the fee schedule; trip caches it per parameter version.
func (s *Service) Fees(city, tier string) (FeeSchedule, error) {
	p := s.params()
	r, ok := p.Rule(city, tier)
	if !ok {
		return FeeSchedule{}, apperr.New(apperr.NotFound, "", "no fees for "+city+"/"+tier)
	}
	return FeeSchedule{CancelFee: r.CancelFeeMinor, NoShowFee: r.NoShowFeeMinor, WaitPerMin: r.WaitPerMinMinor,
		CommissionBP: r.CommissionBP, ParamsVersion: p.Version}, nil
}

// FinalizeRequest is FinalizeFare's input.
type FinalizeRequest struct {
	Snapshot         []byte // trips.quote_snapshot, a SignedQuote
	Actuals          *pricingv1.Actuals
	BillableWaitingS int
	ParamsVersion    string // dispute replay only
}

// FinalizeFare computes a trip's final fare (TSD §5.5). It verifies the snapshot, rebuilds
// the upfront lines from it with the parameter version it recorded, and refuses a
// snapshot whose rebuilt total differs from the one shown to the rider. The only I/O is
// the toll-rate cache and the key set.
func (s *Service) FinalizeFare(ctx context.Context, f FinalizeRequest) (domain.Breakdown, string, error) {
	q, err := s.verify(ctx, f.Snapshot)
	if err != nil {
		return domain.Breakdown{}, "", err
	}
	version := q.GetParamsVersion()
	if f.ParamsVersion != "" {
		version = f.ParamsVersion
	}
	p, err := s.ParamsVersion(ctx, version)
	if err != nil {
		return domain.Breakdown{}, "", apperr.Wrap(apperr.FailedPrecondition, "", err)
	}
	city, okc := p.City(q.GetCity())
	rule, okr := p.Rule(q.GetCity(), q.GetTier())
	if !okc || !okr {
		return domain.Breakdown{}, "", apperr.New(apperr.FailedPrecondition, "", "no fares for the quote's city and tier at "+version)
	}

	snap := snapshotOf(q, rule)
	if version == q.GetParamsVersion() && snap.Lines.Total() != q.GetTotalMinor() {
		// The fare code or the parameter set changed under a stored version: never charge
		// a price the rider was not shown.
		return domain.Breakdown{}, "", apperr.New(apperr.Internal, "", "rebuilt upfront fare differs from the quote")
	}

	a := domain.Actuals{}
	if act := f.Actuals; act != nil {
		a = domain.Actuals{Present: true, DistanceM: int(act.GetMatchedDistanceM()), DurationS: int(act.GetMatchedDurationS()),
			Confidence: act.GetMatchConfidence()}
		for _, c := range act.GetTolls() {
			amt, ok, err := s.Tolls.Rate(ctx, c.GetEntryPlazaId(), c.GetExitPlazaId(), time.UnixMilli(c.GetAtMs()))
			if err != nil {
				return domain.Breakdown{}, "", apperr.Wrap(apperr.Unavailable, "", err)
			}
			if !ok {
				slog.WarnContext(ctx, "no toll rate for a crossing", "entry", c.GetEntryPlazaId(), "exit", c.GetExitPlazaId())
			}
			a.Crossings = append(a.Crossings, domain.Toll{Entry: c.GetEntryPlazaId(), Exit: c.GetExitPlazaId(), AmountMinor: amt})
		}
	}
	b := domain.Finalize(p, city, rule, snap, a, f.BillableWaitingS)

	for _, fl := range b.Flags {
		s.m.flags.Add(ctx, 1, kv("flag", fl))
	}
	if b.Driver.Topup > 0 {
		s.m.topup.Add(ctx, b.Driver.Topup)
	}
	if q.GetTotalMinor() > 0 {
		s.m.finalRatio.Record(ctx, float64(b.Rider.Total())/float64(q.GetTotalMinor()))
	}
	return b, version, nil
}

// snapshotOf rebuilds the upfront lines of a quote from its inputs: the same inputs and
// parameter version give the same lines (and both bounds of a range).
func snapshotOf(q *pricingv1.Quote, rule domain.FareRule) domain.Snapshot {
	var tolls int64
	var planned []domain.Toll
	for _, t := range q.GetRoute().GetTolls() {
		tolls += t.GetAmountMinor()
		planned = append(planned, domain.Toll{Entry: t.GetEntryPlazaId(), Exit: t.GetExitPlazaId(), AmountMinor: t.GetAmountMinor()})
	}
	var promo *domain.Promo
	if t := q.GetPromo(); t.GetCampaignId() != "" {
		promo = &domain.Promo{CampaignID: t.GetCampaignId(), Kind: t.GetKind(), Value: t.GetValue(), CapMinor: t.GetCapMinor()}
	}
	r := q.GetRoute()
	x10 := int(q.GetSurgeMultiplier()*10 + 0.5)
	u := domain.Quote(domain.QuoteInput{Rule: rule, DistanceM: int(r.GetDistanceM()), DurationS: int(r.GetDurationS()),
		DurationP90S: int(r.GetDurationP90S()), Range: q.GetIsRange(), SurgeX10: x10, Tolls: tolls,
		Surcharges: q.GetFare().GetSurchargesMinor(), Promo: promo, Carried: q.GetCarriedMinor()})
	return domain.Snapshot{City: q.GetCity(), Tier: q.GetTier(), DistanceM: int(r.GetDistanceM()), DurationS: int(r.GetDurationS()),
		DurationP90S: int(r.GetDurationP90S()), SurgeX10: x10, IsRange: u.IsRange, Lines: u.Lines, Low: u.Low,
		PlannedTolls: planned, Promo: promo, ReservedDiscount: q.GetPromoDiscountMinor()}
}
