package store

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/h2a26/go/internal/apperr"
)

// ReasonDayNotClosed: payouts read only a closed day (TSD §5.14).
const ReasonDayNotClosed = "DAY_NOT_CLOSED"

// PayablesPage is the most drivers one Payables call returns.
const PayablesPage = 500

// Payable is one driver's position at a closed day's end and now, on each account's normal
// side: what the platform owes them (driver_payable) and what they owe it.
type Payable struct {
	DriverID                          string
	ClosingPayable, ClosingReceivable int64
	CurrentPayable, CurrentReceivable int64
}

// Payables returns, by driver ID after after, the drivers whose driver_payable closed day
// above zero (TSD §5.14). The closing balances are fixed once the day is closed
// (PAY-BR-22); the current ones show what has moved since.
func (s Store) Payables(ctx context.Context, day, after string) ([]Payable, error) {
	if _, err := time.Parse(time.DateOnly, day); err != nil {
		return nil, apperr.New(apperr.Invalid, "", "day is YYYY-MM-DD")
	}
	if after == "" {
		after = uuid.Nil.String()
	} else if _, err := uuid.Parse(after); err != nil {
		return nil, apperr.New(apperr.Invalid, "", "after_driver_id is a UUID")
	}
	closed, err := s.final(ctx, day)
	if err != nil {
		return nil, err
	}
	if !closed {
		// A day before the ledger's first journal was never opened, so never closed: nothing
		// was owed on it. (Money posted to it later would still be paid: it stays in
		// driver_payable for the next closed day.)
		var before bool
		if err := s.Pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM journal_transactions WHERE accounting_date <= $1::date)`,
			day).Scan(&before); err != nil {
			return nil, err
		}
		if before {
			return nil, nil
		}
		return nil, apperr.New(apperr.FailedPrecondition, ReasonDayNotClosed, day+" is not closed")
	}
	// Closing balances are debit-positive: driver_payable is a liability, so negated.
	rows, err := s.Pool.Query(ctx, `WITH pay AS (
		  SELECT DISTINCT ON (a.id) a.owner_id, -b.closing_minor AS closing
		  FROM accounts a JOIN account_balances_daily b ON b.account_id = a.id
		  WHERE a.code LIKE 'driver_payable:%' AND a.owner_id > $2::uuid AND b.business_date <= $1::date
		  ORDER BY a.id, b.business_date DESC)
		SELECT pay.owner_id::text, pay.closing,
		  coalesce((SELECT b.closing_minor FROM accounts r JOIN account_balances_daily b ON b.account_id = r.id
		    WHERE r.code = 'driver_commission_receivable:' || pay.owner_id AND b.business_date <= $1::date
		    ORDER BY b.business_date DESC LIMIT 1), 0),
		  coalesce((SELECT cb.balance_minor FROM accounts c JOIN account_balances cb ON cb.account_id = c.id
		    WHERE c.code = 'driver_payable:' || pay.owner_id), 0),
		  coalesce((SELECT cb.balance_minor FROM accounts c JOIN account_balances cb ON cb.account_id = c.id
		    WHERE c.code = 'driver_commission_receivable:' || pay.owner_id), 0)
		FROM pay WHERE pay.closing > 0 ORDER BY pay.owner_id LIMIT $3`, day, after, PayablesPage)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Payable, error) {
		var p Payable
		err := r.Scan(&p.DriverID, &p.ClosingPayable, &p.ClosingReceivable, &p.CurrentPayable, &p.CurrentReceivable)
		return p, err
	})
}
