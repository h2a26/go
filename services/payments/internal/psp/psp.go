// Package psp is the payment provider port (payments-ledger TSD §2.3), cut to what the
// built features use: hosted card setup, authorise, capture, void, merchant-initiated
// charges and refunds. Every mutating call carries an idempotency key; a declined payment is a Result
// with OK false, and an error means the outcome is unknown and the call may be retried
// with the same key.
package psp

import (
	"context"
	"time"
)

// Caps are what a method kind supports; rules check these, never method names.
type Caps struct {
	PreAuth   bool `json:"supports_preauth"`
	Recurring bool `json:"supports_recurring"`
	Refund    bool `json:"supports_refund"`
}

// Setup is a hosted card-entry session.
type Setup struct {
	ID        string
	URL       string
	ExpiresAt time.Time
}

// Card is what the PSP returns once a card is saved: a token, never the number.
type Card struct {
	Token             string
	Brand, Last4      string
	ExpMonth, ExpYear int
	Fingerprint       string
	// Authenticated is true when the cardholder passed 3-D Secure on the setup.
	Authenticated bool
}

// SetupOptions shape a hosted setup.
type SetupOptions struct {
	// ThreeDS asks the PSP to authenticate the cardholder (3-D Secure) before saving the
	// card: trust-safety's STEP_UP (SAF-BR-06).
	ThreeDS bool
}

// Result is a payment call's outcome.
type Result struct {
	OK bool
	// Ref is the PSP's reference: the hold for Authorise, the payment otherwise.
	Ref string
	// Code is the decline reason when OK is false.
	Code      string
	ExpiresAt time.Time // a hold's expiry
}

// PSP is a payment provider.
type PSP interface {
	Name() string
	Caps(kind string) Caps
	CreateSetup(ctx context.Context, ownerID string, opts SetupOptions) (Setup, error)
	// SetupResult returns the saved card; done is false while the rider has not finished.
	SetupResult(ctx context.Context, sessionID string) (card Card, done bool, err error)
	Authorise(ctx context.Context, token string, amount int64, key string) (Result, error)
	// Capture takes amount (at most the hold) from a hold and releases the rest.
	Capture(ctx context.Context, holdRef string, amount int64, key string) (Result, error)
	Void(ctx context.Context, holdRef, key string) error
	ChargeMIT(ctx context.Context, token string, amount int64, key string) (Result, error)
	// Refund gives back amount (at most what was taken, less earlier refunds) of the
	// payment ref: a captured hold or a charge.
	Refund(ctx context.Context, ref string, amount int64, key string) (Result, error)
}

// Registry holds the adapters by name (PAY-P-15 routes method kinds to them). A charge
// records its adapter, and every later call on it goes back to that one.
type Registry map[string]PSP

// Get returns the named adapter.
func (r Registry) Get(name string) (PSP, bool) {
	p, ok := r[name]
	return p, ok
}

// Checkout is a hosted FPX or DuitNow payment page (TSD §5.15, slice E4a).
type Checkout struct {
	ID        string
	URL       string
	ExpiresAt time.Time
}

// Checkouts is the optional hosted-payment part of a provider: the payer pays on its page,
// and the result is read back. Creating with the same key returns the same checkout.
// DisputeEvent is one step of a cardholder's dispute in the provider's feed (E4b).
type DisputeEvent struct {
	Seq        int64
	CaseID     string
	PaymentRef string
	// OPENED (the amount and fee were taken), WON (the amount came back) or LOST.
	State       string
	Amount, Fee int64
	Reason      string
	DueAt, At   time.Time
}

// Dispute feed states.
const (
	DisputeOpened = "OPENED"
	DisputeWon    = "WON"
	DisputeLost   = "LOST"
)

// Disputes is a provider's chargeback interface (PAY-BR-33, 34): a feed of dispute events
// in order, and the two answers to a case.
type Disputes interface {
	// Rail is the provider's name, as on its payments.
	Rail() string
	// Disputes returns the events after seq, oldest first.
	Disputes(ctx context.Context, after int64) ([]DisputeEvent, error)
	// SubmitEvidence contests the case with pack (JSON); repeating it is harmless.
	SubmitEvidence(ctx context.Context, caseID string, pack []byte) error
	// AcceptDispute concedes the case; repeating it is harmless.
	AcceptDispute(ctx context.Context, caseID string) error
}

type Checkouts interface {
	CreateCheckout(ctx context.Context, method string, amount int64, key string, ttl time.Duration) (Checkout, error)
	// CheckoutResult is the outcome once the payer finished: OK with the payment's ref, or
	// declined with a code; done is false while they have not.
	CheckoutResult(ctx context.Context, id string) (res Result, done bool, err error)
}
