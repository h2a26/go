package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/ledger/internal/postings"
)

// ReasonDayUnbalanced is a day whose debits and credits differ: it is not closed.
const ReasonDayUnbalanced = "DAY_UNBALANCED"

// maxCatchUp bounds the days one CloseDue call closes.
const maxCatchUp = 400

// CloseDue closes, oldest first, every business day whose next midnight (MYT) plus margin
// has passed at now (PAY-BR-22, TSD §5.12), and returns the days it closed.
func (s Store) CloseDue(ctx context.Context, now time.Time, margin time.Duration) ([]string, error) {
	var closed []string
	for range maxCatchUp {
		day, err := s.closeNext(ctx, now, margin)
		if err != nil || day == "" {
			return closed, err
		}
		closed = append(closed, day)
	}
	return closed, nil
}

// closeNext closes the first open day if it is due; "" when none is.
func (s Store) closeNext(ctx context.Context, now time.Time, margin time.Duration) (string, error) {
	var day string
	err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		day = ""
		var through *string
		if err := tx.QueryRow(ctx, "SELECT to_char(closed_through, 'YYYY-MM-DD') FROM ledger_period FOR UPDATE").Scan(&through); err != nil {
			return err
		}
		next := ""
		if through != nil {
			next = nextDay(*through)
		} else if err := tx.QueryRow(ctx, "SELECT coalesce(to_char(min(accounting_date), 'YYYY-MM-DD'), '') FROM journal_transactions").Scan(&next); err != nil {
			return err
		}
		if next == "" {
			return nil // nothing was ever posted
		}
		start, err := postings.DayStart(nextDay(next))
		if err != nil {
			return err
		}
		if now.Before(start.Add(margin)) {
			return nil
		}
		var journals, late int
		var debits, credits int64
		if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE late_for IS NOT NULL),
			coalesce((SELECT sum(e.amount_minor) FILTER (WHERE e.direction = 'D') FROM ledger_entries e JOIN journal_transactions j ON j.id = e.txn_id WHERE j.accounting_date = $1), 0),
			coalesce((SELECT sum(e.amount_minor) FILTER (WHERE e.direction = 'C') FROM ledger_entries e JOIN journal_transactions j ON j.id = e.txn_id WHERE j.accounting_date = $1), 0)
			FROM journal_transactions WHERE accounting_date = $1`, next).Scan(&journals, &late, &debits, &credits); err != nil {
			return err
		}
		if debits != credits {
			return apperr.New(apperr.Internal, ReasonDayUnbalanced, fmt.Sprintf("%s: debits %d, credits %d", next, debits, credits))
		}
		if _, err := tx.Exec(ctx, `INSERT INTO account_balances_daily (account_id, business_date, debits_minor, credits_minor, closing_minor)
			SELECT m.account_id, $1::date, m.d, m.c, coalesce((SELECT p.closing_minor FROM account_balances_daily p
			  WHERE p.account_id = m.account_id AND p.business_date < $1::date ORDER BY p.business_date DESC LIMIT 1), 0) + m.d - m.c
			FROM (SELECT e.account_id,
			        coalesce(sum(e.amount_minor) FILTER (WHERE e.direction = 'D'), 0) AS d,
			        coalesce(sum(e.amount_minor) FILTER (WHERE e.direction = 'C'), 0) AS c
			      FROM ledger_entries e JOIN journal_transactions j ON j.id = e.txn_id
			      WHERE j.accounting_date = $1::date GROUP BY e.account_id) m`, next); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ledger_days (business_date, journals, late_journals, debits_minor, credits_minor, closed_at)
			VALUES ($1, $2, $3, $4, $5, $6)`, next, journals, late, debits, credits, s.now().UTC()); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE ledger_period SET closed_through = $1", next); err != nil {
			return err
		}
		day = next
		return nil
	})
	return day, err
}

// ClosedThrough is the last closed business date, "" if none.
func (s Store) ClosedThrough(ctx context.Context) (string, error) {
	var through *string
	err := s.Pool.QueryRow(ctx, "SELECT to_char(closed_through, 'YYYY-MM-DD') FROM ledger_period").Scan(&through)
	if err != nil || through == nil {
		return "", err
	}
	return *through, nil
}

// Day is one business day's state.
type Day struct {
	Date            string
	Closed          bool
	Journals, Late  int
	Debits, Credits int64
	ClosedAt        time.Time
}

// Days lists the business days from..to with their totals: closed days from the close,
// open days counted live.
func (s Store) Days(ctx context.Context, from, to string) ([]Day, error) {
	rows, err := s.Pool.Query(ctx, `SELECT to_char(d, 'YYYY-MM-DD'), l.business_date IS NOT NULL,
		coalesce(l.journals, o.journals), coalesce(l.late_journals, o.late), coalesce(l.debits_minor, o.debits),
		coalesce(l.credits_minor, o.credits), coalesce(l.closed_at, 'epoch')
		FROM generate_series($1::date, $2::date, '1 day') AS d
		LEFT JOIN ledger_days l ON l.business_date = d::date
		LEFT JOIN LATERAL (
		  SELECT count(DISTINCT j.id)::int AS journals, count(DISTINCT j.id) FILTER (WHERE j.late_for IS NOT NULL)::int AS late,
		         coalesce(sum(e.amount_minor) FILTER (WHERE e.direction = 'D'), 0) AS debits,
		         coalesce(sum(e.amount_minor) FILTER (WHERE e.direction = 'C'), 0) AS credits
		  FROM journal_transactions j JOIN ledger_entries e ON e.txn_id = j.id
		  WHERE l.business_date IS NULL AND j.accounting_date = d::date) o ON true
		ORDER BY d`, from, to)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Day, error) {
		var d Day
		err := r.Scan(&d.Date, &d.Closed, &d.Journals, &d.Late, &d.Debits, &d.Credits, &d.ClosedAt)
		return d, err
	})
}

// Month is a month close (PAY-BR-22).
type Month struct {
	Month, State, ProposedBy, ApprovedBy string
	ProposedAt                           time.Time
	ApprovedAt                           *time.Time
}

// Reasons for month close.
const (
	ReasonMonthNotReady    = "MONTH_NOT_READY"
	ReasonMonthNotProposed = "MONTH_NOT_PROPOSED"
	ReasonSameStaff        = "SAME_STAFF"
)

// ProposeMonthClose asks for month (YYYY-MM) to be closed; every day of it must be closed.
// Proposing again returns the existing proposal.
func (s Store) ProposeMonthClose(ctx context.Context, staff, month string) (Month, error) {
	first, err := time.Parse("2006-01", month)
	if err != nil || staff == "" {
		return Month{}, apperr.New(apperr.Invalid, "", "month is YYYY-MM and a staff member is required")
	}
	last := first.AddDate(0, 1, -1).Format(time.DateOnly)
	through, err := s.ClosedThrough(ctx)
	if err != nil {
		return Month{}, err
	}
	if through == "" || through < last {
		return Month{}, apperr.New(apperr.FailedPrecondition, ReasonMonthNotReady,
			fmt.Sprintf("%s is not over or not every day is closed (closed through %q)", month, through))
	}
	if err := s.reconClean(ctx, last); err != nil {
		return Month{}, err
	}
	if _, err := s.Pool.Exec(ctx, `INSERT INTO ledger_months (month, state, proposed_by, proposed_at) VALUES ($1, 'PROPOSED', $2, $3)
		ON CONFLICT (month) DO NOTHING`, first, staff, s.now().UTC()); err != nil {
		return Month{}, err
	}
	return s.month(ctx, s.Pool, first, false)
}

// ApproveMonthClose closes a proposed month; the approver is not the proposer.
func (s Store) ApproveMonthClose(ctx context.Context, staff, month string) (Month, error) {
	first, err := time.Parse("2006-01", month)
	if err != nil || staff == "" {
		return Month{}, apperr.New(apperr.Invalid, "", "month is YYYY-MM and a staff member is required")
	}
	var out Month
	err = pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		m, err := s.month(ctx, tx, first, true)
		if err != nil {
			return err
		}
		if m.State == "CLOSED" {
			out = m
			return nil
		}
		if m.ProposedBy == staff {
			return apperr.New(apperr.PermissionDenied, ReasonSameStaff, "the proposer cannot also approve (four-eyes)")
		}
		if _, err := tx.Exec(ctx, `UPDATE ledger_months SET state = 'CLOSED', approved_by = $2, approved_at = $3 WHERE month = $1`,
			first, staff, s.now().UTC()); err != nil {
			return err
		}
		out, err = s.month(ctx, tx, first, false)
		return err
	})
	return out, err
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func (s Store) month(ctx context.Context, q querier, first time.Time, lock bool) (Month, error) {
	sql := `SELECT to_char(month, 'YYYY-MM'), state, proposed_by, proposed_at, coalesce(approved_by, ''), approved_at
		FROM ledger_months WHERE month = $1`
	if lock {
		sql += " FOR UPDATE"
	}
	var m Month
	err := q.QueryRow(ctx, sql, first).Scan(&m.Month, &m.State, &m.ProposedBy, &m.ProposedAt, &m.ApprovedBy, &m.ApprovedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, apperr.New(apperr.NotFound, ReasonMonthNotProposed, first.Format("2006-01")+" has not been proposed for close")
	}
	return m, err
}

// Months lists month closes, newest first.
func (s Store) Months(ctx context.Context) ([]Month, error) {
	rows, err := s.Pool.Query(ctx, `SELECT to_char(month, 'YYYY-MM'), state, proposed_by, proposed_at, coalesce(approved_by, ''), approved_at
		FROM ledger_months ORDER BY month DESC LIMIT 120`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Month, error) {
		var m Month
		err := r.Scan(&m.Month, &m.State, &m.ProposedBy, &m.ProposedAt, &m.ApprovedBy, &m.ApprovedAt)
		return m, err
	})
}
