package app

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/psp"
	"github.com/h2a26/go/services/payments/internal/store"
)

// CreateSetup opens a PSP-hosted card entry (PAY-FR-01): we only ever receive a token. A
// rider's setup is first checked against card testing (SAF-BR-06): STEP_UP asks the PSP for
// 3-D Secure, DENY refuses it.
func (s *Service) CreateSetup(ctx context.Context, ownerID, ownerType, kind, deviceID string) (store.Session, error) {
	if _, err := uuid.Parse(ownerID); err != nil {
		return store.Session{}, apperr.New(apperr.Invalid, "", "owner_id is not a UUID")
	}
	if kind == "" {
		kind = "CARD"
	}
	if ownerType == "" {
		ownerType = "RIDER"
	}
	if kind != "CARD" || (ownerType != "RIDER" && ownerType != "DRIVER") {
		return store.Session{}, apperr.New(apperr.Invalid, domain.ReasonMethodNotCapable, "only CARD for RIDER or DRIVER")
	}
	stepUp := false
	if ownerType == "RIDER" {
		switch d, _ := s.risk(ctx, ownerID, deviceID, "ADD_CARD"); d {
		case "DENY":
			return store.Session{}, apperr.New(apperr.FailedPrecondition, domain.ReasonCardAddLimited,
				"too many attempts to add a card; try again later")
		case "STEP_UP":
			stepUp = true
		}
	}
	st, err := s.PSP.CreateSetup(ctx, ownerID, psp.SetupOptions{ThreeDS: stepUp})
	if err != nil {
		return store.Session{}, err
	}
	id, _ := uuid.NewV7()
	sess := store.Session{ID: id.String(), OwnerID: ownerID, OwnerType: ownerType, Kind: kind, PSP: s.PSP.Name(),
		PSPSession: st.ID, State: "OPEN", ExpiresAt: st.ExpiresAt, StepUp: stepUp}
	if err := store.InsertSession(ctx, s.Store.Pool, sess, s.now()); err != nil {
		return store.Session{}, err
	}
	sess.PSPSession = st.URL // the caller gets the link, not the PSP's id
	return sess, nil
}

// ConfirmMethod saves the card a finished setup session produced. Confirming twice
// returns the same method.
func (s *Service) ConfirmMethod(ctx context.Context, sessionID, ownerID string) (*store.Method, error) {
	if _, err := uuid.Parse(sessionID); err != nil {
		return nil, apperr.New(apperr.NotFound, domain.ReasonSetupNotFound, "setup session not found")
	}
	sess, err := store.LockSession(ctx, s.Store.Pool, sessionID, ownerID)
	if err != nil {
		return nil, err
	}
	if sess.State == "CONFIRMED" {
		return store.GetMethod(ctx, s.Store.Pool, sess.MethodID)
	}
	now := s.now()
	if now.After(sess.ExpiresAt) {
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonSetupNotDone, "setup session expired")
	}
	card, done, err := s.PSP.SetupResult(ctx, sess.PSPSession)
	if err != nil {
		return nil, err
	}
	if !done {
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonSetupNotDone, "the card has not been entered yet")
	}
	if sess.StepUp && !card.Authenticated {
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonCardNotAuthed, "the card did not pass 3-D Secure")
	}
	var out *store.Method
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		// Two confirmations at once: the second finds the card the first one saved.
		sess, err := store.LockSession(ctx, tx, sessionID, ownerID)
		if err != nil {
			return err
		}
		if sess.State == "CONFIRMED" {
			out, err = store.GetMethod(ctx, tx, sess.MethodID)
			return err
		}
		id, _ := uuid.NewV7()
		m := &store.Method{ID: id.String(), OwnerID: ownerID, OwnerType: sess.OwnerType, PSP: sess.PSP, Token: card.Token,
			Kind: sess.Kind, Brand: card.Brand, Last4: card.Last4, ExpMonth: card.ExpMonth, ExpYear: card.ExpYear,
			Caps: s.PSP.Caps(sess.Kind), State: "ACTIVE"}
		if err := store.InsertMethod(ctx, tx, m, now); err != nil {
			return err
		}
		out = m
		return store.ConfirmSession(ctx, tx, sess.ID, m.ID)
	})
	return out, err
}

// ListMethods lists an owner's active methods.
func (s *Service) ListMethods(ctx context.Context, ownerID string) ([]*store.Method, error) {
	if uuid.Validate(ownerID) != nil {
		return nil, nil //nolint:nilerr // an id we never issued has no methods
	}
	return store.Methods(ctx, s.Store.Pool, ownerID)
}

// RemoveMethod removes an owner's method; trips already charging it keep its token.
func (s *Service) RemoveMethod(ctx context.Context, ownerID, methodID string) error {
	if _, err := uuid.Parse(methodID); err != nil {
		return apperr.New(apperr.NotFound, domain.ReasonMethodNotFound, "payment method not found")
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		ok, err := store.RemoveMethod(ctx, tx, ownerID, methodID, "")
		return found(ok, err)
	})
}

// SetDefault makes one of the owner's methods the default (PAY-BR-35).
func (s *Service) SetDefault(ctx context.Context, ownerID, methodID string) error {
	if _, err := uuid.Parse(methodID); err != nil {
		return apperr.New(apperr.NotFound, domain.ReasonMethodNotFound, "payment method not found")
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		ok, err := store.SetDefault(ctx, tx, ownerID, methodID)
		return found(ok, err)
	})
}

func found(ok bool, err error) error {
	if err == nil && !ok {
		err = apperr.New(apperr.NotFound, domain.ReasonMethodNotFound, "payment method not found")
	}
	return err
}

// TripPayment summarises a trip's charges for the apps: NONE (cash or not charged),
// AUTHORIZING, AUTHORIZED, AUTH_FAILED, PROCESSING, PAID, UNPAID, SETTLED or VOIDED.
func (s *Service) TripPayment(ctx context.Context, tripID string) (string, []*store.Charge, error) {
	if _, err := uuid.Parse(tripID); err != nil {
		return "", nil, apperr.New(apperr.NotFound, domain.ReasonChargeNotFound, "trip not found")
	}
	cs, err := store.TripCharges(ctx, s.Store.Pool, tripID)
	if err != nil || len(cs) == 0 {
		return "NONE", nil, err
	}
	states := map[domain.State]bool{}
	purposes := map[string]domain.State{}
	for _, c := range cs {
		states[c.State] = true
		purposes[c.Purpose] = c.State
	}
	switch {
	case states[domain.Unpaid]:
		return "UNPAID", cs, nil
	case states[domain.Retrying] || states[domain.Capturing]:
		return "PROCESSING", cs, nil
	case states[domain.Authorizing]:
		return "AUTHORIZING", cs, nil
	case purposes[domain.PurposeTrip] == domain.Captured || purposes[domain.PurposeCancelFee] == domain.Captured:
		return "PAID", cs, nil
	case states[domain.Settled]:
		return "SETTLED", cs, nil
	}
	return string(purposes[domain.PurposeTrip]), cs, nil
}

// ToProto renders a charge.
func ToProto(c *store.Charge) *paymentsv1.Charge {
	return &paymentsv1.Charge{ChargeId: c.ID, Purpose: c.Purpose, State: string(c.State), AuthorisedMinor: c.Authorised,
		CapturedMinor: c.Captured, FinalMinor: c.Final, Attempts: int32(c.Attempts), MethodId: c.MethodID}
}

// MethodProto renders a method; the token never leaves payments.
func MethodProto(m *store.Method) *paymentsv1.PaymentMethod {
	return &paymentsv1.PaymentMethod{MethodId: m.ID, OwnerId: m.OwnerID, Kind: m.Kind, Brand: m.Brand, Last4: m.Last4,
		ExpMonth: int32(m.ExpMonth), ExpYear: int32(m.ExpYear), IsDefault: m.Default, State: m.State,
		Caps: &paymentsv1.Caps{SupportsPreauth: m.Caps.PreAuth, SupportsRecurring: m.Caps.Recurring, SupportsRefund: m.Caps.Refund}}
}
