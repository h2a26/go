package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/psp"
	"github.com/h2a26/go/services/payments/internal/rails"
	"github.com/h2a26/go/services/payments/internal/store"
)

// Chargebacks (slice E4b, TSD §5.15; PAY-BR-33, 34). The provider's dispute feed is read in
// order; each event is applied once. Money: the debit and any reversal are instructions,
// settled in the provider's batches; the ledger posts cb:{id}:debit, :won or :lost.

// Chargeback is one dispute against a card payment.
type Chargeback struct {
	ID, PSP, CaseID, PaymentRef           string
	ChargeID, TripID, RiderID, MethodID   string
	Amount, Fee                           int64
	Reason, State, AnsweredBy             string
	DueAt, OpenedAt, ClosedAt, AnsweredAt time.Time
	Evidence                              json.RawMessage
}

const chargebackCols = `id::text, psp, case_id, payment_ref, coalesce(charge_id::text, ''), coalesce(trip_id::text, ''),
	coalesce(rider_id::text, ''), coalesce(method_id::text, ''), amount_minor, fee_minor, reason, state, coalesce(answered_by, ''),
	due_at, opened_at, coalesce(closed_at, 'epoch'), coalesce(answered_at, 'epoch'), evidence`

func scanChargeback(r pgx.Row) (*Chargeback, error) {
	var c Chargeback
	err := r.Scan(&c.ID, &c.PSP, &c.CaseID, &c.PaymentRef, &c.ChargeID, &c.TripID, &c.RiderID, &c.MethodID, &c.Amount, &c.Fee,
		&c.Reason, &c.State, &c.AnsweredBy, &c.DueAt, &c.OpenedAt, &c.ClosedAt, &c.AnsweredAt, &c.Evidence)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(apperr.NotFound, domain.ReasonChargebackNotFound, "no such chargeback")
	}
	return &c, err
}

func ms(t time.Time) int64 {
	if t.IsZero() || t.Unix() == 0 {
		return 0
	}
	return t.UnixMilli()
}

// ChargebackProto is c for the API; the evidence only when asked for.
func (s *Service) ChargebackProto(c *Chargeback, evidence bool) *paymentsv1.Chargeback {
	out := &paymentsv1.Chargeback{ChargebackId: c.ID, CaseId: c.CaseID, Psp: c.PSP, PaymentRef: c.PaymentRef, ChargeId: c.ChargeID,
		TripId: c.TripID, RiderId: c.RiderID, MethodId: c.MethodID, AmountMinor: c.Amount, FeeMinor: c.Fee, Reason: c.Reason,
		State: c.State, DueAtMs: c.DueAt.UnixMilli(), SubmitAtMs: c.DueAt.Add(-s.evidenceLead()).UnixMilli(),
		AnsweredBy: c.AnsweredBy, OpenedAtMs: c.OpenedAt.UnixMilli(), ClosedAtMs: ms(c.ClosedAt)}
	if evidence {
		out.EvidenceJson = string(c.Evidence)
	}
	return out
}

func (s *Service) evidenceLead() time.Duration {
	return s.params().Collections.Effective().EvidenceLead
}

// ListChargebacks lists chargebacks, newest first, in state when given.
func (s *Service) ListChargebacks(ctx context.Context, state string, limit int) ([]*Chargeback, error) {
	limit = min(max(limit, 1), 200)
	rows, err := s.Store.Pool.Query(ctx, "SELECT "+chargebackCols+` FROM chargebacks WHERE $1 = '' OR state = $1
		ORDER BY opened_at DESC, id LIMIT $2`, state, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Chargeback
	for rows.Next() {
		c, err := scanChargeback(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetChargeback returns one chargeback.
func (s *Service) GetChargeback(ctx context.Context, id string) (*Chargeback, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, apperr.New(apperr.NotFound, domain.ReasonChargebackNotFound, "no such chargeback")
	}
	return scanChargeback(s.Store.Pool.QueryRow(ctx, "SELECT "+chargebackCols+" FROM chargebacks WHERE id = $1", id))
}

// SubmitChargeback sends the case's evidence pack now (Finance).
func (s *Service) SubmitChargeback(ctx context.Context, id string) (*Chargeback, error) {
	return s.answerChargeback(ctx, id, false, staffOrUnknown(ctx))
}

// AcceptChargeback concedes the case (Finance): it is lost and the card removed.
func (s *Service) AcceptChargeback(ctx context.Context, id string) (*Chargeback, error) {
	return s.answerChargeback(ctx, id, true, staffOrUnknown(ctx))
}

func staffOrUnknown(ctx context.Context) string {
	if id := grpcx.StaffID(ctx); id != "" {
		return id
	}
	return "UNKNOWN"
}

// answerChargeback tells the provider first (both answers are idempotent there), then
// records the answer; a case answered meanwhile is CHARGEBACK_NOT_OPEN.
func (s *Service) answerChargeback(ctx context.Context, id string, accept bool, by string) (*Chargeback, error) {
	if s.Disputes == nil {
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonChargebackNotOpen, "no provider takes disputes")
	}
	c, err := s.GetChargeback(ctx, id)
	if err != nil {
		return nil, err
	}
	if c.State != domain.ChargebackOpen || c.PSP != s.Disputes.Rail() {
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonChargebackNotOpen, "the chargeback is "+c.State)
	}
	state := domain.ChargebackSubmitted
	if accept {
		state = domain.ChargebackAccepted
		err = s.Disputes.AcceptDispute(ctx, c.CaseID)
	} else {
		err = s.Disputes.SubmitEvidence(ctx, c.CaseID, c.Evidence)
	}
	if err != nil {
		return nil, err
	}
	tag, err := s.Store.Pool.Exec(ctx, `UPDATE chargebacks SET state = $2, answered_by = $3, answered_at = $4
		WHERE id = $1 AND state = 'OPEN'`, id, state, by, s.now())
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonChargebackNotOpen, "the chargeback was answered meanwhile")
	}
	slog.InfoContext(ctx, "chargeback answered", "chargeback_id", id, "state", state, "by", by)
	return s.GetChargeback(ctx, id)
}

// SubmitDueEvidence sends the pack of every open case whose deadline is within PAY-P-24
// (job payments:dispute-submit).
func (s *Service) SubmitDueEvidence(ctx context.Context) (int, error) {
	if s.Disputes == nil {
		return 0, nil
	}
	rows, err := s.Store.Pool.Query(ctx, `SELECT id::text FROM chargebacks WHERE state = 'OPEN' AND psp = $1 AND due_at <= $2
		ORDER BY due_at LIMIT 100`, s.Disputes.Rail(), s.now().Add(s.evidenceLead()))
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		_, err := s.answerChargeback(ctx, id, false, domain.AnsweredBySystem)
		switch {
		case apperr.ReasonOf(err) == domain.ReasonChargebackNotOpen: // Finance got there first
		case err != nil:
			slog.ErrorContext(ctx, "dispute evidence not sent; tried again next time", "chargeback_id", id, "error", err)
		default:
			n++
		}
	}
	return n, nil
}

// ApplyDisputes reads the provider's dispute feed from the cursor and applies each event
// once (job payments:dispute-events).
func (s *Service) ApplyDisputes(ctx context.Context) (int, error) {
	if s.Disputes == nil {
		return 0, nil
	}
	rail := s.Disputes.Rail()
	var after int64
	err := s.Store.Pool.QueryRow(ctx, `SELECT seq FROM dispute_cursor WHERE psp = $1`, rail).Scan(&after)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	evs, err := s.Disputes.Disputes(ctx, after)
	if err != nil {
		return 0, err
	}
	for i, e := range evs {
		if err := s.applyDispute(ctx, rail, e); err != nil {
			return i, fmt.Errorf("dispute event %d (%s %s): %w", e.Seq, e.CaseID, e.State, err)
		}
	}
	return len(evs), nil
}

// advance moves the cursor to seq inside tx; false when the event was applied already.
func advance(ctx context.Context, tx pgx.Tx, rail string, seq int64) (bool, error) {
	if _, err := tx.Exec(ctx, `INSERT INTO dispute_cursor (psp, seq) VALUES ($1, 0) ON CONFLICT DO NOTHING`, rail); err != nil {
		return false, err
	}
	var at int64
	if err := tx.QueryRow(ctx, `SELECT seq FROM dispute_cursor WHERE psp = $1 FOR UPDATE`, rail).Scan(&at); err != nil {
		return false, err
	}
	if at >= seq {
		return false, nil
	}
	_, err := tx.Exec(ctx, `UPDATE dispute_cursor SET seq = $2 WHERE psp = $1`, rail, seq)
	return err == nil, err
}

func (s *Service) applyDispute(ctx context.Context, rail string, e psp.DisputeEvent) error {
	if e.State == psp.DisputeOpened {
		return s.openChargeback(ctx, rail, e)
	}
	if e.State != psp.DisputeWon && e.State != psp.DisputeLost {
		return s.Store.InTx(ctx, func(tx pgx.Tx) error { _, err := advance(ctx, tx, rail, e.Seq); return err })
	}
	now := s.now()
	var c *Chargeback
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		fresh, err := advance(ctx, tx, rail, e.Seq)
		if err != nil || !fresh {
			return err
		}
		c, err = scanChargeback(tx.QueryRow(ctx, "SELECT "+chargebackCols+" FROM chargebacks WHERE psp = $1 AND case_id = $2 FOR UPDATE",
			rail, e.CaseID))
		if err != nil {
			return err // a feed always opens a case first
		}
		if c.State == domain.ChargebackWon || c.State == domain.ChargebackLost {
			c = nil
			return nil
		}
		won := e.State == psp.DisputeWon
		c.State = map[bool]string{true: domain.ChargebackWon, false: domain.ChargebackLost}[won]
		if _, err := tx.Exec(ctx, `UPDATE chargebacks SET state = $2, closed_at = $3 WHERE id = $1`, c.ID, c.State, now); err != nil {
			return err
		}
		party, partyType := c.RiderID, "RIDER"
		if party == "" {
			party, partyType = uuid.Nil.String(), "PLATFORM"
		}
		if won {
			// The provider gives the amount back in a later batch.
			in := store.Instruction{Kind: store.InsChargebackReversal, Direction: store.DirIn, Rail: rail, PartyType: partyType,
				PartyID: party, Amount: c.Amount, Key: "chargeback:" + c.ID + ":reversal", SourceType: "CHARGEBACK", SourceID: c.ID,
				LedgerRef: "cb:" + c.ID + ":won"}
			if err := store.SubmitInstruction(ctx, tx, in, now); err != nil {
				return err
			}
			if err := store.FinishInstruction(ctx, tx, in.Key, psp.Result{OK: true, Ref: e.CaseID + ":reversal"}, now); err != nil {
				return err
			}
		} else {
			if err := store.Expect(ctx, tx, "cb:"+c.ID+":lost", "dispute_clearing:"+rail, 0, c.Amount, rail, rails.Day(now), now); err != nil {
				return err
			}
			// PAY-BR-33: the disputed card goes; the rider adds another.
			if c.MethodID != "" {
				m, err := store.GetMethod(ctx, tx, c.MethodID)
				if err != nil {
					return err
				}
				if _, err := store.RemoveMethod(ctx, tx, m.OwnerID, m.ID, domain.RemovedChargeback); err != nil {
					return err
				}
			}
		}
		key := c.RiderID
		if key == "" {
			key = c.CaseID
		}
		return outbox.Write(ctx, tx, chargeEvent(key, &paymentsv1.ChargebackClosed{ChargebackId: c.ID, CaseId: c.CaseID, Psp: rail,
			RiderId: c.RiderID, MethodId: c.MethodID, AmountMinor: c.Amount, Outcome: c.State, AtMs: now.UnixMilli()}))
	})
	if err == nil && c != nil {
		slog.InfoContext(ctx, "chargeback closed", "chargeback_id", c.ID, "outcome", c.State, obs.TripID(c.TripID))
	}
	return err
}

// disputed is what payments knows of a disputed payment, read before the transaction.
type disputed struct {
	chargeID, tripID, riderID, methodID string
	evidence                            []byte
}

func (s *Service) openChargeback(ctx context.Context, rail string, e psp.DisputeEvent) error {
	if e.Amount <= 0 || e.Fee < 0 || e.CaseID == "" {
		return apperr.New(apperr.Invalid, "", fmt.Sprintf("dispute %q of %d with fee %d", e.CaseID, e.Amount, e.Fee))
	}
	d, err := s.disputedPayment(ctx, rail, e)
	if err != nil {
		return err
	}
	now := s.now()
	id := uuid.Must(uuid.NewV7()).String()
	opened := false
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		fresh, err := advance(ctx, tx, rail, e.Seq)
		if err != nil || !fresh {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO chargebacks (id, psp, case_id, payment_ref, charge_id, trip_id, rider_id, method_id,
			amount_minor, fee_minor, reason, state, due_at, evidence, opened_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'OPEN', $12, $13, $14) ON CONFLICT (psp, case_id) DO NOTHING`,
			id, rail, e.CaseID, e.PaymentRef, nullID(d.chargeID), nullID(d.tripID), nullID(d.riderID), nullID(d.methodID),
			e.Amount, e.Fee, e.Reason, e.DueAt.UTC(), d.evidence, now)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		opened = true
		party, partyType := d.riderID, "RIDER"
		if party == "" {
			party, partyType = uuid.Nil.String(), "PLATFORM"
		}
		in := store.Instruction{Kind: store.InsChargeback, Direction: store.DirOut, Rail: rail, PartyType: partyType, PartyID: party,
			Amount: e.Amount, Key: "chargeback:" + id, SourceType: "CHARGEBACK", SourceID: id, LedgerRef: "cb:" + id + ":debit"}
		if err := store.SubmitInstruction(ctx, tx, in, now); err != nil {
			return err
		}
		// The fee leaves psp_clearing with the amount, on the same settlement line.
		if err := store.Expect(ctx, tx, in.LedgerRef, store.PSPClearing(rail), 0, e.Amount+e.Fee, rail, rails.Day(now), now); err != nil {
			return err
		}
		if err := store.FinishInstruction(ctx, tx, in.Key, psp.Result{OK: true, Ref: e.CaseID}, now); err != nil {
			return err
		}
		key := d.riderID
		if key == "" {
			key = e.CaseID
		}
		return outbox.Write(ctx, tx, chargeEvent(key, &paymentsv1.ChargebackOpened{ChargebackId: id, CaseId: e.CaseID, Psp: rail,
			ChargeId: d.chargeID, TripId: d.tripID, RiderId: d.riderID, MethodId: d.methodID, AmountMinor: e.Amount,
			FeeMinor: e.Fee, Reason: e.Reason, DueAtMs: e.DueAt.UnixMilli(), AtMs: now.UnixMilli()}))
	})
	if err == nil && opened {
		slog.InfoContext(ctx, "chargeback opened", "chargeback_id", id, "case_id", e.CaseID, "amount_minor", e.Amount,
			obs.TripID(d.tripID))
	}
	return err
}

func nullID(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// evidence is the pack sent to contest a dispute (PAY-BR-34). It never holds raw
// locations: no pickup, drop-off or route, only what the trip's record says happened.
type evidence struct {
	PaymentRef string           `json:"payment_ref"`
	Amount     int64            `json:"amount_minor"`
	Reason     string           `json:"reason"`
	Trip       *tripEvidence    `json:"trip,omitempty"`
	Refunds    []refundEvidence `json:"refunds"`
	Card       *cardEvidence    `json:"card,omitempty"`
}

type tripEvidence struct {
	TripID          string `json:"trip_id"`
	Code            string `json:"code"`
	State           string `json:"state"`
	City            string `json:"city"`
	Tier            string `json:"tier"`
	RequestedAtMs   int64  `json:"requested_at_ms"`
	CompletedAtMs   int64  `json:"completed_at_ms,omitempty"`
	DistanceM       int32  `json:"distance_m,omitempty"`
	DurationS       int32  `json:"duration_s,omitempty"`
	ArrivalVerified bool   `json:"arrival_verified"`
	FareMinor       int64  `json:"fare_minor"`
	RiderTotalMinor int64  `json:"rider_total_minor,omitempty"`
}

type refundEvidence struct {
	RefundID    string `json:"refund_id"`
	Amount      int64  `json:"amount_minor"`
	State       string `json:"state"`
	Destination string `json:"destination"`
}

type cardEvidence struct {
	Brand string `json:"brand"`
	Last4 string `json:"last4"`
	// ThreeDS: the card passed 3-D Secure when it was added.
	ThreeDS bool `json:"three_ds"`
}

// disputedPayment finds the card payment a dispute names and builds its evidence pack. A
// payment payments never made (or not by card) still opens a case: the money moved.
func (s *Service) disputedPayment(ctx context.Context, rail string, e psp.DisputeEvent) (disputed, error) {
	var d disputed
	pack := evidence{PaymentRef: e.PaymentRef, Amount: e.Amount, Reason: e.Reason, Refunds: []refundEvidence{}}
	err := s.Store.Pool.QueryRow(ctx, `SELECT c.id::text, coalesce(c.trip_id::text, ''), c.rider_id::text, coalesce(c.method_id::text, '')
		FROM payment_instructions i JOIN charges c ON c.id = i.source_id
		WHERE i.rail = $1 AND i.provider_ref = $2 AND i.kind IN ('CAPTURE','MIT_CHARGE')`, rail, e.PaymentRef).
		Scan(&d.chargeID, &d.tripID, &d.riderID, &d.methodID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return d, err
	default:
		if err := s.fillEvidence(ctx, &d, &pack); err != nil {
			return d, err
		}
	}
	d.evidence, err = json.Marshal(pack)
	return d, err
}

func (s *Service) fillEvidence(ctx context.Context, d *disputed, pack *evidence) error {
	if d.methodID != "" {
		var c cardEvidence
		err := s.Store.Pool.QueryRow(ctx, `SELECT coalesce(m.brand, ''), coalesce(m.last4, ''),
			EXISTS (SELECT 1 FROM setup_sessions ss WHERE ss.method_id = m.id AND ss.step_up)
			FROM payment_methods m WHERE m.id = $1`, d.methodID).Scan(&c.Brand, &c.Last4, &c.ThreeDS)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil {
			pack.Card = &c
		}
	}
	if d.tripID == "" {
		return nil
	}
	refunds, err := store.TripRefunds(ctx, s.Store.Pool, d.tripID)
	if err != nil {
		return err
	}
	for _, r := range refunds {
		pack.Refunds = append(pack.Refunds, refundEvidence{RefundID: r.ID, Amount: r.Amount, State: r.State, Destination: r.Destination})
	}
	if s.Trips == nil {
		return nil
	}
	t, err := s.Trips.Trip(ctx, d.tripID)
	if apperr.KindOf(err) == apperr.NotFound {
		return nil
	}
	if err != nil {
		return err // the next run tries again
	}
	te := &tripEvidence{TripID: t.GetTripId(), Code: t.GetCode(), State: t.GetState(), City: t.GetCity(), Tier: t.GetTier(),
		RequestedAtMs: t.GetCreatedAtMs(), CompletedAtMs: t.GetCompletedAtMs(), FareMinor: t.GetFinalFareSen(),
		RiderTotalMinor: t.GetFinalBreakdown().GetRiderTotalMinor()}
	if in, err := s.Trips.FareInputs(ctx, d.tripID); err == nil {
		te.DistanceM, te.DurationS = in.GetActuals().GetMatchedDistanceM(), in.GetActuals().GetMatchedDurationS()
		te.ArrivalVerified = in.GetArrivalVerified()
	} else if apperr.KindOf(err) != apperr.NotFound {
		return err
	}
	pack.Trip = te
	return nil
}
