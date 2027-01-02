package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/psp"
	"github.com/h2a26/go/services/payments/internal/store"
)

// Trips reads trips for refunds: the trip (trip.GetTrip) and what its fare was computed
// from (trip.GetFareInputs).
type Trips interface {
	Trip(ctx context.Context, id string) (*tripv1.Trip, error)
	FareInputs(ctx context.Context, id string) (*tripv1.GetFareInputsResponse, error)
}

// RefundRuns starts the refund workflow (refund-{id}); one that is still running is not an
// error.
type RefundRuns interface {
	Refund(ctx context.Context, refundID string) error
}

const tripCompleted = "COMPLETED"

// Requesters.
const (
	ByRider = "RIDER"
	ByStaff = "STAFF"
)

func notFound() error {
	return apperr.New(apperr.NotFound, domain.ReasonRefundNotFound, "refund not found")
}

// adapter is the PSP a charge was made with (PAY-P-15: later calls go back to it).
func (s *Service) adapter(name string) (psp.PSP, error) {
	if p, ok := s.PSPs.Get(name); ok {
		return p, nil
	}
	if s.PSP != nil && (name == "" || s.PSP.Name() == name) {
		return s.PSP, nil
	}
	return nil, apperr.New(apperr.FailedPrecondition, "PSP_NOT_REGISTERED", "the charge's payment provider is not registered: "+name)
}

// payment is how a rider paid for a trip.
type payment struct {
	Amount int64
	// Charge is the one a refund to the original method goes back to: the one with the most
	// left to refund for this trip (Left). Nil for cash.
	Charge *store.Charge
	Left   int64
	// Method is CASH, the card's method id, or FPX or DUITNOW for a balance paid that way.
	Method string
}

// paidFor is what the rider paid for a trip. Cash trips were paid in full to the driver.
// Carried fees collected with the trip belong to the earlier trips (TSD §5.4), so they
// are never refunded as this trip's fare. A failed charge the rider paid later from their
// balance counts too, with this trip's part of that settlement charge (TSD §5.9).
func (s *Service) paidFor(ctx context.Context, t *tripv1.Trip) (payment, error) {
	carried := t.GetFinalBreakdown().GetRider().GetCarriedMinor()
	if t.GetPaymentMethod() == Cash || t.GetPaymentMethod() == "" {
		return payment{Amount: max(0, t.GetFinalFareSen()-carried), Method: Cash}, nil
	}
	out := payment{Method: t.GetPaymentMethod()}
	cs, err := store.TripCharges(ctx, s.Store.Pool, t.GetTripId())
	if err != nil {
		return payment{}, err
	}
	for _, c := range cs {
		if c.Purpose != domain.PurposeTrip && c.Purpose != domain.PurposeTripDiff {
			continue
		}
		if c.State != domain.Captured && c.State != domain.Settled {
			continue
		}
		out.Amount += c.Captured
		if left := c.Captured - c.Refunded; left > out.Left {
			out.Charge, out.Left = c, left
		}
	}
	out.Amount = max(0, out.Amount-carried)
	later, err := store.SettledLater(ctx, s.Store.Pool, t.GetTripId())
	if err != nil {
		return payment{}, err
	}
	if later != nil {
		out.Amount += later.Amount // carried fees are never in it: they went back to their own items
		if later.Left > out.Left {
			out.Charge, out.Left, out.Method = later.Charge, later.Left, later.Method
		}
	}
	return out, nil
}

// methodKind is the PAY-P-12 key of how a trip was paid.
func (s *Service) methodKind(ctx context.Context, method string) string {
	if method == Cash || method == "" {
		return domain.KindCash
	}
	if m, err := store.GetMethod(ctx, s.Store.Pool, method); err == nil && m.Kind != "" {
		return strings.ToUpper(m.Kind)
	}
	return domain.KindCard
}

func commissionOf(t *tripv1.Trip, amount int64) int64 {
	bd := t.GetFinalBreakdown()
	total := bd.GetRiderTotalMinor() - bd.GetRider().GetCarriedMinor()
	return domain.CommissionShare(amount, bd.GetDriver().GetCommissionMinor(), total)
}

// RequestRefund opens a refund on a completed trip (PAY-BR-14): a rider's on their own
// trip within PAY-P-09, or an agent's at any time. A reason with a fare review is replayed
// by pricing first and approved automatically when the review allows it; everything
// else waits for an agent (IN_REVIEW), with the review as a suggestion.
func (s *Service) RequestRefund(ctx context.Context, r *paymentsv1.RequestRefundRequest) (*store.Refund, error) {
	if r.GetRequestId() == "" {
		return nil, apperr.New(apperr.Invalid, "REQUEST_ID_REQUIRED", "request_id is required")
	}
	if prior, err := store.RefundByRequest(ctx, s.Store.Pool, r.GetRequestId()); err == nil {
		if !authn.Owns(ctx, prior.RiderID) {
			return nil, notFound()
		}
		return prior, nil
	} else if apperr.KindOf(err) != apperr.NotFound {
		return nil, err
	}
	staff := grpcx.StaffID(ctx)
	by, requester, audience := ByRider, r.GetRiderId(), domain.AudienceRider
	if staff != "" {
		by, requester, audience = ByStaff, staff, domain.AudienceAgent
	}
	if uuid.Validate(r.GetTripId()) != nil {
		return nil, apperr.New(apperr.NotFound, domain.ReasonRefundNotRefundable, "trip not found")
	}
	t, err := s.Trips.Trip(ctx, r.GetTripId())
	if apperr.KindOf(err) == apperr.NotFound || (err == nil && by == ByRider && t.GetRiderId() != r.GetRiderId()) {
		// Another rider's trip is not found (conventions §5.1).
		return nil, apperr.New(apperr.NotFound, domain.ReasonRefundNotRefundable, "trip not found")
	}
	if err != nil {
		return nil, err
	}
	if t.GetState() != tripCompleted {
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonRefundNotRefundable, "only a completed trip can be refunded")
	}
	p := s.params()
	reason, ok := p.Refunds.Reason(r.GetReason())
	if !ok || !reason.Offered(audience) {
		return nil, apperr.New(apperr.Invalid, domain.ReasonRefundReason, "unknown refund reason")
	}
	now := s.now()
	done := time.UnixMilli(t.GetCompletedAtMs())
	if t.GetCompletedAtMs() == 0 {
		done = time.UnixMilli(t.GetUpdatedAtMs())
	}
	if by == ByRider && now.Sub(done) > p.Refunds.Window {
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonRefundWindowClosed, "the time to ask for a refund on this trip has passed")
	}
	paid, err := s.paidFor(ctx, t)
	if err != nil {
		return nil, err
	}
	refunded, err := store.RefundedOnTrip(ctx, s.Store.Pool, t.GetTripId())
	if err != nil {
		return nil, err
	}
	left := domain.Refundable(paid.Amount, refunded)
	amount := r.GetAmountMinor()
	switch {
	case left <= 0:
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonRefundNotRefundable, "nothing on this trip is left to refund")
	case amount < 0 || amount > left:
		return nil, apperr.New(apperr.Invalid, domain.ReasonRefundTooLarge, "the refund is more than the rider paid")
	case amount == 0:
		amount = left
	}
	review, commission, auto := []byte(`{}`), commissionOf(t, amount), false
	if reason.FareReview != domain.ReviewNone {
		var rv fareReview
		rv, auto = s.reviewFare(ctx, t, reason, p, left)
		review = rv.json()
		if rv.Difference > 0 && rv.Difference <= left && (auto || r.GetAmountMinor() == 0) {
			// The review's difference is the refund, or the agent's starting suggestion.
			amount, commission = rv.Difference, rv.Commission
		}
	}
	if by == ByRider {
		// SAF-BR-16: every rider request is counted; a rider with many gets an agent, not an
		// automatic refund.
		if d, reasons := s.risk(ctx, r.GetRiderId(), "", "REFUND"); d != "ALLOW" && auto {
			auto, review = false, withRisk(review, reasons)
		}
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	f, err := store.InsertRefund(ctx, s.Store.Pool, &store.Refund{ID: id.String(), TripID: t.GetTripId(), RiderID: t.GetRiderId(),
		DriverID: t.GetDriverId(), City: t.GetCity(), PaymentMethod: paid.Method,
		MethodKind: s.methodKind(ctx, t.GetPaymentMethod()), Amount: amount, Commission: commission,
		Reason: reason.Code, Liable: reason.Liable, State: domain.RefundInReview, Review: review, RequestedBy: by,
		RequesterID: requester, Note: r.GetNote(), RequestID: r.GetRequestId(), ParamsVersion: p.Ref}, now)
	if err != nil {
		return nil, err
	}
	slog.InfoContext(ctx, "refund requested", obs.TripID(f.TripID), "refund_id", f.ID, "reason", f.Reason,
		"requested_by", f.RequestedBy, "amount_minor", f.Amount, "auto", auto)
	if !auto || f.State != domain.RefundInReview {
		return f, nil // a replayed request returns the stored refund as it is
	}
	if paid, err = s.paidFor(ctx, t); err != nil {
		return nil, err
	}
	f.ReviewerID = FareReviewer
	approved, err := s.approve(ctx, f, paid, "", commission, p, now)
	if apperr.KindOf(err) == apperr.FailedPrecondition {
		// No destination or charge can take it automatically: an agent decides.
		slog.WarnContext(ctx, "fare review approval not possible; refund waits for an agent", obs.TripID(f.TripID),
			"refund_id", f.ID, obs.Err(err))
		return store.GetRefund(ctx, s.Store.Pool, f.ID)
	}
	return approved, err
}

// ReviewRefund is an agent's decision (OPS-FR-04): within the role's limit (OPS-P-01/02),
// never on a refund the same person requested. An approval picks the destination from
// PAY-P-12; a card refund then runs in its workflow, a voucher is owed at once.
func (s *Service) ReviewRefund(ctx context.Context, r *paymentsv1.ReviewRefundRequest) (*store.Refund, error) {
	staff := grpcx.StaffID(ctx)
	if staff == "" {
		return nil, apperr.New(apperr.FailedPrecondition, "STAFF_REQUIRED", "only an agent reviews refunds")
	}
	f, err := store.GetRefund(ctx, s.Store.Pool, r.GetRefundId())
	if err != nil {
		if apperr.KindOf(err) == apperr.Invalid {
			return nil, notFound()
		}
		return nil, err
	}
	if f.State != domain.RefundInReview && f.State != domain.RefundRequested {
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonRefundState, "the refund is not waiting for review")
	}
	if f.RequestedBy == ByStaff && f.RequesterID == staff {
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonRefundOwnRequest, "a refund is reviewed by someone other than its requester")
	}
	now := s.now()
	f.ReviewerID, f.ReviewNote = staff, r.GetNote()
	if r.GetDecision() == "REJECT" {
		f.State = domain.RefundRejected
		if err := store.SaveRefund(ctx, s.Store.Pool, f, now); err != nil {
			return nil, err
		}
		slog.InfoContext(ctx, "refund rejected", obs.TripID(f.TripID), "refund_id", f.ID)
		return f, nil
	}
	if r.GetDecision() != "APPROVE" {
		return nil, apperr.New(apperr.Invalid, "DECISION_INVALID", "decision is APPROVE or REJECT")
	}
	t, err := s.Trips.Trip(ctx, f.TripID)
	if err != nil {
		return nil, err
	}
	p := s.params()
	paid, err := s.paidFor(ctx, t)
	if err != nil {
		return nil, err
	}
	refunded, err := store.RefundedOnTrip(ctx, s.Store.Pool, f.TripID)
	if err != nil {
		return nil, err
	}
	if r.GetAmountMinor() > 0 {
		f.Amount = r.GetAmountMinor()
	}
	if f.Amount > domain.Refundable(paid.Amount, refunded) {
		return nil, apperr.New(apperr.Invalid, domain.ReasonRefundTooLarge, "the refund is more than the rider paid")
	}
	if !p.Refunds.MayApprove(grpcx.StaffRoles(ctx), f.Amount) {
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonRefundOverLimit, "the refund is above your role's limit")
	}
	if l := r.GetLiableParty(); l != "" {
		if l != domain.LiableDriver && l != domain.LiablePlatform && l != domain.LiableGoodwill {
			return nil, apperr.New(apperr.Invalid, "LIABLE_PARTY_INVALID", "liable party is DRIVER, PLATFORM or GOODWILL")
		}
		f.Liable = l
	}
	return s.approve(ctx, f, paid, r.GetDestination(), commissionOf(t, f.Amount), p, now)
}

// approve decides the destination (PAY-P-12; want when allowed), records the approval and,
// for a voucher, Refunded at once; a card refund is then paid by its workflow. commission
// is the platform's share of the refund (DRIVER liable).
func (s *Service) approve(ctx context.Context, f *store.Refund, paid payment, want string, commission int64,
	p domain.Params, now time.Time) (*store.Refund, error) {
	var err error
	if f.Destination, err = p.Refunds.Destination(f.City, f.MethodKind, want); err != nil {
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonRefundDestination, err.Error())
	}
	if f.Destination == domain.DestOriginal {
		if paid.Charge == nil || paid.Left < f.Amount {
			return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonRefundTooLarge,
				"no single charge of this trip has that much left to refund")
		}
		f.ChargeID, f.PSP, f.PaymentMethod = paid.Charge.ID, paid.Charge.PSP, paid.Method
	}
	if f.Destination == domain.DestBank {
		if err := s.bankReady(ctx, f.RiderID); err != nil {
			return nil, err
		}
	}
	f.Commission = min(max(commission, 0), f.Amount)
	f.ParamsVersion = p.Ref
	f.State = domain.RefundApproved
	var ev []outbox.Message
	if f.Destination == domain.DestVoucher {
		f.State = domain.RefundPaid
		ev = append(ev, s.refunded(f, now.Add(p.Refunds.VoucherValidity), now))
	}
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if err := store.SaveRefund(ctx, tx, f, now); err != nil {
			return err
		}
		if f.Destination == domain.DestBank {
			// Owed to the rider at once (Refunded), then sent on the payout rail.
			ev = append(ev, s.refunded(f, time.Time{}, now))
			if err := s.Transfers.CreateRefundTransfer(ctx, tx, f.ID, f.RiderID, f.Amount, "AGENT", now); err != nil {
				return err
			}
		}
		return outbox.Write(ctx, tx, ev...)
	})
	if err != nil {
		return nil, err
	}
	slog.InfoContext(ctx, "refund approved", obs.TripID(f.TripID), "refund_id", f.ID, "destination", f.Destination,
		"liable_party", f.Liable, "amount_minor", f.Amount)
	if f.State == domain.RefundApproved && f.Destination == domain.DestOriginal {
		if err := s.RefundRuns.Refund(ctx, f.ID); err != nil {
			// The approval stands; SweepRefunds starts the payment.
			slog.ErrorContext(ctx, "refund workflow not started", "refund_id", f.ID, obs.Err(err))
		}
	}
	return f, nil
}

// SweepRefunds starts again the payment of every approved card refund still unpaid after
// stuckAfter (job payments:refund-sweep): the workflow engine was away when it was
// approved, or the run that a decline ended was still closing. One that is running is left alone.
func (s *Service) SweepRefunds(ctx context.Context) (int, error) {
	ids, err := store.UnpaidRefunds(ctx, s.Store.Pool, s.now().Add(-stuckAfter), 100)
	if err != nil {
		return 0, err
	}
	for i, id := range ids {
		if err := s.RefundRuns.Refund(ctx, id); err != nil {
			return i, err // the workflow engine is away for all of them
		}
	}
	return len(ids), nil
}

func (s *Service) refunded(f *store.Refund, voucherExpires, now time.Time) outbox.Message {
	e := &paymentsv1.Refunded{RefundId: f.ID, TripId: f.TripID, RiderId: f.RiderID, DriverId: f.DriverID, ChargeId: f.ChargeID,
		Psp: f.PSP, PspRef: f.PSPRef, AmountMinor: f.Amount, CommissionMinor: f.Commission, Reason: f.Reason,
		LiableParty: f.Liable, Destination: f.Destination, ParamsVersion: f.ParamsVersion, AtMs: now.UnixMilli()}
	if f.Destination == domain.DestVoucher {
		e.VoucherExpiresAtMs = voucherExpires.UnixMilli()
	}
	return chargeEvent(f.TripID, e)
}

// PayRefund is the refund workflow's activity: the PSP refund to the original method,
// keyed refund:{id} so a retry never refunds twice. A decline sends the refund back to
// the agents with the provider's code, and the next approval is a new try with its own
// key (refund:{id}:2): a provider repeats its answer for a key it has seen. An error is
// retried by the workflow.
func (s *Service) PayRefund(ctx context.Context, refundID string) error {
	f, err := store.GetRefund(ctx, s.Store.Pool, refundID)
	if err != nil || f.State != domain.RefundApproved || f.Destination != domain.DestOriginal {
		return err
	}
	c, err := store.ChargeByID(ctx, s.Store.Pool, f.ChargeID)
	if err != nil {
		return err
	}
	a, err := s.adapter(c.PSP)
	if err != nil {
		return err
	}
	declines, err := store.DeclinedRefunds(ctx, s.Store.Pool, f.ID)
	if err != nil {
		return err
	}
	key := "refund:" + f.ID
	if declines > 0 {
		key = fmt.Sprintf("%s:%d", key, declines+1)
	}
	res, err := s.call(ctx, store.Instruction{Kind: store.InsRefund, Direction: store.DirOut, Rail: c.PSP, PartyType: "RIDER",
		PartyID: f.RiderID, Amount: f.Amount, Key: key, SourceType: "REFUND", SourceID: f.ID, LedgerRef: "refund:" + f.ID},
		func() (psp.Result, error) { return a.Refund(ctx, c.PSPRef, f.Amount, key) })
	if err != nil {
		return err
	}
	now := s.now()
	if !res.OK {
		f.State, f.ReviewNote = domain.RefundInReview, "PSP declined the refund: "+res.Code
		f.Destination, f.ChargeID, f.PSP = "", "", ""
		if err := store.SaveRefund(ctx, s.Store.Pool, f, now); err != nil {
			return err
		}
		slog.WarnContext(ctx, "refund declined by the PSP: back to the agents", obs.TripID(f.TripID), "refund_id", f.ID,
			"code", res.Code)
		return nil
	}
	f.State, f.PSPRef = domain.RefundPaid, res.Ref
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if err := store.SaveRefund(ctx, tx, f, now); err != nil {
			return err
		}
		if err := store.AddRefunded(ctx, tx, c.ID, f.Amount, now); err != nil {
			return err
		}
		return outbox.Write(ctx, tx, s.refunded(f, time.Time{}, now))
	})
	if err == nil {
		slog.InfoContext(ctx, "refund paid", obs.TripID(f.TripID), "refund_id", f.ID, obs.PaymentID(c.ID), "amount_minor", f.Amount)
	}
	return err
}

// GetRefund returns a refund its rider, or staff, may see.
func (s *Service) GetRefund(ctx context.Context, id string) (*store.Refund, error) {
	if uuid.Validate(id) != nil {
		return nil, notFound()
	}
	f, err := store.GetRefund(ctx, s.Store.Pool, id)
	if err != nil {
		return nil, err
	}
	if !authn.Owns(ctx, f.RiderID) {
		return nil, notFound()
	}
	return f, nil
}

// ListRefunds is one trip's refunds, or the agent queue. A rider (the receipt, PAY-FR-09)
// sees only their own refunds and never the queue.
func (s *Service) ListRefunds(ctx context.Context, tripID string, limit int) ([]*store.Refund, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	user := authn.FromContext(ctx) != nil
	if tripID == "" {
		if user {
			return nil, notFound()
		}
		return store.RefundQueue(ctx, s.Store.Pool, limit)
	}
	if uuid.Validate(tripID) != nil {
		return nil, nil //nolint:nilerr // a trip id that is not a UUID has no refunds
	}
	fs, err := store.TripRefunds(ctx, s.Store.Pool, tripID)
	if err != nil || !user {
		return fs, err
	}
	own := fs[:0]
	for _, f := range fs {
		if authn.Owns(ctx, f.RiderID) {
			own = append(own, f)
		}
	}
	return own, nil
}

// RefundReasons is the active catalog for an audience (PAY-P-14).
func (s *Service) RefundReasons(audience string) ([]domain.Reason, string) {
	p := s.params()
	var out []domain.Reason
	for _, r := range p.Refunds.Reasons {
		if r.Offered(audience) {
			out = append(out, r)
		}
	}
	return out, p.Ref
}

// RefundProto is the API view of a refund.
func RefundProto(f *store.Refund) *paymentsv1.Refund {
	return &paymentsv1.Refund{RefundId: f.ID, TripId: f.TripID, RiderId: f.RiderID, DriverId: f.DriverID, Reason: f.Reason,
		LiableParty: f.Liable, Destination: f.Destination, AmountMinor: f.Amount, State: f.State,
		PaymentMethod: f.PaymentMethod, RequestedBy: f.RequestedBy, Note: f.Note, CreatedAtMs: f.CreatedAt.UnixMilli(),
		UpdatedAtMs: f.UpdatedAt.UnixMilli(), ParamsVersion: f.ParamsVersion}
}

// withRisk adds trust-safety's reasons to a fare review, so the agent sees why the refund
// was not automatic.
func withRisk(review []byte, reasons []string) []byte {
	m := map[string]any{}
	_ = json.Unmarshal(review, &m)
	m["risk_reasons"] = reasons
	b, err := json.Marshal(m)
	if err != nil {
		return review
	}
	return b
}
