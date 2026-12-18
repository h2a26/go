package payouts

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/rails"
	"github.com/h2a26/go/services/payments/internal/store"
)

// Bank-transfer refunds (slice E3c, TSD §5.14, PAY-BR-31). A refund to BANK_TRANSFER is an
// instruction on the payout rail, sent once the rider's account is past its cool-off, and
// read back with the payouts' events. A transfer that fails, or is paid and comes back,
// becomes a voucher: a refund is never lost.

// Origins of a refund transfer.
const (
	OriginAgent     = "AGENT"
	OriginConverted = "CONVERTED"
	// ReasonNoAccount redirects a transfer whose rider no longer has an active account.
	ReasonNoAccount = "NO_BANK_ACCOUNT"
)

// HasActiveAccount reports whether the owner has an active bank account (any cool-off).
func (s *Service) HasActiveAccount(ctx context.Context, q store.Q, ownerType, ownerID string) (bool, error) {
	a, ok, err := s.Current(ctx, q, ownerType, ownerID)
	return ok && a.State == AccountActive, err
}

// TransferExists reports whether a refund was ever sent by bank transfer; it is at most
// once (PAY-BR-31).
func (s *Service) TransferExists(ctx context.Context, q store.Q, refundID string) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM refund_transfers WHERE refund_id = $1)`, refundID).Scan(&ok)
	return ok, err
}

// CreateRefundTransfer records, in the caller's transaction, the transfer of a refund the
// platform owes the rider: the instruction, RefundSent (ledger refund:{id}:sent) and what
// reconciliation expects.
func (s *Service) CreateRefundTransfer(ctx context.Context, tx pgx.Tx, refundID, riderID string, amount int64, origin string,
	now time.Time) error {
	acct, ok, err := s.Current(ctx, tx, OwnerRider, riderID)
	if err != nil {
		return err
	}
	if !ok || acct.State != AccountActive {
		return apperr.New(apperr.FailedPrecondition, ReasonNoAccount, "the rider has no active bank account")
	}
	ins := uuid.Must(uuid.NewV7()).String()
	if _, err := tx.Exec(ctx, `INSERT INTO payment_instructions (id, kind, direction, rail, party_type, party_id, amount_minor,
		idempotency_key, source_type, source_id, ledger_ref, state, from_account, created_at, updated_at)
		VALUES ($1, 'REFUND', 'OUT', $2, 'RIDER', $3, $4, $5, 'REFUND', $6, $7, 'CREATED', $8, $9, $9)`,
		ins, s.Rail.Rail(), riderID, amount, "refund:"+refundID+":transfer", refundID, "refund:"+refundID+":paid", FromAccount,
		now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO refund_transfers (refund_id, rider_id, amount_minor, instruction_id, bank_account_id,
		origin, state, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, $6, 'CREATED', $7, $7)`,
		refundID, riderID, amount, ins, acct.ID, origin, now); err != nil {
		return err
	}
	if err := store.Expect(ctx, tx, "refund:"+refundID+":sent", "refund_payable:"+riderID, amount, 0, s.Rail.Rail(),
		rails.Day(now), now); err != nil {
		return err
	}
	slog.InfoContext(ctx, "refund transfer created", "refund_id", refundID, "origin", origin, "amount_minor", amount)
	return outbox.Write(ctx, tx, outbox.Message{Topic: Topic, Key: refundID, Payload: &paymentsv1.RefundSent{
		RefundId: refundID, RiderId: riderID, AmountMinor: amount, Rail: s.Rail.Rail(), AtMs: now.UnixMilli()}})
}

type refundToSend struct {
	insID, refundID, riderID, accountID string
	amount                              int64
}

// sendRefunds submits the refund transfers due, as Send does payouts.
func (s *Service) sendRefunds(ctx context.Context, now time.Time) (int, error) {
	rows, err := s.Pool.Query(ctx, `SELECT i.id::text, t.refund_id::text, t.rider_id::text, coalesce(t.bank_account_id::text, ''),
		i.amount_minor FROM payment_instructions i JOIN refund_transfers t ON t.instruction_id = i.id
		WHERE i.kind = 'REFUND' AND (i.state = 'CREATED' OR (i.state = 'SUBMITTED' AND i.updated_at < $1))
		ORDER BY i.created_at LIMIT $2`, now.Add(-staleSubmit), sendBatch)
	if err != nil {
		return 0, err
	}
	var due []refundToSend
	var x refundToSend
	if _, err := pgx.ForEachRow(rows, []any{&x.insID, &x.refundID, &x.riderID, &x.accountID, &x.amount}, func() error {
		due = append(due, x)
		return nil
	}); err != nil {
		return 0, err
	}
	sent := 0
	for _, d := range due {
		ok, err := s.sendRefund(ctx, d, now)
		if err != nil {
			return sent, err
		}
		if ok {
			sent++
		}
	}
	return sent, nil
}

// sendRefund sends one transfer to the rider's account once it is past its cool-off. A
// changed account is followed (its own cool-off then applies); no active account redirects
// the refund to a voucher.
func (s *Service) sendRefund(ctx context.Context, d refundToSend, now time.Time) (bool, error) {
	var item rails.PayoutItem
	err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var state string
		if err := tx.QueryRow(ctx, `SELECT state FROM payment_instructions WHERE id = $1 FOR UPDATE`, d.insID).Scan(&state); err != nil {
			return err
		}
		if state != "CREATED" && state != "SUBMITTED" {
			return nil
		}
		acct, ok, err := s.Current(ctx, tx, OwnerRider, d.riderID)
		if err != nil {
			return err
		}
		if state == "CREATED" {
			switch {
			case !ok || acct.State != AccountActive:
				if _, err := tx.Exec(ctx, `UPDATE payment_instructions SET state = 'FAILED', failure_code = $2, updated_at = $3
					WHERE id = $1`, d.insID, ReasonNoAccount, now); err != nil {
					return err
				}
				return s.redirect(ctx, tx, d.refundID, d.riderID, d.amount, ReasonNoAccount, false, now)
			case acct.ID != d.accountID:
				_, err := tx.Exec(ctx, `UPDATE refund_transfers SET bank_account_id = $2, updated_at = $3 WHERE refund_id = $1`,
					d.refundID, acct.ID, now)
				return err // sent once the new account's cool-off has passed
			case acct.CoolOffUntil.After(now):
				return nil
			}
		} else if !ok || acct.ID != d.accountID {
			if acct, err = s.account(ctx, tx, d.accountID); err != nil {
				return err
			}
		}
		item = rails.PayoutItem{Ref: d.insID, BankCode: acct.BankCode, Account: acct.Number, Holder: acct.Holder, Amount: d.amount}
		if _, err := tx.Exec(ctx, `UPDATE payment_instructions SET state = 'SUBMITTED', updated_at = $2 WHERE id = $1`, d.insID, now); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE refund_transfers SET state = 'SUBMITTED', updated_at = $2 WHERE refund_id = $1`, d.refundID, now)
		return err
	})
	if err != nil || item.Ref == "" {
		return false, err
	}
	ref, err := s.Rail.Submit(ctx, item)
	if apperr.KindOf(err) == apperr.Invalid {
		return false, s.apply(ctx, rails.PayoutEvent{Ref: d.insID, State: rails.PayoutFailed, Reason: apperr.ReasonOf(err)})
	}
	if err != nil {
		slog.WarnContext(ctx, "refund transfer not sent; retried", "refund_id", d.refundID, "error", err)
		return false, nil
	}
	_, err = s.Pool.Exec(ctx, `UPDATE payment_instructions SET state = 'ACCEPTED', provider_ref = $2, accepted_at = $3, updated_at = $3
		WHERE id = $1 AND state = 'SUBMITTED'`, d.insID, ref, s.now())
	return err == nil, err
}

// applyRefund is apply for a refund transfer's instruction; false when ev.Ref is not one.
func (s *Service) applyRefund(ctx context.Context, tx pgx.Tx, ev rails.PayoutEvent, now time.Time) (bool, error) {
	var refundID, riderID, insState, acctID string
	var amount int64
	err := tx.QueryRow(ctx, `SELECT t.refund_id::text, t.rider_id::text, i.state, coalesce(t.bank_account_id::text, ''), i.amount_minor
		FROM payment_instructions i JOIN refund_transfers t ON t.instruction_id = i.id WHERE i.id::text = $1 AND i.kind = 'REFUND'
		FOR UPDATE OF i, t`, ev.Ref).Scan(&refundID, &riderID, &insState, &acctID, &amount)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	rail := s.Rail.Rail()
	var value any
	if ev.ValueDate != "" {
		value = ev.ValueDate
	}
	switch ev.State {
	case rails.PayoutPaid:
		if insState != "SUBMITTED" && insState != "ACCEPTED" {
			return true, nil
		}
		if _, err := tx.Exec(ctx, `UPDATE payment_instructions SET state = 'SETTLED', fee_minor = $2, value_date = $3,
			provider_ref = coalesce(provider_ref, nullif($4, '')), updated_at = $5 WHERE id::text = $1`, ev.Ref, ev.Fee, value,
			ev.ProviderRef, now); err != nil {
			return true, err
		}
		if _, err := tx.Exec(ctx, `UPDATE refund_transfers SET state = 'PAID', fee_minor = $2, value_date = $3, updated_at = $4
			WHERE refund_id = $1`, refundID, ev.Fee, value, now); err != nil {
			return true, err
		}
		if _, err := tx.Exec(ctx, `UPDATE refunds SET state = 'PAID', updated_at = $2 WHERE id = $1`, refundID, now); err != nil {
			return true, err
		}
		if err := store.Expect(ctx, tx, "refund:"+refundID+":paid", "bank:"+FromAccount, 0, amount+ev.Fee, rail,
			valueDay(ev.ValueDate, now), now); err != nil {
			return true, err
		}
		slog.InfoContext(ctx, "refund transfer paid", "refund_id", refundID, "amount_minor", amount)
		return true, outbox.Write(ctx, tx, outbox.Message{Topic: Topic, Key: refundID, Payload: &paymentsv1.RefundTransferSettled{
			RefundId: refundID, RiderId: riderID, AmountMinor: amount, FeeMinor: ev.Fee, Rail: rail, ProviderRef: ev.ProviderRef,
			ValueDate: ev.ValueDate, AtMs: now.UnixMilli()}})
	case rails.PayoutFailed:
		if insState != "SUBMITTED" && insState != "ACCEPTED" {
			return true, nil
		}
		if _, err := tx.Exec(ctx, `UPDATE payment_instructions SET state = 'FAILED', failure_code = $2, updated_at = $3
			WHERE id::text = $1`, ev.Ref, ev.Reason, now); err != nil {
			return true, err
		}
		if err := s.invalidate(ctx, tx, acctID, ev.Reason); err != nil {
			return true, err
		}
		return true, s.redirect(ctx, tx, refundID, riderID, amount, ev.Reason, false, now)
	case rails.PayoutReturned:
		if insState != "SETTLED" {
			return true, nil
		}
		if _, err := tx.Exec(ctx, `UPDATE payment_instructions SET state = 'RETURNED', failure_code = $2, updated_at = $3
			WHERE id::text = $1`, ev.Ref, ev.Reason, now); err != nil {
			return true, err
		}
		if err := s.invalidate(ctx, tx, acctID, ev.Reason); err != nil {
			return true, err
		}
		if err := store.Expect(ctx, tx, "refund:"+refundID+":redirected", "bank:"+FromAccount, amount, 0, rail,
			valueDay(ev.ValueDate, now), now); err != nil {
			return true, err
		}
		return true, s.redirect(ctx, tx, refundID, riderID, amount, ev.Reason, true, now)
	}
	return true, apperr.New(apperr.Invalid, "", "refund transfer event state "+ev.State)
}

// redirect turns a transfer that failed or came back into a voucher (RefundRedirected;
// ledger refund:{id}:redirected, then pricing issues the voucher).
func (s *Service) redirect(ctx context.Context, tx pgx.Tx, refundID, riderID string, amount int64, reason string, returned bool,
	now time.Time) error {
	if _, err := tx.Exec(ctx, `UPDATE refund_transfers SET state = 'REDIRECTED', failure_reason = $2, updated_at = $3
		WHERE refund_id = $1`, refundID, reason, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE refunds SET destination = 'VOUCHER', state = 'PAID', updated_at = $2 WHERE id = $1`,
		refundID, now); err != nil {
		return err
	}
	if !returned {
		if err := store.Expect(ctx, tx, "refund:"+refundID+":redirected", "refund_payable:"+riderID, 0, amount, s.Rail.Rail(),
			rails.Day(now), now); err != nil {
			return err
		}
	}
	validity := domain.DefaultRefundParams().VoucherValidity
	if s.Params != nil {
		validity = s.Params().Refunds.VoucherValidity
	}
	expires := now.Add(validity)
	slog.InfoContext(ctx, "refund transfer redirected to a voucher", "refund_id", refundID, "reason", reason, "returned", returned)
	return outbox.Write(ctx, tx, outbox.Message{Topic: Topic, Key: refundID, Payload: &paymentsv1.RefundRedirected{
		RefundId: refundID, RiderId: riderID, AmountMinor: amount, Reason: reason, Returned: returned, Destination: "VOUCHER",
		VoucherExpiresAtMs: expires.UnixMilli(), Rail: s.Rail.Rail(), AtMs: now.UnixMilli()}})
}
