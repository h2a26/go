package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Invariant checks (payments-ledger TSD §5.8), run nightly on one pod. They only read.
const (
	CheckDayBalance      = "day_trial_balance"   // a business day's entries do not net to zero
	CheckAccountBalance  = "account_balance"     // account_balances differs from the sum of entries
	CheckNegativeAccount = "negative_liability"  // a voucher liability or refund payable below zero
	CheckOverpaid        = "overpaid_receivable" // a trip's receivable paid more than it owed
	CheckStaleReceivable = "stale_receivable"    // open more than 7 days (reported, not a violation)
)

// Violation is one broken invariant: the check and what it concerns (a date, an account
// code or a trip ID; never a person's details).
type Violation struct {
	Check, Subject string
	Amount         int64
}

// Settle is how long a transient state may last before it counts: a refund and its voucher,
// or a capture and its completion, are posted by different consumer groups.
const Settle = time.Hour

// Invariants runs every check at now and returns the violations and the count of stale
// receivables.
func (s Store) Invariants(ctx context.Context, now time.Time) ([]Violation, int, error) {
	var out []Violation
	add := func(check, sql string, args ...any) error {
		rows, err := s.Pool.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		vs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Violation, error) {
			v := Violation{Check: check}
			return v, r.Scan(&v.Subject, &v.Amount)
		})
		out = append(out, vs...)
		return err
	}
	// Per Malaysian business day (invariant 3, beyond the per-journal trigger).
	if err := add(CheckDayBalance, `SELECT (t.occurred_at AT TIME ZONE 'Asia/Kuala_Lumpur')::date::text,
		sum(CASE e.direction WHEN 'D' THEN e.amount_minor ELSE -e.amount_minor END)
		FROM ledger_entries e JOIN journal_transactions t ON t.id = e.txn_id
		GROUP BY 1 HAVING sum(CASE e.direction WHEN 'D' THEN e.amount_minor ELSE -e.amount_minor END) <> 0`); err != nil {
		return nil, 0, err
	}
	if err := add(CheckAccountBalance, `SELECT a.code, b.balance_minor - coalesce(x.sum, 0)
		FROM account_balances b JOIN accounts a ON a.id = b.account_id
		LEFT JOIN (SELECT e.account_id, sum(CASE WHEN e.direction = a2.normal_side THEN e.amount_minor ELSE -e.amount_minor END) AS sum
		  FROM ledger_entries e JOIN accounts a2 ON a2.id = e.account_id GROUP BY e.account_id) x ON x.account_id = b.account_id
		WHERE b.balance_minor <> coalesce(x.sum, 0)`); err != nil {
		return nil, 0, err
	}
	if err := add(CheckNegativeAccount, `SELECT a.code,
		sum(CASE WHEN e.direction = a.normal_side THEN e.amount_minor ELSE -e.amount_minor END)
		FROM ledger_entries e JOIN accounts a ON a.id = e.account_id JOIN journal_transactions t ON t.id = e.txn_id
		WHERE a.code LIKE 'voucher\_liability:%' OR a.code LIKE 'refund\_payable:%'
		GROUP BY a.code
		HAVING sum(CASE WHEN e.direction = a.normal_side THEN e.amount_minor ELSE -e.amount_minor END) < 0
		  AND max(t.posted_at) < $1`, now.Add(-Settle)); err != nil {
		return nil, 0, err
	}
	if err := add(CheckOverpaid, `SELECT trip_id::text, open_minor FROM receivable_items
		WHERE open_minor < 0 AND opened_at < $1`, now.Add(-Settle)); err != nil {
		return nil, 0, err
	}
	var stale int
	err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM receivable_items WHERE open_minor > 0 AND opened_at < $1`,
		now.Add(-7*24*time.Hour)).Scan(&stale)
	return out, stale, err
}
