// Package app holds the payments use cases: what the trip events start, what the Temporal
// activities do, and the RPCs. A PSP call that moves money never runs inside a database
// transaction: the charge is read, the PSP is called with an idempotency key, and the
// outcome is written by a conditional update, so a retry after a crash repeats the call
// harmlessly. (Opening a hosted checkout page moves none: see CreateCheckout.)
package app

import (
	"context"
	"fmt"
	"github.com/h2a26/go/internal/params"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/protobuf/proto"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/idem"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/psp"
	"github.com/h2a26/go/services/payments/internal/store"
)

// Topics payments writes (ADR-0003 names).
const (
	TopicCharges = "payment.charge.lifecycle.v1"
	TopicAccount = "payment.account.status.v1"
)

// Cash is the payment method of a cash trip.
const Cash = "CASH"

// Collection kinds.
const (
	CollectTrip   = "TRIP"
	CollectCancel = "CANCEL"
)

// CollectInput starts one collection workflow: a trip's final fare, or its cancellation.
type CollectInput struct {
	TripID string
	Kind   string // CollectTrip or CollectCancel
	// Amount is the final fare, or the cancellation fee (0: just release the hold).
	Amount int64
	// FeePayer is RIDER or PLATFORM for a cancellation.
	FeePayer string
	// Schedule is PAY-P-02 as it was when the workflow started, from ParamsVersion.
	Schedule      []time.Duration
	ParamsVersion string
	// Traceparent continues the event's trace in the activities.
	Traceparent string
}

// CollectResult is one collection attempt's outcome.
type CollectResult struct {
	Done bool
	// Pending: the authorisation has not finished; ask again shortly.
	Pending bool
	Code    string
}

// Workflows starts the Temporal workflows; a workflow that already exists is not an error.
type Workflows interface {
	Authorise(ctx context.Context, tripID string) error
	Collect(ctx context.Context, in CollectInput) error
}

// Ledger reads a driver's position (ledger.GetDriverPosition).
type Ledger interface {
	Position(ctx context.Context, driverID string) (payable, receivable int64, err error)
}

// Service is payments.
type Service struct {
	Store     store.Store
	PSP       psp.PSP
	Workflows Workflows
	Ledger    Ledger
	Clock     clock.Clock
	Params    domain.Params
	// ParamSet, when set, is the parameter store (ADR-0018); Params is then unused.
	ParamSet *params.Set[domain.Params]
	// Trips reads trips for refunds; Fares is pricing's fare review; RefundRuns starts
	// refund workflows.
	Trips      Trips
	Fares      Fares
	RefundRuns RefundRuns
	// Transfers pays BANK_TRANSFER refunds on the payout rail and Vouchers cancels a voucher
	// a rider turns into one (slice E3c); nil refuses bank transfers.
	Transfers Transfers
	Vouchers  Vouchers
	// PSPs are the registered adapters by name (PAY-P-15); PSP is the one new charges use.
	PSPs psp.Registry
	// Disputes is the provider's chargeback feed and answers (slice E4b); nil reads none.
	Disputes psp.Disputes
	// Risk is trust-safety's CheckRisk for card setups and refund requests (SAF-BR-06/16);
	// nil allows everything (tests).
	Risk Risk
}

// Risk is trust-safety's CheckRisk for a rider: ALLOW, STEP_UP or DENY with reasons.
type Risk interface {
	Check(ctx context.Context, riderID, deviceID, riskContext string) (decision string, reasons []string, err error)
}

var riskFallbackN, _ = otel.Meter("github.com/h2a26/go/services/payments").Int64Counter("rh_payments_risk_unavailable_total",
	metric.WithDescription("CheckRisk calls that failed and were taken as STEP_UP"))

// risk asks trust-safety; when it does not answer, the safe answer is STEP_UP (3-D Secure,
// or an agent for a refund), trust-safety TSD §13.12.
func (s *Service) risk(ctx context.Context, riderID, deviceID, riskContext string) (string, []string) {
	if s.Risk == nil {
		return "ALLOW", nil
	}
	d, reasons, err := s.Risk.Check(ctx, riderID, deviceID, riskContext)
	if err != nil {
		riskFallbackN.Add(ctx, 1, metric.WithAttributes(attribute.String("context", riskContext)))
		slog.WarnContext(ctx, "risk check failed; taken as STEP_UP", "context", riskContext, obs.Err(err))
		return "STEP_UP", []string{"RISK_UNAVAILABLE"}
	}
	return d, reasons
}

func (s *Service) now() time.Time { return s.Clock.Now().UTC() }

func chargeEvent(key string, m proto.Message) outbox.Message {
	return outbox.Message{Topic: TopicCharges, Key: key, Payload: m}
}

func captured(c *store.Charge, amount int64, at time.Time, carried ...domain.Item) outbox.Message {
	var allocs []*paymentsv1.Allocation
	rest := amount
	for _, it := range carried {
		allocs = append(allocs, &paymentsv1.Allocation{TripId: it.TripID, AmountMinor: it.Amount})
		rest -= it.Amount
	}
	if rest > 0 {
		allocs = append(allocs, &paymentsv1.Allocation{TripId: c.TripID, AmountMinor: rest})
	}
	return chargeEvent(c.TripID, &paymentsv1.ChargeCaptured{ChargeId: c.ID, TripId: c.TripID, RiderId: c.RiderID,
		Purpose: c.Purpose, AmountMinor: amount, Psp: c.PSP, Allocations: allocs, AtMs: at.UnixMilli()})
}

func failed(c *store.Charge, stage, code string, at time.Time) outbox.Message {
	return chargeEvent(c.TripID, &paymentsv1.ChargeFailed{ChargeId: c.ID, TripId: c.TripID, RiderId: c.RiderID,
		Purpose: c.Purpose, Stage: stage, Code: code, AtMs: at.UnixMilli()})
}

// move checks and applies a state change.
func move(c *store.Charge, to domain.State) error {
	if c.State == to && to == domain.Retrying {
		return nil
	}
	if err := domain.Transition(c.State, to); err != nil {
		return err
	}
	c.State = to
	return nil
}

// TripRequested marks the carried items the quote collects COLLECTING on the trip
// (PAY-BR-13), then opens the trip's charge and starts its authorisation (TSD §5.2). Cash
// trips have no charge.
func (s *Service) TripRequested(ctx context.Context, tripID, riderID, method string, upfront int64, carried []string) error {
	if len(carried) > 0 {
		if err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
			n, err := store.CollectCarried(ctx, tx, riderID, tripID, carried)
			if err != nil || n == 0 {
				return err
			}
			return s.outstandingChanged(ctx, tx, riderID, s.now())
		}); err != nil {
			return err
		}
	}
	if method == Cash || method == "" {
		return nil
	}
	if _, err := uuid.Parse(method); err != nil {
		method = "" // not a saved method: the authorisation fails and capture has nothing to fall back on
	}
	_, err := store.Ensure(ctx, s.Store.Pool, store.Charge{TripID: tripID, RiderID: riderID, MethodID: method,
		Purpose: domain.PurposeTrip, State: domain.Authorizing, Requested: upfront, Key: "trip:" + tripID + ":auth",
		PSP: s.PSP.Name()}, s.now())
	if err != nil {
		return err
	}
	return s.Workflows.Authorise(ctx, tripID)
}

// FareFinalized starts collecting a cashless trip's fare (TSD §5.3). On a cash trip the
// driver collected the carried items with the fare, so they are settled now.
func (s *Service) FareFinalized(ctx context.Context, tripID, riderID, method string, total int64) error {
	if method == Cash || method == "" {
		return s.Store.InTx(ctx, func(tx pgx.Tx) error {
			n, err := store.SettleCarried(ctx, tx, tripID, nil, s.now())
			if err != nil || n == 0 {
				return err
			}
			return s.outstandingChanged(ctx, tx, riderID, s.now())
		})
	}
	p := s.params()
	return s.Workflows.Collect(ctx, CollectInput{TripID: tripID, Kind: CollectTrip, Amount: total, Schedule: p.Schedule,
		ParamsVersion: p.Ref, Traceparent: obs.Traceparent(ctx)})
}

// TripCancelled gives back the carried items the trip was collecting, then releases a
// cashless trip's hold and collects its fee (TSD §5.4). A cash rider's fee is carried to
// their next trip (PAY-BR-13): the ledger already holds it as receivable.
func (s *Service) TripCancelled(ctx context.Context, tripID, riderID, method string, fee int64, payer string) error {
	carry := (method == Cash || method == "") && fee > 0 && payer != "PLATFORM"
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		now := s.now()
		n, _, err := store.ReleaseCarried(ctx, tx, tripID)
		if err != nil {
			return err
		}
		if carry {
			if err := store.AddCarried(ctx, tx, riderID, domain.Item{TripID: tripID, Kind: domain.KindCarriedFee, Amount: fee}, now); err != nil {
				return err
			}
		}
		if n == 0 && !carry {
			return nil
		}
		return s.outstandingChanged(ctx, tx, riderID, now)
	})
	if err != nil {
		return err
	}
	if carry {
		slog.InfoContext(ctx, "cash cancellation fee carried to the next trip", obs.TripID(tripID), "fee_minor", fee)
	}
	if method == Cash || method == "" {
		return nil
	}
	p := s.params()
	return s.Workflows.Collect(ctx, CollectInput{TripID: tripID, Kind: CollectCancel, Amount: fee, FeePayer: payer,
		Schedule: p.Schedule, ParamsVersion: p.Ref, Traceparent: obs.Traceparent(ctx)})
}

// Authorise is the AuthoriseWorkflow's activity: hold PAY-P-01 × the upfront total.
func (s *Service) Authorise(ctx context.Context, tripID string) error {
	c, err := store.TripCharge(ctx, s.Store.Pool, tripID, domain.PurposeTrip)
	if err != nil || c.State != domain.Authorizing {
		return err
	}
	var res psp.Result
	m, err := s.method(ctx, c)
	switch {
	case err != nil && apperr.KindOf(err) == apperr.NotFound:
		res = psp.Result{Code: domain.ReasonMethodNotFound}
	case err != nil:
		return err
	case !m.Caps.PreAuth:
		res = psp.Result{OK: true} // charged in full at capture
	default:
		p := s.params()
		hold := p.Hold(c.Requested)
		if hold <= 0 {
			res = psp.Result{OK: true} // a promo or voucher covers the whole fare: nothing to hold
			break
		}
		if res, err = s.PSP.Authorise(ctx, m.Token, hold, c.Key); err != nil {
			return err
		}
		c.ParamsVersion = p.Ref
		if res.OK {
			c.Authorised, c.PSPRef, c.AuthExpires = hold, res.Ref, res.ExpiresAt
		}
	}
	now := s.now()
	ev := failed(c, "AUTH", res.Code, now)
	c.FailureCode = res.Code
	to := domain.AuthFailed
	if res.OK {
		to = domain.Authorized
		ev = chargeEvent(c.TripID, &paymentsv1.ChargeAuthorized{ChargeId: c.ID, TripId: c.TripID, RiderId: c.RiderID,
			Purpose: c.Purpose, AmountMinor: c.Authorised, Psp: c.PSP, AtMs: now.UnixMilli()})
	}
	if err := move(c, to); err != nil {
		return err
	}
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if err := store.Save(ctx, tx, c, now, &store.Attempt{Op: "AUTHORISE", Result: string(to), Code: res.Code}); err != nil {
			return err
		}
		return outbox.Write(ctx, tx, ev)
	})
	if err == nil {
		slog.InfoContext(ctx, "trip payment authorised", obs.TripID(tripID), obs.PaymentID(c.ID), "state", string(to),
			"amount_minor", c.Authorised, "code", res.Code)
	}
	return err
}

// method returns the charge's payment method if it is the rider's.
func (s *Service) method(ctx context.Context, c *store.Charge) (*store.Method, error) {
	m, err := store.GetMethod(ctx, s.Store.Pool, c.MethodID)
	if err == nil && m.OwnerID != c.RiderID {
		err = apperr.New(apperr.NotFound, domain.ReasonMethodNotFound, "payment method not found")
	}
	return m, err
}

func holdUsable(c *store.Charge, now time.Time) bool {
	return c.State == domain.Authorized && c.PSPRef != "" && c.Authorised > 0 && now.Before(c.AuthExpires)
}

// Collect is the CollectWorkflow's activity: one attempt at collecting what the trip owes.
func (s *Service) Collect(ctx context.Context, in CollectInput, attempt int) (CollectResult, error) {
	trip, err := store.TripCharge(ctx, s.Store.Pool, in.TripID, domain.PurposeTrip)
	if apperr.KindOf(err) == apperr.NotFound {
		slog.WarnContext(ctx, "nothing to collect: the trip has no charge", obs.TripID(in.TripID), "kind", in.Kind)
		return CollectResult{Done: true}, nil
	}
	if err != nil {
		return CollectResult{}, err
	}
	if trip.State == domain.Authorizing {
		return CollectResult{Pending: true}, nil
	}
	if in.Kind == CollectCancel {
		return s.collectCancel(ctx, in, trip, attempt)
	}
	return s.collectTrip(ctx, in, trip, attempt)
}

// charge collects amount on c: from the trip's hold when it is usable, otherwise as a
// merchant-initiated charge on the saved card.
func (s *Service) charge(ctx context.Context, c, hold *store.Charge, amount int64, key string, now time.Time) (psp.Result, string, error) {
	in := store.Instruction{Kind: store.InsCapture, Direction: store.DirIn, Rail: s.PSP.Name(), PartyType: "RIDER",
		PartyID: c.RiderID, Amount: amount, Key: key, SourceType: "CHARGE", SourceID: c.ID, LedgerRef: "charge:" + c.ID + ":capture"}
	if hold != nil && holdUsable(hold, now) && amount <= hold.Authorised {
		res, err := s.call(ctx, in, func() (psp.Result, error) { return s.PSP.Capture(ctx, hold.PSPRef, amount, key) })
		return res, "CAPTURE", err
	}
	m, err := s.method(ctx, c)
	if apperr.KindOf(err) == apperr.NotFound {
		return psp.Result{Code: domain.ReasonMethodNotFound}, "CHARGE_MIT", nil
	}
	if err != nil {
		return psp.Result{}, "", err
	}
	if !m.Caps.Recurring {
		return psp.Result{Code: domain.ReasonMethodNotCapable}, "CHARGE_MIT", nil
	}
	in.Kind = store.InsMIT
	res, err := s.call(ctx, in, func() (psp.Result, error) { return s.PSP.ChargeMIT(ctx, m.Token, amount, key) })
	return res, "CHARGE_MIT", err
}

// call records a payment instruction around one money call to a rail (TSD §5.13,
// PAY-BR-24): SUBMITTED before it, then ACCEPTED or FAILED on a definite answer. An error
// leaves it SUBMITTED; the retry carries the same key, so the rail answers once.
func (s *Service) call(ctx context.Context, in store.Instruction, fn func() (psp.Result, error)) (psp.Result, error) {
	if err := store.SubmitInstruction(ctx, s.Store.Pool, in, s.now()); err != nil {
		return psp.Result{}, err
	}
	res, err := fn()
	if err != nil {
		return res, err
	}
	return res, store.FinishInstruction(ctx, s.Store.Pool, in.Key, res, s.now())
}

func (s *Service) collectTrip(ctx context.Context, in CollectInput, trip *store.Charge, attempt int) (CollectResult, error) {
	now := s.now()
	if in.Amount <= 0 {
		// A promo or voucher covered the whole fare: no money moves, the hold goes back.
		return s.releaseTrip(ctx, trip, now)
	}
	if !trip.State.Final() {
		trip.Final = in.Amount
		amount := in.Amount
		hold := trip
		if holdUsable(trip, now) {
			amount = min(in.Amount, trip.Authorised)
		} else {
			hold = nil
		}
		res, op, err := s.charge(ctx, trip, hold, amount, fmt.Sprintf("trip:%s:capture:%d", trip.TripID, attempt), now)
		if err != nil {
			return CollectResult{}, err
		}
		if op == "CAPTURE" && !res.OK {
			// Release the hold; later attempts charge the card directly.
			if err := s.PSP.Void(ctx, trip.PSPRef, "trip:"+trip.TripID+":void"); err != nil {
				return CollectResult{}, err
			}
		}
		if err := s.record(ctx, trip, res, op, amount, now); err != nil || !res.OK {
			return CollectResult{Code: res.Code}, err
		}
	}
	if trip.State != domain.Captured || in.Amount <= trip.Captured {
		return CollectResult{Done: true}, nil
	}
	// The fare is above the hold: charge the difference (TSD §5.3).
	diff, err := store.Ensure(ctx, s.Store.Pool, store.Charge{TripID: trip.TripID, RiderID: trip.RiderID, MethodID: trip.MethodID,
		Purpose: domain.PurposeTripDiff, State: domain.Capturing, Final: in.Amount - trip.Captured,
		Key: "trip:" + trip.TripID + ":diff", PSP: s.PSP.Name(), ParamsVersion: in.ParamsVersion}, now)
	if err != nil || diff.State.Final() {
		return CollectResult{Done: err == nil}, err
	}
	res, op, err := s.charge(ctx, diff, nil, diff.Final, fmt.Sprintf("trip:%s:diff:%d", trip.TripID, attempt), now)
	if err != nil {
		return CollectResult{}, err
	}
	if err := s.record(ctx, diff, res, op, diff.Final, now); err != nil || !res.OK {
		return CollectResult{Code: res.Code}, err
	}
	return CollectResult{Done: true}, nil
}

// record writes one collection attempt: CAPTURED and ChargeCaptured, or RETRYING.
func (s *Service) record(ctx context.Context, c *store.Charge, res psp.Result, op string, amount int64, now time.Time, also ...func(pgx.Tx) error) error {
	var evs []outbox.Message
	if res.OK {
		if err := move(c, domain.Captured); err != nil {
			return err
		}
		c.Captured, c.FailureCode = amount, ""
		if res.Ref != "" && c.PSPRef == "" {
			c.PSPRef = res.Ref
		}
		// A trip capture pays the carried items it is collecting first (TSD §5.4).
		var paid []domain.Item
		if c.Purpose == domain.PurposeTrip || c.Purpose == domain.PurposeTripDiff {
			collecting, err := store.CarriedOn(ctx, s.Store.Pool, c.TripID)
			if err != nil {
				return err
			}
			paid, _ = domain.AllocateCarried(amount, collecting)
		}
		if len(paid) > 0 {
			from := make([]string, 0, len(paid))
			for _, it := range paid {
				from = append(from, it.TripID)
			}
			also = append(also, func(tx pgx.Tx) error {
				if _, err := store.SettleCarried(ctx, tx, c.TripID, from, now); err != nil {
					return err
				}
				return s.outstandingChanged(ctx, tx, c.RiderID, now)
			})
		}
		evs = append(evs, captured(c, amount, now, paid...))
	} else {
		if err := move(c, domain.Retrying); err != nil {
			return err
		}
		c.FailureCode = res.Code
		evs = append(evs, failed(c, "CAPTURE", res.Code, now))
	}
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if err := store.Save(ctx, tx, c, now, &store.Attempt{Op: op, Result: string(c.State), Code: res.Code}); err != nil {
			return err
		}
		for _, fn := range also {
			if err := fn(tx); err != nil {
				return err
			}
		}
		return outbox.Write(ctx, tx, evs...)
	})
	if err == nil {
		slog.InfoContext(ctx, "charge attempt", obs.TripID(c.TripID), obs.PaymentID(c.ID), "purpose", c.Purpose, "op", op,
			"state", string(c.State), "amount_minor", amount, "code", res.Code)
	}
	return err
}

// release voids the trip's hold, or just closes a charge that never held money.
func (s *Service) release(ctx context.Context, trip *store.Charge, released int64, now time.Time) func(pgx.Tx) error {
	return func(tx pgx.Tx) error {
		if trip.State.Final() {
			return nil
		}
		if err := move(trip, domain.Voided); err != nil {
			return err
		}
		if err := store.Save(ctx, tx, trip, now, nil); err != nil {
			return err
		}
		return outbox.Write(ctx, tx, chargeEvent(trip.TripID, &paymentsv1.ChargeVoided{ChargeId: trip.ID, TripId: trip.TripID,
			RiderId: trip.RiderID, ReleasedMinor: released, AtMs: now.UnixMilli()}))
	}
}

// releaseTrip ends a collection that takes no money: the trip's hold is voided and its
// charge closed.
func (s *Service) releaseTrip(ctx context.Context, trip *store.Charge, now time.Time) (CollectResult, error) {
	released := int64(0)
	if holdUsable(trip, now) {
		if err := s.PSP.Void(ctx, trip.PSPRef, "trip:"+trip.TripID+":void"); err != nil {
			return CollectResult{}, err
		}
		released = trip.Authorised
	}
	return CollectResult{Done: true}, s.Store.InTx(ctx, s.release(ctx, trip, released, now))
}

func (s *Service) collectCancel(ctx context.Context, in CollectInput, trip *store.Charge, attempt int) (CollectResult, error) {
	now := s.now()
	if in.Amount <= 0 || in.FeePayer == "PLATFORM" {
		return s.releaseTrip(ctx, trip, now)
	}
	hadHold := holdUsable(trip, now)
	fee, err := store.Ensure(ctx, s.Store.Pool, store.Charge{TripID: trip.TripID, RiderID: trip.RiderID, MethodID: trip.MethodID,
		Purpose: domain.PurposeCancelFee, State: domain.Capturing, Final: in.Amount, Key: "trip:" + trip.TripID + ":cancel-fee",
		PSP: s.PSP.Name(), ParamsVersion: in.ParamsVersion}, now)
	if err != nil {
		return CollectResult{}, err
	}
	if fee.State.Final() {
		return CollectResult{Done: true}, nil
	}
	var hold *store.Charge
	if hadHold {
		hold = trip
	}
	res, op, err := s.charge(ctx, fee, hold, in.Amount, fmt.Sprintf("trip:%s:cancel-fee:%d", trip.TripID, attempt), now)
	if err != nil {
		return CollectResult{}, err
	}
	if hadHold && (!res.OK || op != "CAPTURE") {
		// The hold could not pay the fee: release it before charging the card directly.
		if err := s.PSP.Void(ctx, trip.PSPRef, "trip:"+trip.TripID+":void"); err != nil {
			return CollectResult{}, err
		}
	}
	released := int64(0)
	if hadHold {
		released = trip.Authorised
		if res.OK && op == "CAPTURE" {
			released -= in.Amount
		}
	}
	if err := s.record(ctx, fee, res, op, in.Amount, now, s.release(ctx, trip, released, now)); err != nil || !res.OK {
		return CollectResult{Code: res.Code}, err
	}
	return CollectResult{Done: true}, nil
}

// MarkUnpaid ends a collection whose PAY-P-02 schedule is exhausted: the charges left are
// UNPAID, the rider owes a FAILED_CHARGE item and is blocked (PAY-BR-05).
func (s *Service) MarkUnpaid(ctx context.Context, in CollectInput) error {
	charges, err := store.TripCharges(ctx, s.Store.Pool, in.TripID)
	if err != nil {
		return err
	}
	now := s.now()
	var owed int64
	var rider string
	var evs []outbox.Message
	var open []*store.Charge
	for _, c := range charges {
		wanted := c.Purpose == domain.PurposeCancelFee
		if in.Kind == CollectTrip {
			wanted = c.Purpose == domain.PurposeTrip || c.Purpose == domain.PurposeTripDiff
		}
		if !wanted || c.State.Final() {
			continue
		}
		if err := move(c, domain.Unpaid); err != nil {
			return err
		}
		owed += c.Final - c.Captured
		rider = c.RiderID
		open = append(open, c)
		evs = append(evs, failed(c, "FINAL", c.FailureCode, now))
	}
	if len(open) == 0 {
		return nil
	}
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		for _, c := range open {
			if err := store.Save(ctx, tx, c, now, nil); err != nil {
				return err
			}
		}
		if in.Kind == CollectTrip {
			// Carried items no capture paid go back to OPEN: the failed charge is the trip's own.
			_, unpaid, err := store.ReleaseCarried(ctx, tx, in.TripID)
			if err != nil {
				return err
			}
			owed -= unpaid
		}
		if owed > 0 {
			if err := store.AddItem(ctx, tx, rider, domain.Item{TripID: in.TripID, Kind: domain.KindFailedCharge, Amount: owed}, now); err != nil {
				return err
			}
		}
		if err := outbox.Write(ctx, tx, evs...); err != nil {
			return err
		}
		return s.outstandingChanged(ctx, tx, rider, now)
	})
	if err == nil {
		slog.WarnContext(ctx, "trip payment unpaid: rider blocked until settled", obs.TripID(in.TripID), obs.RiderID(rider),
			"owed_minor", owed)
	}
	return err
}

// outstandingChanged queues RiderOutstandingChanged with the rider's open items.
func (s *Service) outstandingChanged(ctx context.Context, tx pgx.Tx, riderID string, now time.Time) error {
	items, err := store.OpenItems(ctx, tx, riderID)
	if err != nil {
		return err
	}
	blocked, blocking := s.params().Blocking(items)
	e := &paymentsv1.RiderOutstandingChanged{RiderId: riderID, Blocked: blocked, BlockingMinor: blocking, AtMs: now.UnixMilli()}
	for _, it := range items {
		e.Items = append(e.Items, &paymentsv1.OutstandingEntry{TripId: it.TripID, Kind: it.Kind, AmountMinor: it.Amount,
			State: it.State})
	}
	return outbox.Write(ctx, tx, outbox.Message{Topic: TopicAccount, Key: riderID, Payload: e})
}

// Outstanding is what a rider owes.
func (s *Service) Outstanding(ctx context.Context, riderID string) ([]domain.Item, bool, int64, error) {
	if uuid.Validate(riderID) != nil {
		return nil, false, 0, nil //nolint:nilerr // an id we never issued owes nothing
	}
	items, err := store.OpenItems(ctx, s.Store.Pool, riderID)
	if err != nil {
		return nil, false, 0, err
	}
	blocked, blocking := s.params().Blocking(items)
	return items, blocked, blocking, nil
}

// PayOutstanding settles everything a rider owes with one of their saved cards (PAY-BR-05).
// A retry with the same request_id returns the first answer.
func (s *Service) PayOutstanding(ctx context.Context, r *paymentsv1.PayOutstandingRequest) (*paymentsv1.PayOutstandingResponse, error) {
	const scope = "PayOutstanding"
	hash := idem.Hash(r)
	if prior, done, err := idem.Done(ctx, s.Store.Pool, scope, r.GetRequestId(), hash); err != nil || done {
		return decodePay(prior, err)
	}
	if r.GetRequestId() == "" {
		return nil, apperr.New(apperr.Invalid, "REQUEST_ID_REQUIRED", "request_id is required")
	}
	m, err := store.GetMethod(ctx, s.Store.Pool, r.GetMethodId())
	if err != nil || m.OwnerID != r.GetRiderId() || m.State != "ACTIVE" {
		return nil, apperr.New(apperr.NotFound, domain.ReasonMethodNotFound, "payment method not found")
	}
	now := s.now()
	var c *store.Charge
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var err error
		c, err = store.Ensure(ctx, tx, store.Charge{RiderID: r.GetRiderId(), MethodID: m.ID, Purpose: domain.PurposeSettlement,
			State: domain.Capturing, Key: "settle:" + r.GetRiderId() + ":" + r.GetRequestId(), PSP: s.PSP.Name()}, now)
		if err != nil || c.State != domain.Capturing {
			return err // the sweep finished an earlier try: answer from the charge
		}
		if _, err := store.ClaimItems(ctx, tx, r.GetRiderId(), c.ID); err != nil {
			return err
		}
		items, err := store.ClaimedItems(ctx, tx, c.ID)
		if err != nil {
			return err
		}
		if len(items) == 0 {
			return apperr.New(apperr.FailedPrecondition, domain.ReasonNothingDue, "nothing is owed")
		}
		c.Final = 0
		for _, it := range items {
			c.Final += it.Amount
		}
		return store.Save(ctx, tx, c, now, nil)
	})
	if err != nil {
		return nil, err
	}
	if c.MethodID != m.ID {
		return nil, apperr.New(apperr.Invalid, "IDEMPOTENCY_KEY_REUSED", "request_id was used for a different request")
	}
	if c.State != domain.Capturing {
		return payAnswer(c), nil
	}
	return s.chargeSettlement(ctx, c, m, func(tx pgx.Tx) ([]byte, bool, error) {
		return idem.Begin(ctx, tx, scope, r.GetRequestId(), hash)
	}, func(tx pgx.Tx, out []byte) error {
		return idem.Finish(ctx, tx, scope, r.GetRequestId(), out)
	})
}

// payAnswer is PayOutstanding's answer for a settlement charge that is finished.
func payAnswer(c *store.Charge) *paymentsv1.PayOutstandingResponse {
	if c.State == domain.Captured {
		return &paymentsv1.PayOutstandingResponse{ChargeId: c.ID, State: string(domain.Captured), PaidMinor: c.Captured}
	}
	return &paymentsv1.PayOutstandingResponse{ChargeId: c.ID, State: "DECLINED", FailureCode: c.FailureCode}
}

// chargeSettlement takes a claimed balance from the rider's card and finishes its items.
// The PSP key is the charge's, so calling it again after a crash takes the money once.
// begin and finish, when set, tie the answer to the caller's request_id.
func (s *Service) chargeSettlement(ctx context.Context, c *store.Charge, m *store.Method, begin func(pgx.Tx) ([]byte, bool, error),
	finish func(pgx.Tx, []byte) error) (*paymentsv1.PayOutstandingResponse, error) {
	res, err := s.call(ctx, store.Instruction{Kind: store.InsMIT, Direction: store.DirIn, Rail: s.PSP.Name(), PartyType: "RIDER",
		PartyID: c.RiderID, Amount: c.Final, Key: c.Key, SourceType: "CHARGE", SourceID: c.ID, LedgerRef: "charge:" + c.ID + ":capture"},
		func() (psp.Result, error) { return s.PSP.ChargeMIT(ctx, m.Token, c.Final, c.Key) })
	if err != nil {
		return nil, err
	}
	var out *paymentsv1.PayOutstandingResponse
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if begin != nil {
			if prior, done, err := begin(tx); err != nil || done {
				out, err = decodePay(prior, err)
				return err
			}
		}
		if err := s.finishSettlement(ctx, tx, c, res, "CHARGE_MIT", s.now()); err != nil {
			return err
		}
		out = payAnswer(c)
		if finish == nil {
			return nil
		}
		b, err := proto.Marshal(out)
		if err != nil {
			return err
		}
		return finish(tx, b)
	})
	if err != nil {
		return nil, err
	}
	slog.InfoContext(ctx, "outstanding balance payment", obs.RiderID(c.RiderID), obs.PaymentID(c.ID), "state", out.GetState(),
		"amount_minor", c.Final, "code", res.Code)
	return out, nil
}

// finishSettlement records the outcome of a balance payment, by card or hosted checkout:
// the charge, its items settled or open again, and ChargeCaptured with its allocations.
func (s *Service) finishSettlement(ctx context.Context, tx pgx.Tx, c *store.Charge, res psp.Result, op string, now time.Time) error {
	if res.OK {
		c.State, c.Captured, c.PSPRef, c.FailureCode = domain.Captured, c.Final, res.Ref, ""
	} else {
		c.State, c.FailureCode = domain.Retrying, res.Code
	}
	if err := store.Save(ctx, tx, c, now, &store.Attempt{Op: op, Result: string(c.State), Code: res.Code}); err != nil {
		return err
	}
	items, err := store.ClaimedItems(ctx, tx, c.ID)
	if err != nil {
		return err
	}
	if err := store.FinishItems(ctx, tx, c.ID, res.OK, now); err != nil || !res.OK {
		return err
	}
	trips := make([]string, 0, len(items))
	e := &paymentsv1.ChargeCaptured{ChargeId: c.ID, RiderId: c.RiderID, Purpose: c.Purpose, AmountMinor: c.Final, Psp: c.PSP,
		AtMs: now.UnixMilli()}
	for _, it := range items {
		trips = append(trips, it.TripID)
		e.Allocations = append(e.Allocations, &paymentsv1.Allocation{TripId: it.TripID, AmountMinor: it.Amount, Recovery: it.WrittenOff})
	}
	if err := store.SettleUnpaid(ctx, tx, trips, now); err != nil {
		return err
	}
	if err := outbox.Write(ctx, tx, chargeEvent(c.RiderID, e)); err != nil {
		return err
	}
	return s.outstandingChanged(ctx, tx, c.RiderID, now)
}

// stuckAfter is how long a payment step may stay unfinished before a sweep takes it up.
const stuckAfter = 5 * time.Minute

// SweepSettlements finishes balance payments whose PSP answer never arrived or was never
// recorded (job payments:settlement-sweep). Until then the rider's items stay COLLECTING:
// they are blocked and cannot pay another way.
func (s *Service) SweepSettlements(ctx context.Context) (int, error) {
	stuck, err := store.StuckSettlements(ctx, s.Store.Pool, s.now().Add(-stuckAfter), 100)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, c := range stuck {
		m, err := store.GetMethod(ctx, s.Store.Pool, c.MethodID)
		if err == nil {
			_, err = s.chargeSettlement(ctx, c, m, nil, nil)
		}
		if err != nil {
			slog.ErrorContext(ctx, "balance payment still unfinished", obs.PaymentID(c.ID), obs.Err(err))
			continue
		}
		n++
	}
	return n, nil
}

func decodePay(b []byte, err error) (*paymentsv1.PayOutstandingResponse, error) {
	if err != nil {
		return nil, err
	}
	out := &paymentsv1.PayOutstandingResponse{}
	return out, proto.Unmarshal(b, out)
}

// params is the active parameter set: the store's when there is one, else Params. Read
// it once per decision so the decision and the version it records agree.
func (s *Service) params() domain.Params {
	if s.ParamSet != nil {
		return s.ParamSet.Value()
	}
	return s.Params
}

// WriteOff writes off unpaid items older than PAY-P-10 in the accounts only (PAY-BR-17,
// TSD §5.10), a nightly job on one pod. The rider still owes them and stays blocked; a
// later payment is a recovery. It catches up on its own: it takes whatever is due.
func (s *Service) WriteOff(ctx context.Context) (int, error) {
	p := s.params()
	n := 0
	for {
		now := s.now()
		var done []store.WrittenOff
		err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
			var err error
			if done, err = store.WriteOffDue(ctx, tx, now.Add(-p.WriteOffAge), now, 200); err != nil {
				return err
			}
			riders := map[string]bool{}
			for _, w := range done {
				if err := outbox.Write(ctx, tx, chargeEvent(w.TripID, &paymentsv1.ItemWrittenOff{RiderId: w.RiderID, TripId: w.TripID,
					Kind: w.Kind, AmountMinor: w.Amount, ParamsVersion: p.Ref, AtMs: now.UnixMilli()})); err != nil {
					return err
				}
				riders[w.RiderID] = true
			}
			for r := range riders {
				if err := s.outstandingChanged(ctx, tx, r, now); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return n, err
		}
		for _, w := range done {
			slog.InfoContext(ctx, "unpaid balance written off in the accounts", obs.TripID(w.TripID), "amount_minor", w.Amount)
		}
		n += len(done)
		if len(done) < 200 {
			return n, nil
		}
	}
}
