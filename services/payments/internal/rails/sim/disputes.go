package sim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/payments/internal/psp"
)

// The stand-in's disputes (slice E4b). A case is opened from the sandbox against a payment
// the PSP made; its amount and a fee are taken at once (a CHARGEBACK line in the next
// batch). Evidence is decided one day after it arrives, by the outcome the sandbox chose;
// a case nobody answers is lost at its deadline; an accepted one is lost at once. A won
// case gives the amount back (a CHARGEBACK_REVERSAL line); the fee is never returned.

const (
	// DefaultDisputeFee is the stand-in's fee per dispute: RM 15.
	DefaultDisputeFee = 1_500
	// DisputeDue is how long the platform has to answer a case.
	DisputeDue = 7 * 24 * time.Hour
	// DecisionDelay is how long the scheme takes to decide a contested case.
	DecisionDelay = 24 * time.Hour
)

// OpenDispute opens a case against payment ref on rail: amount 0 disputes all of it.
func (s *Store) OpenDispute(ctx context.Context, rail, paymentRef, reason, outcome string, amount int64) (string, time.Time, error) {
	if outcome != "WIN" && outcome != "LOSE" || reason == "" || len(reason) > 40 {
		return "", time.Time{}, apperr.New(apperr.Invalid, "", "outcome is WIN or LOSE, with a reason")
	}
	now := s.now()
	id, due := "devcb_"+random(8), now.Add(DisputeDue)
	err := pgxTx(ctx, s, func(tx pgx.Tx) error {
		var paid int64
		err := tx.QueryRow(ctx, `SELECT amount_minor FROM sim_psp_operations WHERE rail = $1 AND ref = $2 AND kind = 'PAYMENT'`,
			rail, paymentRef).Scan(&paid)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(apperr.Invalid, "", "no such payment")
		}
		if err != nil {
			return err
		}
		if amount == 0 {
			amount = paid
		}
		if amount < 0 || amount > paid {
			return apperr.New(apperr.Invalid, "", fmt.Sprintf("a dispute of %d on a payment of %d", amount, paid))
		}
		tag, err := tx.Exec(ctx, `INSERT INTO sim_disputes (rail, case_id, payment_ref, amount_minor, fee_minor, reason, outcome,
			state, due_at, opened_at) VALUES ($1, $2, $3, $4, $5, $6, $7, 'OPEN', $8, $9) ON CONFLICT (rail, payment_ref) DO NOTHING`,
			rail, id, paymentRef, amount, DefaultDisputeFee, reason, outcome, due, now)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(apperr.Invalid, "", "the payment is already disputed")
		}
		if _, err := tx.Exec(ctx, `INSERT INTO sim_psp_operations (rail, ref, kind, amount_minor, fee_minor, at)
			VALUES ($1, $2, 'CHARGEBACK', $3, $4, $5)`, rail, id, amount, DefaultDisputeFee, now); err != nil {
			return err
		}
		return disputeEvent(ctx, tx, rail, id, psp.DisputeOpened, now)
	})
	return id, due, err
}

func disputeEvent(ctx context.Context, tx pgx.Tx, rail, id, state string, at time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO sim_dispute_events (rail, case_id, state, at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (case_id, state) DO NOTHING`, rail, id, state, at)
	return err
}

// answer moves an OPEN case to SUBMITTED (decided after DecisionDelay) or ACCEPTED (lost now).
func (s *Store) answer(ctx context.Context, id string, accept bool) error {
	now := s.now()
	return pgxTx(ctx, s, func(tx pgx.Tx) error {
		var rail, state string
		err := tx.QueryRow(ctx, `SELECT rail, state FROM sim_disputes WHERE case_id = $1 FOR UPDATE`, id).Scan(&rail, &state)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(apperr.NotFound, "", "no such dispute")
		}
		if err != nil || state != "OPEN" {
			return err // answered already: repeating is harmless
		}
		if !accept {
			_, err = tx.Exec(ctx, `UPDATE sim_disputes SET state = 'SUBMITTED', decide_at = $2 WHERE case_id = $1`,
				id, now.Add(DecisionDelay))
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE sim_disputes SET state = 'LOST' WHERE case_id = $1`, id); err != nil {
			return err
		}
		return disputeEvent(ctx, tx, rail, id, psp.DisputeLost, now)
	})
}

// DecideDisputes decides the contested cases whose decision is due and loses the unanswered
// ones past their deadline. It is what the scheme does; payments' dispute job runs it locally.
func (s *Store) DecideDisputes(ctx context.Context) error {
	now := s.now()
	return pgxTx(ctx, s, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT rail, case_id, amount_minor, outcome, state FROM sim_disputes
			WHERE (state = 'SUBMITTED' AND decide_at <= $1) OR (state = 'OPEN' AND due_at <= $1) ORDER BY opened_at FOR UPDATE`, now)
		if err != nil {
			return err
		}
		type due struct {
			rail, id, outcome, state string
			amount                   int64
		}
		var all []due
		var d due
		if _, err := pgx.ForEachRow(rows, []any{&d.rail, &d.id, &d.amount, &d.outcome, &d.state}, func() error {
			all = append(all, d)
			return nil
		}); err != nil {
			return err
		}
		for _, d := range all {
			won := d.state == "SUBMITTED" && d.outcome == "WIN"
			state := map[bool]string{true: "WON", false: "LOST"}[won]
			if _, err := tx.Exec(ctx, `UPDATE sim_disputes SET state = $2 WHERE case_id = $1`, d.id, state); err != nil {
				return err
			}
			if won {
				if _, err := tx.Exec(ctx, `INSERT INTO sim_psp_operations (rail, ref, kind, amount_minor, at)
					VALUES ($1, $2, 'CHARGEBACK_REVERSAL', $3, $4) ON CONFLICT DO NOTHING`, d.rail, d.id+":reversal", d.amount, now); err != nil {
					return err
				}
			}
			if err := disputeEvent(ctx, tx, d.rail, d.id, map[bool]string{true: psp.DisputeWon, false: psp.DisputeLost}[won], now); err != nil {
				return err
			}
		}
		return nil
	})
}

// Disputes is the stand-in PSP's dispute interface (psp.Disputes) over Store.
type Disputes struct {
	Store *Store
	Name  string
}

var _ psp.Disputes = Disputes{}

// Rail implements psp.Disputes.
func (d Disputes) Rail() string { return d.Name }

// Disputes implements psp.Disputes.
func (d Disputes) Disputes(ctx context.Context, after int64) ([]psp.DisputeEvent, error) {
	rows, err := d.Store.Pool.Query(ctx, `SELECT e.seq, e.case_id, c.payment_ref, e.state, c.amount_minor, c.fee_minor, c.reason,
		c.due_at, e.at FROM sim_dispute_events e JOIN sim_disputes c USING (case_id)
		WHERE e.rail = $1 AND e.seq > $2 ORDER BY e.seq LIMIT 500`, d.Name, after)
	if err != nil {
		return nil, err
	}
	var out []psp.DisputeEvent
	var e psp.DisputeEvent
	_, err = pgx.ForEachRow(rows, []any{&e.Seq, &e.CaseID, &e.PaymentRef, &e.State, &e.Amount, &e.Fee, &e.Reason, &e.DueAt, &e.At},
		func() error {
			out = append(out, e)
			return nil
		})
	return out, err
}

// SubmitEvidence implements psp.Disputes; the stand-in keeps only that it arrived.
func (d Disputes) SubmitEvidence(ctx context.Context, caseID string, pack []byte) error {
	if !json.Valid(pack) {
		return apperr.New(apperr.Invalid, "", "the evidence pack is not JSON")
	}
	return d.Store.answer(ctx, caseID, false)
}

// AcceptDispute implements psp.Disputes.
func (d Disputes) AcceptDispute(ctx context.Context, caseID string) error {
	return d.Store.answer(ctx, caseID, true)
}

// disputeSandbox serves POST /sandbox/disputes {payment_ref, reason, outcome, amount_minor}
// and POST /sandbox/disputes/{caseId}/decide (decide a contested case now).
func (s *Store) disputeSandbox(rail string, mux *http.ServeMux) {
	mux.HandleFunc("POST /sandbox/disputes", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			PaymentRef string `json:"payment_ref"`
			Reason     string `json:"reason"`
			Outcome    string `json:"outcome"`
			Amount     int64  `json:"amount_minor"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		id, due, err := s.OpenDispute(r.Context(), rail, in.PaymentRef, in.Reason, in.Outcome, in.Amount)
		reply(w, map[string]any{"case_id": id, "due_at_ms": due.UnixMilli()}, err)
	})
	mux.HandleFunc("POST /sandbox/disputes/{caseId}/decide", func(w http.ResponseWriter, r *http.Request) {
		_, err := s.Pool.Exec(r.Context(), `UPDATE sim_disputes SET decide_at = $2 WHERE case_id = $1 AND state = 'SUBMITTED'`,
			r.PathValue("caseId"), s.now())
		if err == nil {
			err = s.DecideDisputes(r.Context())
		}
		reply(w, map[string]string{}, err)
	})
}
