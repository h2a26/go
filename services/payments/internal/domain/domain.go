// Package domain holds the payments rules that need no I/O: the charge state machine
// (payments-ledger TSD §5.1), the PAY-P parameters, the driver debt rule (§5.5) and what
// makes a rider's balance blocking (PAY-BR-05).
package domain

import (
	"errors"
	"fmt"
	"time"

	"github.com/h2a26/go/internal/apperr"
)

// Charge purposes.
const (
	PurposeTrip       = "TRIP"
	PurposeTripDiff   = "TRIP_DIFF"
	PurposeCancelFee  = "CANCEL_FEE"
	PurposeSettlement = "RIDER_SETTLEMENT"
)

// Charge states (TSD §5.1). CAPTURING is a charge with no hold being collected by a
// merchant-initiated charge.
type State string

const (
	Authorizing State = "AUTHORIZING"
	Authorized  State = "AUTHORIZED"
	AuthFailed  State = "AUTH_FAILED"
	Capturing   State = "CAPTURING"
	Retrying    State = "RETRYING"
	Captured    State = "CAPTURED"
	Unpaid      State = "UNPAID"
	Settled     State = "SETTLED"
	Voided      State = "VOIDED"
)

var transitions = map[State][]State{
	Authorizing: {Authorized, AuthFailed},
	Authorized:  {Captured, Retrying, Voided},
	AuthFailed:  {Captured, Retrying, Voided},
	Capturing:   {Captured, Retrying},
	Retrying:    {Captured, Retrying, Unpaid, Voided},
	Unpaid:      {Settled},
}

// Reasons (ErrorInfo.reason).
const (
	ReasonIllegalTransition = "ILLEGAL_TRANSITION"
	ReasonMethodNotFound    = "PAYMENT_METHOD_NOT_FOUND"
	ReasonSetupNotDone      = "SETUP_NOT_COMPLETED"
	ReasonSetupNotFound     = "SETUP_SESSION_NOT_FOUND"
	ReasonCardAddLimited    = "CARD_ADD_LIMITED"       // SAF-BR-06
	ReasonCardNotAuthed     = "CARD_NOT_AUTHENTICATED" // a step-up setup without 3-D Secure
	ReasonNothingDue        = "NOTHING_DUE"
	ReasonPSPDeclined       = "PSP_DECLINED"
	ReasonMethodNotCapable  = "METHOD_NOT_CAPABLE"
	ReasonChargeNotFound    = "CHARGE_NOT_FOUND"
)

// Transition checks a state change; staying in RETRYING records another attempt.
func Transition(from, to State) error {
	for _, s := range transitions[from] {
		if s == to {
			return nil
		}
	}
	return apperr.New(apperr.FailedPrecondition, ReasonIllegalTransition, fmt.Sprintf("charge cannot go from %s to %s", from, to))
}

// Final reports whether a charge needs nothing more from a workflow.
func (s State) Final() bool {
	return s == Captured || s == Unpaid || s == Settled || s == Voided
}

// Params are the PAY-P parameters payments uses (FSD §4).
type Params struct {
	HoldBufferPct int64           // PAY-P-01: 120 = 1.2× the upfront total
	Schedule      []time.Duration // PAY-P-02: wait before each collection attempt
	DebtLimit     int64           // PAY-P-05, sen
	DebtBlock     time.Duration   // PAY-P-06
	CarriedLimit  int64           // PAY-P-08, sen
	WriteOffAge   time.Duration   // PAY-P-10
	// Refunds are PAY-P-09 and PAY-P-11..15 (refund.go).
	Refunds RefundParams
	// Recon is PAY-P-18 and PAY-P-20 (TSD §5.13).
	Recon ReconParams
	// Payouts are PAY-P-03, PAY-P-04 and PAY-P-21 (TSD §5.14).
	Payouts PayoutParams
	// Collections are PAY-P-22..24 (TSD §5.15).
	Collections CollectionParams
	// Ref is the active version's reference (payments@/v3), filled in by the parameter
	// store and never stored in the set's body.
	Ref string `json:"-"`
}

// DefaultParams are the FSD's values.
func DefaultParams() Params {
	return Params{HoldBufferPct: 120, Schedule: []time.Duration{0, time.Hour, 24 * time.Hour, 72 * time.Hour},
		DebtLimit: 10_000, DebtBlock: 72 * time.Hour, CarriedLimit: 2_000, WriteOffAge: 90 * 24 * time.Hour,
		Refunds: DefaultRefundParams(), Recon: DefaultReconParams(), Payouts: DefaultPayoutParams()}
}

// PayoutParams are the payout rules (TSD §5.14). A version stored before E3 reads as zero,
// which means the defaults.
type PayoutParams struct {
	// MinPayout is PAY-P-03 in sen: a smaller amount waits for a later batch.
	MinPayout int64
	// CoolOff is PAY-P-04: how long a new bank account waits before it is paid.
	CoolOff time.Duration
	// BatchAfter is PAY-P-21: how long after a day's midnight (MYT) its batch is made,
	// once the ledger has closed the day.
	BatchAfter time.Duration
}

// DefaultPayoutParams are the FSD's values.
func DefaultPayoutParams() PayoutParams {
	return PayoutParams{MinPayout: 1_000, CoolOff: 24 * time.Hour, BatchAfter: 26 * time.Hour}
}

// Effective fills what a version stored before E3 left zero.
func (p PayoutParams) Effective() PayoutParams {
	d := DefaultPayoutParams()
	if p.MinPayout == 0 {
		p.MinPayout = d.MinPayout
	}
	if p.CoolOff == 0 {
		p.CoolOff = d.CoolOff
	}
	if p.BatchAfter == 0 {
		p.BatchAfter = d.BatchAfter
	}
	return p
}

// Validate refuses payout rules that would pay too eagerly.
func (p PayoutParams) Validate() error {
	switch {
	case p.MinPayout < 0 || p.MinPayout > 1_000_000:
		return errors.New("MinPayout must be RM 0 to RM 10,000 (PAY-P-03)")
	case p.CoolOff < 0 || p.CoolOff > 30*24*time.Hour:
		return errors.New("CoolOff must be at most 30 days (PAY-P-04)")
	case p.BatchAfter != 0 && (p.BatchAfter < 24*time.Hour || p.BatchAfter > 48*time.Hour):
		return errors.New("BatchAfter must be 24h to 48h after the day's midnight (PAY-P-21)")
	}
	return nil
}

// ReconParams are reconciliation's windows and calendar (PAY-P-18, PAY-P-20). A version
// stored before they existed reads as zero, which means the defaults.
type ReconParams struct {
	// SettlementDays: business days after acceptance by which the settlement report must
	// list a movement.
	SettlementDays int
	// BankDays: business days after a batch's value date by which the bank must show it.
	BankDays int
	// Holidays are the dates (YYYY-MM-DD) besides weekends when rails do not settle.
	Holidays []string
}

// DefaultReconParams are the FSD's values.
func DefaultReconParams() ReconParams { return ReconParams{SettlementDays: 3, BankDays: 1} }

// Effective fills what a version stored before E2 left zero.
func (r ReconParams) Effective() ReconParams {
	d := DefaultReconParams()
	if r.SettlementDays == 0 {
		r.SettlementDays = d.SettlementDays
	}
	if r.BankDays == 0 {
		r.BankDays = d.BankDays
	}
	return r
}

// HolidaySet is Holidays as a set.
func (r ReconParams) HolidaySet() map[string]bool {
	m := make(map[string]bool, len(r.Holidays))
	for _, h := range r.Holidays {
		m[h] = true
	}
	return m
}

// Validate keeps the windows sensible and the holidays dates.
func (r ReconParams) Validate() error {
	if r.SettlementDays < 0 || r.SettlementDays > 15 || r.BankDays < 0 || r.BankDays > 10 {
		return errors.New("Recon.SettlementDays is 1 to 15 and Recon.BankDays 1 to 10 (0 means the default)")
	}
	for _, h := range r.Holidays {
		if _, err := time.Parse(time.DateOnly, h); err != nil {
			return fmt.Errorf("Recon.Holidays: %q is not YYYY-MM-DD", h)
		}
	}
	return nil
}

// Hold is the amount to pre-authorise for an upfront total, rounded up to the sen.
func (p Params) Hold(upfront int64) int64 { return (upfront*p.HoldBufferPct + 99) / 100 }

// Debt is a driver's commission-debt status (PAY-BR-09).
type Debt struct {
	NetDebt        int64
	OverLimitSince time.Time
	CashAllowed    bool
	OnlineBlocked  bool
	// ParamsVersion is the parameter set version the limits came from (ADR-0018).
	ParamsVersion string
}

// NoDebt is the status of a driver payments has never seen.
var NoDebt = Debt{CashAllowed: true}

// Evaluate applies TSD §5.5 to a driver's ledger position: cash trips stop above the
// limit, and going online stops once the debt has stayed above it for PAY-P-06. changed
// is true when a flag the other services act on changed.
func (p Params) Evaluate(prev Debt, payable, receivable int64, now time.Time) (next Debt, changed bool) {
	next.NetDebt, next.ParamsVersion = max(0, receivable-payable), p.Ref
	next.CashAllowed = next.NetDebt <= p.DebtLimit
	if !next.CashAllowed {
		next.OverLimitSince = prev.OverLimitSince
		if next.OverLimitSince.IsZero() {
			next.OverLimitSince = now
		}
		next.OnlineBlocked = now.Sub(next.OverLimitSince) >= p.DebtBlock
	}
	return next, next.CashAllowed != prev.CashAllowed || next.OnlineBlocked != prev.OnlineBlocked
}

// Item is one open entry of what a rider owes.
type Item struct {
	TripID string
	Kind   string // FAILED_CHARGE
	Amount int64
	State  string
	Opened time.Time
	// WrittenOff: written off in the accounts (PAY-BR-17); still owed, and paying it is a
	// recovery.
	WrittenOff bool
}

// Outstanding kinds.
const (
	KindFailedCharge = "FAILED_CHARGE"
	KindCarriedFee   = "CARRIED_FEE"
)

// Blocking says whether open items stop the rider booking (PAY-BR-05): any failed charge,
// or carried fees above PAY-P-08. blocking is what they must pay to book again.
func (p Params) Blocking(items []Item) (blocked bool, blocking int64) {
	var failed, carried int64
	anyFailed := false
	for _, it := range items {
		switch it.Kind {
		case KindFailedCharge:
			failed += it.Amount
			anyFailed = true
		case KindCarriedFee:
			carried += it.Amount
		}
	}
	if carried > p.CarriedLimit {
		return true, failed + carried
	}
	return anyFailed, failed
}

// Validate refuses a set that would break collection (ADR-0018): the hold covers the
// upfront total, and there is at least one capture attempt, the first without a wait.
func (p Params) Validate() error {
	switch {
	case p.HoldBufferPct < 100:
		return errors.New("HoldBufferPct below 100 would hold less than the upfront total")
	case len(p.Schedule) == 0 || p.Schedule[0] != 0:
		return errors.New("the capture schedule needs at least one attempt, the first at 0s (PAY-P-02)")
	case p.DebtLimit <= 0 || p.DebtBlock <= 0:
		return errors.New("DebtLimit and DebtBlock must be positive")
	case p.WriteOffAge < 30*24*time.Hour:
		return errors.New("WriteOffAge (PAY-P-10) below 30 days would write off balances still being collected")
	}
	if err := p.Collections.Validate(); err != nil {
		return err
	}
	if err := p.Payouts.Validate(); err != nil {
		return err
	}
	if err := p.Recon.Validate(); err != nil {
		return err
	}
	return p.Refunds.Validate()
}

// AllocateCarried splits a capture of a trip that is collecting carried items (PAY-BR-13,
// TSD §5.4): the items come first, oldest first, each one only whole; the rest is the
// trip's own. An item the amount cannot cover whole is left for a later capture.
func AllocateCarried(amount int64, collecting []Item) (paid []Item, rest int64) {
	rest = amount
	for _, it := range collecting {
		if it.Amount <= rest {
			paid = append(paid, it)
			rest -= it.Amount
		}
	}
	return paid, rest
}
