package domain

import (
	"errors"
	"time"
)

// Collections (slice E4, TSD §5.15; PAY-BR-32, 34).

// Checkout purposes, methods and states.
const (
	PurposeRiderOutstanding = "RIDER_OUTSTANDING"
	PurposeDriverDebt       = "DRIVER_DEBT"
	MethodFPX               = "FPX"
	MethodDuitNow           = "DUITNOW"
	CheckoutOpen            = "OPEN"
	CheckoutPaid            = "PAID"
	CheckoutFailed          = "FAILED"
	CheckoutExpired         = "EXPIRED"
	// ReasonDebtAmount: a driver's payment below PAY-P-22 (unless the whole debt) or above the debt.
	ReasonDebtAmount = "DEBT_AMOUNT"
	// ReasonCheckoutMethod: not FPX or DuitNow.
	ReasonCheckoutMethod = "CHECKOUT_METHOD"
	// ReasonCheckoutNotFound: no such checkout, or not the caller's.
	ReasonCheckoutNotFound = "CHECKOUT_NOT_FOUND"
	// ReasonCheckoutUnavailable: the provider offers no hosted checkout.
	ReasonCheckoutUnavailable = "CHECKOUT_UNAVAILABLE"
)

// Chargeback states (PAY-BR-33): OPEN → SUBMITTED → WON | LOST, or OPEN → ACCEPTED → LOST.
const (
	ChargebackOpen      = "OPEN"
	ChargebackSubmitted = "SUBMITTED"
	ChargebackAccepted  = "ACCEPTED"
	ChargebackWon       = "WON"
	ChargebackLost      = "LOST"
	// AnsweredBySystem marks a pack the dispute-submit job sent.
	AnsweredBySystem = "SYSTEM"
	// RemovedChargeback is why a card was removed after a lost dispute.
	RemovedChargeback = "CHARGEBACK"
	// ReasonChargebackNotFound: no such chargeback.
	ReasonChargebackNotFound = "CHARGEBACK_NOT_FOUND"
	// ReasonChargebackNotOpen: the case was already answered or closed.
	ReasonChargebackNotOpen = "CHARGEBACK_NOT_OPEN"
)

// CollectionParams are PAY-P-22..24. A version stored before E4 reads as zero, which means
// the defaults.
type CollectionParams struct {
	// MinDebtPayment is PAY-P-22 in sen.
	MinDebtPayment int64
	// CheckoutTTL is PAY-P-23.
	CheckoutTTL time.Duration
	// EvidenceLead is PAY-P-24: how long before a dispute's deadline its evidence goes.
	EvidenceLead time.Duration
}

// DefaultCollectionParams are the FSD's values.
func DefaultCollectionParams() CollectionParams {
	return CollectionParams{MinDebtPayment: 1_000, CheckoutTTL: 30 * time.Minute, EvidenceLead: 24 * time.Hour}
}

// Effective fills what an older version left zero.
func (p CollectionParams) Effective() CollectionParams {
	d := DefaultCollectionParams()
	if p.MinDebtPayment == 0 {
		p.MinDebtPayment = d.MinDebtPayment
	}
	if p.CheckoutTTL == 0 {
		p.CheckoutTTL = d.CheckoutTTL
	}
	if p.EvidenceLead == 0 {
		p.EvidenceLead = d.EvidenceLead
	}
	return p
}

// Validate refuses values outside sensible bounds.
func (p CollectionParams) Validate() error {
	switch {
	case p.MinDebtPayment < 0 || p.MinDebtPayment > 100_000:
		return errors.New("MinDebtPayment must be RM 0 to RM 1,000 (PAY-P-22)")
	case p.CheckoutTTL < 0 || p.CheckoutTTL > 24*time.Hour:
		return errors.New("CheckoutTTL must be at most a day (PAY-P-23)")
	case p.EvidenceLead < 0 || p.EvidenceLead > 7*24*time.Hour:
		return errors.New("EvidenceLead must be at most 7 days (PAY-P-24)")
	}
	return nil
}

// DebtPayment is what a driver with debt pays when they ask for want (0: all of it).
func (p CollectionParams) DebtPayment(debt, want int64) (int64, bool) {
	p = p.Effective()
	if want == 0 {
		want = debt
	}
	if debt <= 0 || want > debt || want <= 0 || (want < p.MinDebtPayment && want != debt) {
		return 0, false
	}
	return want, true
}
