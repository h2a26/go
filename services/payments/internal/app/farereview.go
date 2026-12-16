package app

import (
	"context"
	"encoding/json"
	"log/slog"

	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/payments/internal/domain"
)

// Fares is pricing's fare review (pricing TSD §5.7).
type Fares interface {
	Review(ctx context.Context, r *pricingv1.ReviewFareRequest) (*pricingv1.ReviewFareResponse, error)
}

// FareReviewer is the reviewer recorded on a refund the fare review approved.
const FareReviewer = "system:fare-review"

// Fare-review outcomes, stored in refunds.review.
const (
	ReviewAutoApproved = "AUTO_APPROVED"
	ReviewToAgent      = "AGENT"
)

// fareReview is what a refund's fare review found (payments-ledger TSD §5.9). It is the
// refund's evidence, stored as refunds.review.
type fareReview struct {
	Correction  string `json:"correction"`
	Outcome     string `json:"outcome"`
	Why         string `json:"why,omitempty"`
	Original    int64  `json:"original_minor,omitempty"`
	Corrected   int64  `json:"corrected_minor,omitempty"`
	Difference  int64  `json:"difference_minor,omitempty"`
	Commission  int64  `json:"commission_minor,omitempty"`
	Evidence    bool   `json:"evidence"`
	FareVersion string `json:"fare_params_version,omitempty"`
}

func (r fareReview) json() []byte {
	b, _ := json.Marshal(r)
	return b
}

// reviewFare replays the trip's fare with the reason's correction. It never fails the
// request: anything it cannot settle goes to an agent with the reason why. auto reports
// whether the refund may be approved without one: the replay reproduces the final fare,
// the correction has evidence, and the difference is positive, within PAY-P-11 for the
// city and within what is refundable (left).
func (s *Service) reviewFare(ctx context.Context, t *tripv1.Trip, reason domain.Reason, p domain.Params, left int64) (r fareReview, auto bool) {
	r = fareReview{Correction: reason.FareReview, Outcome: ReviewToAgent}
	if s.Fares == nil {
		r.Why = "fare review not configured"
		return r, false
	}
	in, err := s.Trips.FareInputs(ctx, t.GetTripId())
	switch {
	case err != nil:
		slog.WarnContext(ctx, "fare inputs unavailable; refund goes to an agent", obs.TripID(t.GetTripId()), obs.Err(err))
		r.Why = "fare inputs unavailable"
		return r, false
	case in.GetSource() != "PRICED":
		r.Why = "the fare was not computed by pricing (" + orNone(in.GetSource()) + ")"
		return r, false
	}
	res, err := s.Fares.Review(ctx, &pricingv1.ReviewFareRequest{QuoteSnapshot: in.GetQuoteSnapshot(), Actuals: in.GetActuals(),
		BillableWaitingS: in.GetBillableWaitingS(), ParamsVersion: in.GetParamsVersion(), Correction: reason.FareReview,
		ArrivalVerified: in.GetArrivalVerified()})
	if err != nil {
		slog.WarnContext(ctx, "fare review failed; refund goes to an agent", obs.TripID(t.GetTripId()), obs.Err(err))
		r.Why = "fare review unavailable"
		return r, false
	}
	o, c := res.GetOriginal(), res.GetCorrected()
	r.Original, r.Corrected, r.Evidence, r.FareVersion = o.GetRiderTotalMinor(), c.GetRiderTotalMinor(), res.GetEvidence(), in.GetParamsVersion()
	r.Difference = r.Original - r.Corrected
	r.Commission = max(0, o.GetDriver().GetCommissionMinor()-c.GetDriver().GetCommissionMinor())
	switch limit := p.Refunds.AutoReviewLimit.For(t.GetCity()); {
	case r.Original != in.GetFinalFareSen():
		// NFR §3 invariant 5 is broken for this trip: a person must look.
		slog.ErrorContext(ctx, "fare replay does not reproduce the final fare", obs.TripID(t.GetTripId()),
			"replayed_minor", r.Original, "final_minor", in.GetFinalFareSen())
		r.Why = "the replay does not reproduce the final fare"
	case !r.Evidence:
		r.Why = "no evidence for the correction"
	case r.Difference <= 0:
		r.Why = "the correction does not lower the fare"
	case r.Difference > limit:
		r.Why = "above the automatic limit (PAY-P-11)"
	case r.Difference > left:
		r.Why = "more than is left to refund"
	default:
		r.Outcome = ReviewAutoApproved
		return r, true
	}
	return r, false
}

func orNone(s string) string {
	if s == "" {
		return "no inputs kept"
	}
	return s
}
