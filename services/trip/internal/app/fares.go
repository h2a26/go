package app

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"

	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/trip/internal/domain"
)

// FinalizeFare is the fare finaliser (trip TSD §5.3 step 2), run from the trip's own
// TripCompleted: the map-matched trace (Actuals), then pricing.FinalizeFare on the stored
// quote snapshot, the billable waiting time and those actuals, then COMPLETED with the
// final fare, FareFinalized and the apps told. Without actuals (no maps, or a trace that
// cannot be matched) pricing keeps the upfront fare (PRC-BR-04, flag
// LOW_MATCH_CONFIDENCE). A trip already COMPLETED is left alone.
func (s *Service) FinalizeFare(ctx context.Context, tripID string) error {
	cur, err := s.Store.Trip(ctx, tripID)
	if err != nil {
		return err
	}
	if cur.State != domain.CompletedPendingFare {
		return nil
	}
	p, err := s.rules(ctx, cur)
	if err != nil {
		return err // the consumer retries
	}
	waiting := cur.BillableWaiting(p)
	var actuals *pricingv1.Actuals
	if s.Actuals != nil {
		actuals, err = s.Actuals.Actuals(ctx, tripID, cur.FinalSeq, cur.StartedAt)
		if apperr.KindOf(err) == apperr.Unavailable {
			return err // the consumer retries; the sweeper falls back after TRP-P-08
		} else if err != nil {
			slog.WarnContext(ctx, "trace not matched; fare stays upfront", obs.TripID(tripID), obs.Err(err))
			actuals = nil
		}
	}
	in := fareInputs{source: domain.FareSourcePriced, actuals: actuals, waiting: waiting}
	b, err := s.Fares.Finalize(ctx, cur.Quote.Snapshot, waiting, actuals)
	if apperr.KindOf(err) == apperr.FailedPrecondition {
		// pricing refuses the snapshot (QUOTE_INVALID, e.g. signed by a retired key) and
		// always will: fall back now rather than leave the trip for the sweeper.
		slog.WarnContext(ctx, "pricing refused the quote; fare falls back to upfront", obs.TripID(tripID), obs.Err(err))
		sched, serr := s.Fees.Schedule(ctx, cur.Quote)
		if serr != nil {
			return serr
		}
		if b, err = Fallback(cur.Quote.Snapshot, waiting, sched); err != nil {
			return s.unpriced(ctx, tripID, err)
		}
		in = fareInputs{source: domain.FareSourceFallback, waiting: waiting}
	} else if err != nil {
		return err // the consumer retries; the sweeper falls back after TRP-P-08
	}
	return s.settle(ctx, tripID, b, p.Ref, in)
}

// fareInputs are what a final fare was computed from, kept for refund fare reviews.
type fareInputs struct {
	source  string
	actuals *pricingv1.Actuals
	waiting time.Duration
}

// SweepPendingFares finalises trips whose fare is still pending after TRP-P-08 at the
// upfront fare plus waiting, flagged FARE_FALLBACK (trip TSD §5.3 step 4). It returns how
// many it settled.
func (s *Service) SweepPendingFares(ctx context.Context) (int, error) {
	ids, err := s.Store.PendingFares(ctx, s.Clock.Now().Add(-s.params().FarePendingMax), 100)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		cur, err := s.Store.Trip(ctx, id)
		if err != nil {
			return n, err
		}
		p, err := s.rules(ctx, cur)
		if err != nil {
			return n, err
		}
		sched, err := s.Fees.Schedule(ctx, cur.Quote)
		if apperr.KindOf(err) == apperr.Unavailable {
			// pricing is down or not up yet: the next round tries again.
			slog.WarnContext(ctx, "fare sweep deferred: fee schedule unavailable", obs.Err(err))
			return n, nil
		}
		if err != nil {
			return n, err
		}
		waiting := cur.BillableWaiting(p)
		b, err := Fallback(cur.Quote.Snapshot, waiting, sched)
		if err != nil {
			if err := s.unpriced(ctx, id, err); err != nil {
				return n, err
			}
			continue
		}
		if err := s.settle(ctx, id, b, p.Ref, fareInputs{source: domain.FareSourceFallback, waiting: waiting}); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// unpriced flags a trip whose quote snapshot cannot be priced at all (FARE_UNPRICED). Trip
// verifies the signed quote at booking, so only a corrupt row gets here: ops settle it.
func (s *Service) unpriced(ctx context.Context, tripID string, cause error) error {
	t, err := s.change(ctx, tripID, "FareUnpriced", domain.ActorSystem, func(_ Tx, t *domain.Trip, now time.Time) (bool, []Event, error) {
		return t.Unpriced(now), nil, nil
	})
	if err == nil && t.Flagged(domain.FlagFareUnpriced) {
		slog.ErrorContext(ctx, "fare cannot be priced; trip left for ops", obs.TripID(tripID), obs.Err(cause))
	}
	return err
}

// settle records the final fare: COMPLETED, FareFinalized with every line the ledger and
// payments need, and TripUpdated for both apps.
func (s *Service) settle(ctx context.Context, tripID string, b *pricingv1.FareBreakdown, paramsRef string, in fareInputs) error {
	raw, err := proto.Marshal(b)
	if err != nil {
		return err
	}
	var actuals []byte
	if in.actuals != nil {
		if actuals, err = proto.Marshal(in.actuals); err != nil {
			return err
		}
	}
	_, err = s.change(ctx, tripID, "FareFinalized", domain.ActorSystem, func(tx Tx, t *domain.Trip, now time.Time) (bool, []Event, error) {
		var review []string // pricing's own flags travel on the event; only a fallback needs a person
		if slices.Contains(b.GetFlags(), domain.FlagFareFallback) {
			review = []string{domain.FlagFareFallback}
		}
		changed, err := t.Finalize(b.GetRiderTotalMinor(), raw, review, now)
		if err != nil || !changed {
			return false, nil, err
		}
		t.ParamsVersion = paramsRef // the waiting grace behind the billable waiting
		t.FareActuals, t.FareWaitingS, t.FareSource = actuals, int(in.waiting/time.Second), in.source
		if err := tx.NotifyFare(ctx, t.ID); err != nil {
			return false, nil, err
		}
		ev := lifecycle(t, &tripv1.FareFinalized{TripId: t.ID, RiderId: t.RiderID, DriverId: t.DriverID, QuoteId: t.Quote.ID,
			RiderTotalMinor: b.GetRiderTotalMinor(), PromoDiscountMinor: b.GetRider().GetPromoMinor(),
			DriverNetMinor: b.GetDriverNetMinor(), Flags: b.GetFlags(), ParamsVersion: b.GetParamsVersion(),
			AtMs: now.UnixMilli(), Breakdown: b, PaymentMethod: t.PaymentMethod, City: t.Quote.City, Tier: t.Quote.Tier,
			Version: uint64(t.Version)})
		return true, append([]Event{ev}, updates(ctx, t, t.DriverID, now)...), nil
	})
	return err
}

// QuoteIn is the quote inside a stored snapshot (rh.pricing.v1.SignedQuote).
func QuoteIn(snapshot []byte) (*pricingv1.Quote, error) {
	var sq pricingv1.SignedQuote
	if err := proto.Unmarshal(snapshot, &sq); err != nil {
		return nil, err
	}
	var q pricingv1.Quote
	if err := proto.Unmarshal(sq.GetQuote(), &q); err != nil {
		return nil, err
	}
	return &q, nil
}

// Fallback is the final fare when pricing could not finalise in time: the quote's upfront
// lines plus waiting at the fee schedule's rate, the commission from the schedule, flag
// FARE_FALLBACK. snapshot is the stored rh.pricing.v1.SignedQuote.
func Fallback(snapshot []byte, waiting time.Duration, f FeeSchedule) (*pricingv1.FareBreakdown, error) {
	q, err := QuoteIn(snapshot)
	if err != nil {
		return nil, err
	}
	l := proto.Clone(q.GetFare()).(*pricingv1.FareLines)
	if l == nil || q.GetTotalMinor() <= 0 {
		return nil, apperr.New(apperr.Invalid, "", fmt.Sprintf("quote %s has no fare lines", q.GetQuoteId()))
	}
	l.WaitingMinor = (int64(waiting/time.Second)*f.WaitingPerMinSen + 30) / 60
	surged := l.GetBaseMinor() + l.GetDistanceMinor() + l.GetTimeMinor() + l.GetMinimumAdjustmentMinor() + l.GetSurgeMinor()
	d := &pricingv1.DriverLines{FareMinor: surged, TollsMinor: l.GetTollsMinor(), WaitingMinor: l.GetWaitingMinor(),
		CommissionMinor: f.Commission(surged)}
	// The quote's lines keep its voucher line, and its total is already net of it.
	b := &pricingv1.FareBreakdown{Rider: l, Driver: d, RiderTotalMinor: q.GetTotalMinor() + l.GetWaitingMinor(),
		DriverNetMinor: d.GetFareMinor() + d.GetTollsMinor() + d.GetWaitingMinor() - d.GetCommissionMinor(),
		Flags:          []string{domain.FlagFareFallback}, ParamsVersion: q.GetParamsVersion()}
	if l.GetVoucherMinor() > 0 {
		b.VoucherId, b.VoucherRefundId = q.GetVoucherId(), q.GetVoucherRefundId()
	}
	b.Carried = q.GetCarried() // the lines keep carried_minor; the items close the earlier trips
	return b, nil
}

func carriedItems(items []domain.Carried) []*pricingv1.CarriedItem {
	var out []*pricingv1.CarriedItem
	for _, c := range items {
		out = append(out, &pricingv1.CarriedItem{FromTripId: c.FromTripID, Kind: c.Kind, AmountMinor: c.AmountSen})
	}
	return out
}

// RiderOutstanding applies payments' RiderOutstandingChanged: a blocked rider cannot book
// (UNPAID_BALANCE, PAY-BR-05) until payments says otherwise.
func (s *Service) RiderOutstanding(ctx context.Context, riderID string, blocked bool, blockingSen int64) error {
	if !blocked {
		blockingSen = 0
	} else if blockingSen <= 0 {
		blockingSen = 1
	}
	return s.Store.Tx(ctx, func(tx Tx) error { return tx.SetRiderBlock(ctx, riderID, blockingSen) })
}

// PlannedRoute is the polyline of the stored signed quote's route, "" when it has none or
// cannot be read (trust-safety's ride check then skips the deviation check).
func PlannedRoute(snapshot []byte) string {
	var sq pricingv1.SignedQuote
	var q pricingv1.Quote
	if proto.Unmarshal(snapshot, &sq) != nil || proto.Unmarshal(sq.GetQuote(), &q) != nil {
		return ""
	}
	return q.GetRoute().GetPolyline()
}
