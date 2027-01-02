package app

import (
	"context"
	"log/slog"
	"time"

	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/pricing/internal/domain"
)

// FeeSchedule is a city and tier's fees at one parameter version (TSD §5.6).
type FeeSchedule struct {
	CancelFee, NoShowFee, WaitPerMin int64
	CommissionBP                     int32
	ParamsVersion                    string
}

// Fees returns the fee schedule at a version, the one in use now when it is empty. A trip asks for
// the version its quote was priced with, so a change of the fees leaves booked trips alone.
func (s *Service) Fees(ctx context.Context, city, tier, version string) (FeeSchedule, error) {
	p := s.params()
	if version != "" {
		var err error
		if p, err = s.ParamsVersion(ctx, version); err != nil {
			return FeeSchedule{}, err
		}
	}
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
	in, err := s.fareInputs(ctx, f)
	if err != nil {
		return domain.Breakdown{}, "", err
	}
	q := in.quote
	b := domain.Finalize(in.p, in.city, in.rule, in.snap, in.actuals, f.BillableWaitingS)
	if b.Rider.Voucher > 0 {
		b.VoucherID, b.VoucherRefundID = q.GetVoucherId(), q.GetVoucherRefundId()
	}
	for _, c := range q.GetCarried() {
		b.Carried = append(b.Carried, domain.Carried{FromTripID: c.GetFromTripId(), Kind: c.GetKind(), Amount: c.GetAmountMinor()})
	}

	for _, fl := range b.Flags {
		s.m.flags.Add(ctx, 1, kv("flag", fl))
	}
	if b.Driver.Topup > 0 {
		s.m.topup.Add(ctx, b.Driver.Topup)
	}
	if q.GetTotalMinor() > 0 {
		s.m.finalRatio.Record(ctx, float64(b.Rider.Total())/float64(q.GetTotalMinor()))
	}
	return b, in.version, nil
}

// resolved are a final fare's inputs, verified and at their parameter version.
type resolved struct {
	quote   *pricingv1.Quote
	version string
	p       domain.Params
	city    domain.City
	rule    domain.FareRule
	snap    domain.Snapshot
	actuals domain.Actuals
}

// fareInputs verifies the snapshot, loads the parameter version, rebuilds the upfront
// lines (refusing a snapshot whose rebuilt total differs from the one shown to the rider)
// and prices the toll crossings at the rates in force when crossed.
func (s *Service) fareInputs(ctx context.Context, f FinalizeRequest) (resolved, error) {
	q, err := s.verify(ctx, f.Snapshot)
	if err != nil {
		return resolved{}, err
	}
	version := q.GetParamsVersion()
	if f.ParamsVersion != "" {
		version = f.ParamsVersion
	}
	p, err := s.ParamsVersion(ctx, version)
	if err != nil {
		return resolved{}, apperr.Wrap(apperr.FailedPrecondition, "", err)
	}
	city, okc := p.City(q.GetCity())
	rule, okr := p.Rule(q.GetCity(), q.GetTier())
	if !okc || !okr {
		return resolved{}, apperr.New(apperr.FailedPrecondition, "", "no fares for the quote's city and tier at "+version)
	}

	snap := snapshotOf(q, rule)
	if version == q.GetParamsVersion() && snap.Lines.Total() != q.GetTotalMinor() {
		// The fare code or the parameter set changed under a stored version: never charge
		// a price the rider was not shown.
		return resolved{}, apperr.New(apperr.Internal, "", "rebuilt upfront fare differs from the quote")
	}

	a := domain.Actuals{}
	if act := f.Actuals; act != nil {
		a = domain.Actuals{Present: true, DistanceM: int(act.GetMatchedDistanceM()), DurationS: int(act.GetMatchedDurationS()),
			Confidence: act.GetMatchConfidence()}
		for _, c := range act.GetTolls() {
			amt, ok, err := s.Tolls.Rate(ctx, c.GetEntryPlazaId(), c.GetExitPlazaId(), time.UnixMilli(c.GetAtMs()))
			if err != nil {
				return resolved{}, apperr.Wrap(apperr.Unavailable, "", err)
			}
			if !ok {
				slog.WarnContext(ctx, "no toll rate for a crossing", "entry", c.GetEntryPlazaId(), "exit", c.GetExitPlazaId())
			}
			a.Crossings = append(a.Crossings, domain.Toll{Entry: c.GetEntryPlazaId(), Exit: c.GetExitPlazaId(), AmountMinor: amt})
		}
	}
	return resolved{quote: q, version: version, p: p, city: city, rule: rule, snap: snap, actuals: a}, nil
}

// ReviewRequest is ReviewFare's input: the final fare's inputs and the correction.
type ReviewRequest struct {
	FinalizeRequest
	Correction      string
	ArrivalVerified bool
}

// ReviewFare is a refund's fare review (TSD §5.7). It reads only the request, the key set,
// the parameter store and toll rates, and writes nothing.
func (s *Service) ReviewFare(ctx context.Context, r ReviewRequest) (original, corrected domain.Breakdown, evidence bool, version string, err error) {
	in, err := s.fareInputs(ctx, r.FinalizeRequest)
	if err != nil {
		return
	}
	original, corrected, evidence, ok := domain.Review(in.p, in.city, in.rule, domain.ReviewInput{Snapshot: in.snap,
		Actuals: in.actuals, BillableWaitingS: r.BillableWaitingS, Correction: r.Correction, ArrivalVerified: r.ArrivalVerified})
	if !ok {
		err = apperr.New(apperr.Invalid, "CORRECTION_UNKNOWN", "unknown fare-review correction "+r.Correction)
	}
	return original, corrected, evidence, in.version, err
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
		Surcharges: q.GetFare().GetSurchargesMinor(), Promo: promo, Carried: q.GetCarriedMinor(), Voucher: q.GetVoucherMinor()})
	return domain.Snapshot{City: q.GetCity(), Tier: q.GetTier(), DistanceM: int(r.GetDistanceM()), DurationS: int(r.GetDurationS()),
		DurationP90S: int(r.GetDurationP90S()), SurgeX10: x10, IsRange: u.IsRange, Lines: u.Lines, Low: u.Low,
		PlannedTolls: planned, Promo: promo, ReservedDiscount: q.GetPromoDiscountMinor(), Voucher: q.GetVoucherMinor()}
}
