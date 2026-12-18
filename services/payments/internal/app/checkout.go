package app

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/psp"
	"github.com/h2a26/go/services/payments/internal/store"
)

// Paying what is owed by FPX or DuitNow (slice E4a, TSD §5.15, PAY-BR-32).

// Checkout is one row of checkouts.
type Checkout struct {
	ID, OwnerType, OwnerID, Purpose, Method string
	Amount                                  int64
	PSP, PSPCheckout, URL, ChargeID         string
	State, FailureCode, PSPRef              string
	ExpiresAt                               time.Time
}

const checkoutCols = `id::text, owner_type, owner_id::text, purpose, method, amount_minor, psp, psp_checkout, url,
	coalesce(charge_id::text, ''), state, coalesce(failure_code, ''), coalesce(psp_ref, ''), expires_at`

func scanCheckout(row pgx.Row) (*Checkout, error) {
	var c Checkout
	err := row.Scan(&c.ID, &c.OwnerType, &c.OwnerID, &c.Purpose, &c.Method, &c.Amount, &c.PSP, &c.PSPCheckout, &c.URL,
		&c.ChargeID, &c.State, &c.FailureCode, &c.PSPRef, &c.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(apperr.NotFound, domain.ReasonCheckoutNotFound, "checkout not found")
	}
	return &c, err
}

// CheckoutProto is a checkout as the API shows it.
func CheckoutProto(c *Checkout) *paymentsv1.Checkout {
	out := &paymentsv1.Checkout{CheckoutId: c.ID, Purpose: c.Purpose, Method: c.Method, AmountMinor: c.Amount, State: c.State,
		ExpiresAtMs: c.ExpiresAt.UnixMilli(), FailureCode: c.FailureCode}
	if c.State == domain.CheckoutOpen {
		out.Url = c.URL
	}
	return out
}

func (s *Service) checkouts() (psp.Checkouts, error) {
	co, ok := s.PSP.(psp.Checkouts)
	if !ok {
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonCheckoutUnavailable, "no hosted checkout is available")
	}
	return co, nil
}

// CreateCheckout opens a hosted FPX or DuitNow payment of what the owner owes: a rider's
// whole balance (its items held by a settlement charge until the checkout ends) or a
// driver's debt, any part of at least PAY-P-22. A replay of request_id returns the same.
func (s *Service) CreateCheckout(ctx context.Context, r *paymentsv1.CreateCheckoutRequest) (*Checkout, error) {
	if r.GetRequestId() == "" {
		return nil, apperr.New(apperr.Invalid, "REQUEST_ID_REQUIRED", "request_id is required")
	}
	if r.GetMethod() != domain.MethodFPX && r.GetMethod() != domain.MethodDuitNow {
		return nil, apperr.New(apperr.Invalid, domain.ReasonCheckoutMethod, "method is FPX or DUITNOW")
	}
	if uuid.Validate(r.GetOwnerId()) != nil || (r.GetOwnerType() != "RIDER" && r.GetOwnerType() != "DRIVER") ||
		!authn.Owns(ctx, r.GetOwnerId()) {
		return nil, apperr.New(apperr.Invalid, "", "owner_type is RIDER or DRIVER and owner_id the caller")
	}
	if c := authn.FromContext(ctx); c != nil && !strings.EqualFold(c.Role, r.GetOwnerType()) {
		return nil, apperr.New(apperr.PermissionDenied, authn.ReasonWrongRole, "owner_type is not the caller's role")
	}
	if c, err := scanCheckout(s.Store.Pool.QueryRow(ctx, "SELECT "+checkoutCols+" FROM checkouts WHERE request_id = $1",
		r.GetRequestId())); err == nil {
		if c.OwnerID != r.GetOwnerId() {
			return nil, apperr.New(apperr.Invalid, "", "request_id already used")
		}
		return c, nil
	} else if apperr.KindOf(err) != apperr.NotFound {
		return nil, err
	}
	co, err := s.checkouts()
	if err != nil {
		return nil, err
	}
	p := s.params().Collections.Effective()
	now := s.now()
	c := &Checkout{ID: uuid.Must(uuid.NewV7()).String(), OwnerType: r.GetOwnerType(), OwnerID: r.GetOwnerId(), Method: r.GetMethod(),
		PSP: s.PSP.Name(), State: domain.CheckoutOpen}
	if c.OwnerType == "DRIVER" {
		payable, receivable, err := s.Ledger.Position(ctx, c.OwnerID)
		if err != nil {
			return nil, err
		}
		debt := receivable - payable
		if debt <= 0 {
			return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonNothingDue, "no commission debt is owed")
		}
		amount, ok := p.DebtPayment(debt, r.GetAmountMinor())
		if !ok {
			return nil, apperr.New(apperr.Invalid, domain.ReasonDebtAmount,
				"pay the whole debt, or at least the smallest payment and at most the debt")
		}
		c.Purpose, c.Amount = domain.PurposeDriverDebt, amount
	}
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if c.OwnerType == "RIDER" {
			ch, err := store.Ensure(ctx, tx, store.Charge{RiderID: c.OwnerID, Purpose: domain.PurposeSettlement, State: domain.Capturing,
				Key: "checkout:" + c.ID, PSP: s.PSP.Name()}, now)
			if err != nil {
				return err
			}
			items, err := store.ClaimItems(ctx, tx, c.OwnerID, ch.ID)
			if err != nil {
				return err
			}
			if len(items) == 0 {
				return apperr.New(apperr.FailedPrecondition, domain.ReasonNothingDue, "nothing is owed")
			}
			ch.Final = 0
			for _, it := range items {
				ch.Final += it.Amount
			}
			if err := store.Save(ctx, tx, ch, now, nil); err != nil {
				return err
			}
			c.Purpose, c.Amount, c.ChargeID = domain.PurposeRiderOutstanding, ch.Final, ch.ID
		}
		// The page is opened inside the transaction: a failure leaves no row and no claimed
		// items, and the provider's checkout, keyed by ours, is simply never used.
		page, err := co.CreateCheckout(ctx, c.Method, c.Amount, "checkout:"+c.ID, p.CheckoutTTL)
		if err != nil {
			return err
		}
		c.PSPCheckout, c.URL, c.ExpiresAt = page.ID, page.URL, page.ExpiresAt.UTC()
		var charge any
		if c.ChargeID != "" {
			charge = c.ChargeID
		}
		_, err = tx.Exec(ctx, `INSERT INTO checkouts (id, owner_type, owner_id, purpose, method, amount_minor, psp, psp_checkout, url,
			charge_id, state, request_id, expires_at, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'OPEN', $11, $12, $13, $13)`,
			c.ID, c.OwnerType, c.OwnerID, c.Purpose, c.Method, c.Amount, c.PSP, c.PSPCheckout, c.URL, charge, r.GetRequestId(),
			c.ExpiresAt, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	slog.InfoContext(ctx, "checkout opened", "checkout_id", c.ID, "purpose", c.Purpose, "method", c.Method, "amount_minor", c.Amount)
	return c, nil
}

// GetCheckout returns the caller's checkout after asking the provider how it went.
func (s *Service) GetCheckout(ctx context.Context, id string) (*Checkout, error) {
	if uuid.Validate(id) != nil {
		return nil, apperr.New(apperr.NotFound, domain.ReasonCheckoutNotFound, "checkout not found")
	}
	c, err := scanCheckout(s.Store.Pool.QueryRow(ctx, "SELECT "+checkoutCols+" FROM checkouts WHERE id = $1", id))
	if err != nil {
		return nil, err
	}
	if !authn.Owns(ctx, c.OwnerID) {
		return nil, apperr.New(apperr.NotFound, domain.ReasonCheckoutNotFound, "checkout not found")
	}
	if c.State != domain.CheckoutOpen {
		return c, nil
	}
	return s.settleCheckout(ctx, c.ID)
}

// SweepCheckouts applies the outcome of every open checkout and expires lapsed ones (job
// payments:checkout-sweep).
func (s *Service) SweepCheckouts(ctx context.Context) (int, error) {
	rows, err := s.Store.Pool.Query(ctx, `SELECT id::text FROM checkouts WHERE state = 'OPEN' ORDER BY created_at LIMIT 500`)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		c, err := s.settleCheckout(ctx, id)
		if err != nil {
			return n, err
		}
		if c.State != domain.CheckoutOpen {
			n++
		}
	}
	return n, nil
}

// settleCheckout asks the provider and, once it answered or the checkout lapsed, applies
// the outcome in one transaction: once, whoever gets there first.
func (s *Service) settleCheckout(ctx context.Context, id string) (*Checkout, error) {
	co, err := s.checkouts()
	if err != nil {
		return nil, err
	}
	c, err := scanCheckout(s.Store.Pool.QueryRow(ctx, "SELECT "+checkoutCols+" FROM checkouts WHERE id = $1", id))
	if err != nil || c.State != domain.CheckoutOpen {
		return c, err
	}
	res, done, err := co.CheckoutResult(ctx, c.PSPCheckout)
	now := s.now()
	lapsed := now.After(c.ExpiresAt)
	switch {
	case apperr.KindOf(err) == apperr.NotFound && lapsed:
		res = psp.Result{Code: "EXPIRED"} // the provider forgot it (a stand-in restart)
	case err != nil:
		return nil, err
	case !done && !lapsed:
		return c, nil
	case !done:
		res = psp.Result{Code: "EXPIRED"}
	}
	if res.OK {
		if _, err := s.call(ctx, store.Instruction{Kind: store.InsCollection, Direction: store.DirIn, Rail: c.PSP, PartyType: c.OwnerType,
			PartyID: c.OwnerID, Amount: c.Amount, Key: "checkout:" + c.ID, SourceType: "CHECKOUT", SourceID: c.ID,
			LedgerRef: collectionRef(c)}, func() (psp.Result, error) { return res, nil }); err != nil {
			return nil, err
		}
	}
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var state string
		if err := tx.QueryRow(ctx, `SELECT state FROM checkouts WHERE id = $1 FOR UPDATE`, c.ID).Scan(&state); err != nil {
			return err
		}
		if state != domain.CheckoutOpen {
			c.State = state
			return nil
		}
		switch {
		case res.OK:
			c.State, c.PSPRef = domain.CheckoutPaid, res.Ref
		case res.Code == "EXPIRED":
			c.State, c.FailureCode = domain.CheckoutExpired, res.Code
		default:
			c.State, c.FailureCode = domain.CheckoutFailed, res.Code
		}
		if _, err := tx.Exec(ctx, `UPDATE checkouts SET state = $2, failure_code = nullif($3, ''), psp_ref = nullif($4, ''),
			updated_at = $5 WHERE id = $1`, c.ID, c.State, c.FailureCode, c.PSPRef, now); err != nil {
			return err
		}
		if c.Purpose == domain.PurposeRiderOutstanding {
			return s.finishRiderCheckout(ctx, tx, c, now)
		}
		if !res.OK {
			return nil
		}
		return outbox.Write(ctx, tx, chargeEvent(c.OwnerID, &paymentsv1.DriverDebtPaid{CheckoutId: c.ID, DriverId: c.OwnerID,
			AmountMinor: c.Amount, Psp: c.PSP, PspRef: c.PSPRef, Method: c.Method, AtMs: now.UnixMilli()}))
	})
	if err == nil {
		slog.InfoContext(ctx, "checkout finished", "checkout_id", c.ID, "purpose", c.Purpose, "state", c.State,
			"code", c.FailureCode, "amount_minor", c.Amount)
	}
	return c, err
}

func collectionRef(c *Checkout) string {
	if c.Purpose == domain.PurposeRiderOutstanding {
		return "charge:" + c.ChargeID + ":capture"
	}
	return "debt:" + c.ID + ":paid"
}

// finishRiderCheckout settles or releases the rider's items, as PayOutstanding does.
func (s *Service) finishRiderCheckout(ctx context.Context, tx pgx.Tx, c *Checkout, now time.Time) error {
	ch, err := store.ChargeByID(ctx, tx, c.ChargeID)
	if err != nil {
		return err
	}
	ok := c.State == domain.CheckoutPaid
	if ok {
		ch.State, ch.Captured, ch.PSPRef = domain.Captured, ch.Final, c.PSPRef
	} else {
		ch.State, ch.FailureCode = domain.Retrying, c.FailureCode
	}
	if err := store.Save(ctx, tx, ch, now, &store.Attempt{Op: "CHECKOUT_" + c.Method, Result: string(ch.State), Code: c.FailureCode}); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT trip_id::text, kind, amount_minor, state, opened_at, written_off_at IS NOT NULL
		FROM rider_outstanding WHERE collecting_charge_id = $1 ORDER BY opened_at, trip_id`, ch.ID)
	if err != nil {
		return err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[domain.Item])
	if err != nil {
		return err
	}
	if err := store.FinishItems(ctx, tx, ch.ID, ok, now); err != nil {
		return err
	}
	if !ok {
		return nil
	}
	trips := make([]string, 0, len(items))
	e := &paymentsv1.ChargeCaptured{ChargeId: ch.ID, RiderId: ch.RiderID, Purpose: ch.Purpose, AmountMinor: ch.Final, Psp: ch.PSP,
		AtMs: now.UnixMilli()}
	for _, it := range items {
		trips = append(trips, it.TripID)
		e.Allocations = append(e.Allocations, &paymentsv1.Allocation{TripId: it.TripID, AmountMinor: it.Amount, Recovery: it.WrittenOff})
	}
	if err := store.SettleUnpaid(ctx, tx, trips, now); err != nil {
		return err
	}
	if err := outbox.Write(ctx, tx, chargeEvent(ch.RiderID, e)); err != nil {
		return err
	}
	slog.InfoContext(ctx, "outstanding balance paid by checkout", obs.RiderID(ch.RiderID), obs.PaymentID(ch.ID))
	return s.outstandingChanged(ctx, tx, ch.RiderID, now)
}
