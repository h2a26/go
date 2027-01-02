package payouts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/payments/internal/rails"
	"github.com/h2a26/go/services/payments/internal/store"
)

// Sending (TSD §5.14): instructions are marked SUBMITTED before the rail is called and
// ACCEPTED after; one left SUBMITTED longer than staleSubmit is sent again, which the
// rail's idempotency on the reference makes safe.
const (
	staleSubmit = 2 * time.Minute
	sendBatch   = 100
	// Failure reasons payments itself gives.
	ReasonHeld           = "HELD"
	ReasonAccountChanged = "ACCOUNT_CHANGED"
)

type toSend struct {
	insID, payoutID, driverID, accountID string
	amount                               int64
}

// Send submits the payout and refund-transfer instructions due (job
// payments:payout-submit) and returns how many the rail accepted.
func (s *Service) Send(ctx context.Context) (int, error) {
	now := s.now()
	refunds, err := s.sendRefunds(ctx, now)
	if err != nil {
		slog.ErrorContext(ctx, "refund transfers not all sent; payouts go on", "error", err)
	}
	rows, err := s.Pool.Query(ctx, `SELECT i.id::text, p.id::text, p.driver_id::text, coalesce(p.bank_account_id::text, ''), i.amount_minor
		FROM payment_instructions i JOIN payouts p ON p.instruction_id = i.id
		WHERE i.kind = 'PAYOUT' AND (i.state = 'CREATED' OR (i.state = 'SUBMITTED' AND i.updated_at < $1))
		ORDER BY i.created_at LIMIT $2`, now.Add(-staleSubmit), sendBatch)
	if err != nil {
		return 0, err
	}
	var due []toSend
	var x toSend
	if _, err := pgx.ForEachRow(rows, []any{&x.insID, &x.payoutID, &x.driverID, &x.accountID, &x.amount}, func() error {
		due = append(due, x)
		return nil
	}); err != nil {
		return 0, err
	}
	sent := refunds
	for _, d := range due {
		ok, err := s.sendOne(ctx, d, now)
		if err != nil {
			return sent, err
		}
		if ok {
			sent++
		}
	}
	return sent, nil
}

// sendOne checks the payout may still go (no hold since the batch, the same account still
// active), marks it SUBMITTED and calls the rail.
func (s *Service) sendOne(ctx context.Context, d toSend, now time.Time) (bool, error) {
	var item rails.PayoutItem
	stop := ""
	err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var state string
		if err := tx.QueryRow(ctx, `SELECT state FROM payment_instructions WHERE id = $1 FOR UPDATE`, d.insID).Scan(&state); err != nil {
			return err
		}
		if state != "CREATED" && state != "SUBMITTED" {
			return nil
		}
		var held bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM payout_holds WHERE driver_id = $1 AND state <> 'RELEASED')`,
			d.driverID).Scan(&held); err != nil {
			return err
		}
		acct, ok, err := s.Current(ctx, tx, OwnerDriver, d.driverID)
		if err != nil {
			return err
		}
		switch {
		case state == "CREATED" && held:
			stop = ReasonHeld
		case state == "CREATED" && (!ok || acct.ID != d.accountID || acct.State != AccountActive):
			stop = ReasonAccountChanged
		}
		if stop != "" {
			return s.cancel(ctx, tx, d, stop, now)
		}
		if !ok || acct.ID != d.accountID {
			// Already sent once to that account: send the same item again.
			if acct, err = s.account(ctx, tx, d.accountID); err != nil {
				return err
			}
		}
		item = rails.PayoutItem{Ref: d.insID, BankCode: acct.BankCode, Account: acct.Number, Holder: acct.Holder, Amount: d.amount}
		if _, err := tx.Exec(ctx, `UPDATE payment_instructions SET state = 'SUBMITTED', updated_at = $2 WHERE id = $1`, d.insID, now); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE payouts SET state = 'SUBMITTED', updated_at = $2 WHERE id = $1 AND state IN ('CREATED','SUBMITTED')`,
			d.payoutID, now)
		return err
	})
	if err != nil || item.Ref == "" {
		return false, err
	}
	ref, err := s.Rail.Submit(ctx, item)
	if apperr.KindOf(err) == apperr.Invalid {
		// The rail refuses the item for good: fail it as the rail would.
		return false, s.apply(ctx, rails.PayoutEvent{Ref: d.insID, State: rails.PayoutFailed, Reason: apperr.ReasonOf(err)})
	}
	if err != nil {
		slog.WarnContext(ctx, "payout not sent; retried", "payout_id", d.payoutID, "error", err)
		return false, nil
	}
	_, err = s.Pool.Exec(ctx, `UPDATE payment_instructions SET state = 'ACCEPTED', provider_ref = $2, accepted_at = $3, updated_at = $3
		WHERE id = $1 AND state = 'SUBMITTED'`, d.insID, ref, s.now())
	return err == nil, err
}

// account reads one account by ID, whatever its state.
func (s *Service) account(ctx context.Context, q store.Q, id string) (Account, error) {
	var a Account
	var numEnc, holderEnc []byte
	if err := q.QueryRow(ctx, `SELECT id::text, owner_type, owner_id::text, bank_code, last4, state, cool_off_until, added_at,
			account_enc, holder_enc FROM bank_accounts WHERE id = $1`, id).
		Scan(&a.ID, &a.OwnerType, &a.OwnerID, &a.BankCode, &a.Last4, &a.State, &a.CoolOffUntil, &a.AddedAt, &numEnc, &holderEnc); err != nil {
		return a, err
	}
	num, err := s.Crypto.Open(numEnc, "bank_account/"+a.ID)
	if err != nil {
		return a, err
	}
	holder, err := s.Crypto.Open(holderEnc, "bank_holder/"+a.ID)
	a.Number, a.Holder = string(num), string(holder)
	return a, err
}

// cancel stops a payout not yet sent: its amount goes back to the driver (the ledger
// reverses it as for a failure) and the account is left as it is.
func (s *Service) cancel(ctx context.Context, tx pgx.Tx, d toSend, reason string, now time.Time) error {
	if _, err := tx.Exec(ctx, `UPDATE payment_instructions SET state = 'FAILED', failure_code = $2, updated_at = $3 WHERE id = $1`,
		d.insID, reason, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE payouts SET state = 'CANCELLED', failure_reason = $2, updated_at = $3 WHERE id = $1`,
		d.payoutID, reason, now); err != nil {
		return err
	}
	count(ctx, PayoutCancelled, d.amount)
	slog.InfoContext(ctx, "payout cancelled before sending", "payout_id", d.payoutID, "reason", reason)
	return s.reverse(ctx, tx, d.payoutID, d.driverID, d.amount, reason, now)
}

// reverse gives a payout's amount back to the driver (PayoutFailed, ledger
// payout:{id}:reversed).
func (s *Service) reverse(ctx context.Context, tx pgx.Tx, payoutID, driverID string, amount int64, reason string, now time.Time) error {
	if err := store.Expect(ctx, tx, "payout:"+payoutID+":reversed", "driver_payable:"+driverID, 0, amount, s.Rail.Rail(),
		rails.Day(now), now); err != nil {
		return err
	}
	return outbox.Write(ctx, tx, outbox.Message{Topic: Topic, Key: payoutID, Payload: &paymentsv1.PayoutFailed{
		PayoutId: payoutID, DriverId: driverID, AmountMinor: amount, Reason: reason, Rail: s.Rail.Rail(), AtMs: now.UnixMilli()}})
}

// Outcomes reads the rail's events from the cursor and applies them (job
// payments:payout-events); it returns how many it read.
func (s *Service) Outcomes(ctx context.Context) (int, error) {
	rail := s.Rail.Rail()
	var after int64
	err := s.Pool.QueryRow(ctx, `SELECT after_seq FROM payout_cursor WHERE rail = $1`, rail).Scan(&after)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	evs, err := s.Rail.Events(ctx, after)
	if err != nil {
		return 0, err
	}
	for _, ev := range evs {
		if err := s.apply(ctx, ev); err != nil {
			return 0, err
		}
	}
	return len(evs), nil
}

// apply changes one instruction and its payout for one rail event, writes its event and
// the journal reconciliation expects, and moves the cursor, in one transaction.
func (s *Service) apply(ctx context.Context, ev rails.PayoutEvent) error {
	now := s.now()
	rail := s.Rail.Rail()
	return pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if ev.Seq > 0 {
			if _, err := tx.Exec(ctx, `INSERT INTO payout_cursor (rail, after_seq) VALUES ($1, $2)
				ON CONFLICT (rail) DO UPDATE SET after_seq = greatest(payout_cursor.after_seq, EXCLUDED.after_seq)`, rail, ev.Seq); err != nil {
				return err
			}
		}
		var payoutID, driverID, insState, acctID string
		var amount int64
		err := tx.QueryRow(ctx, `SELECT p.id::text, p.driver_id::text, i.state, coalesce(p.bank_account_id::text, ''), i.amount_minor
			FROM payment_instructions i JOIN payouts p ON p.instruction_id = i.id WHERE i.id::text = $1 AND i.kind = 'PAYOUT'
			FOR UPDATE OF i, p`, ev.Ref).Scan(&payoutID, &driverID, &insState, &acctID, &amount)
		if errors.Is(err, pgx.ErrNoRows) {
			found, err := s.applyRefund(ctx, tx, ev, now)
			if err == nil && !found {
				slog.WarnContext(ctx, "payout rail event for no payout", "ref", ev.Ref, "state", ev.State)
			}
			return err
		}
		if err != nil {
			return err
		}
		var value any
		if ev.ValueDate != "" {
			value = ev.ValueDate
		}
		switch ev.State {
		case rails.PayoutPaid:
			if insState != "SUBMITTED" && insState != "ACCEPTED" {
				return nil
			}
			if _, err := tx.Exec(ctx, `UPDATE payment_instructions SET state = 'SETTLED', fee_minor = $2, value_date = $3,
				provider_ref = coalesce(provider_ref, nullif($4, '')), updated_at = $5 WHERE id::text = $1`, ev.Ref, ev.Fee, value,
				ev.ProviderRef, now); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE payouts SET state = 'PAID', fee_minor = $2, value_date = $3, paid_at = $4, updated_at = $4
				WHERE id = $1`, payoutID, ev.Fee, value, now); err != nil {
				return err
			}
			count(ctx, PayoutPaid, amount)
			if err := store.Expect(ctx, tx, "payout:"+payoutID+":paid", "bank:"+FromAccount, 0, amount+ev.Fee, rail,
				valueDay(ev.ValueDate, now), now); err != nil {
				return err
			}
			return outbox.Write(ctx, tx, outbox.Message{Topic: Topic, Key: payoutID, Payload: &paymentsv1.PayoutSettled{
				PayoutId: payoutID, DriverId: driverID, AmountMinor: amount, FeeMinor: ev.Fee, Rail: rail, ProviderRef: ev.ProviderRef,
				ValueDate: ev.ValueDate, AtMs: now.UnixMilli()}})
		case rails.PayoutFailed:
			if insState != "SUBMITTED" && insState != "ACCEPTED" {
				return nil
			}
			if _, err := tx.Exec(ctx, `UPDATE payment_instructions SET state = 'FAILED', failure_code = $2, updated_at = $3
				WHERE id::text = $1`, ev.Ref, ev.Reason, now); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE payouts SET state = 'FAILED', failure_reason = $2, updated_at = $3 WHERE id = $1`,
				payoutID, ev.Reason, now); err != nil {
				return err
			}
			count(ctx, PayoutFailed, amount)
			if err := s.invalidate(ctx, tx, acctID, ev.Reason); err != nil {
				return err
			}
			return s.reverse(ctx, tx, payoutID, driverID, amount, ev.Reason, now)
		case rails.PayoutReturned:
			if insState != "SETTLED" {
				return nil
			}
			if _, err := tx.Exec(ctx, `UPDATE payment_instructions SET state = 'RETURNED', failure_code = $2, updated_at = $3
				WHERE id::text = $1`, ev.Ref, ev.Reason, now); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE payouts SET state = 'RETURNED', failure_reason = $2, updated_at = $3 WHERE id = $1`,
				payoutID, ev.Reason, now); err != nil {
				return err
			}
			count(ctx, PayoutReturned, amount)
			if err := s.invalidate(ctx, tx, acctID, ev.Reason); err != nil {
				return err
			}
			if err := store.Expect(ctx, tx, "payout:"+payoutID+":returned", "bank:"+FromAccount, amount, 0, rail,
				valueDay(ev.ValueDate, now), now); err != nil {
				return err
			}
			return outbox.Write(ctx, tx, outbox.Message{Topic: Topic, Key: payoutID, Payload: &paymentsv1.PayoutReturned{
				PayoutId: payoutID, DriverId: driverID, AmountMinor: amount, Reason: ev.Reason, Rail: rail, ValueDate: ev.ValueDate,
				AtMs: now.UnixMilli()}})
		}
		return apperr.New(apperr.Invalid, "", fmt.Sprintf("payout event state %q", ev.State))
	})
}

func valueDay(v string, now time.Time) string {
	if v != "" {
		return v
	}
	return rails.Day(now)
}

// invalidate marks the account a payout failed or came back from (PAY-BR-30): the driver
// must add one again before the next payout.
func (s *Service) invalidate(ctx context.Context, tx pgx.Tx, acctID, reason string) error {
	if acctID == "" {
		return nil
	}
	tag, err := tx.Exec(ctx, `UPDATE bank_accounts SET state = 'INVALID', invalid_reason = $2 WHERE id = $1 AND state = 'ACTIVE'`,
		acctID, reason)
	if err == nil && tag.RowsAffected() > 0 {
		slog.InfoContext(ctx, "bank account invalid after a payout", "bank_account_id", acctID, "reason", reason)
	}
	return err
}
