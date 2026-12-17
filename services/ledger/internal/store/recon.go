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

// Reasons for reconciliation (slice E2, TSD §5.13).
const (
	ReasonReconNotCurrent = "RECON_NOT_CURRENT"
	ReasonReconBreaksOpen = "RECON_BREAKS_OPEN"
)

// MaxLookup bounds one LookupJournals call.
const MaxLookup = 500

// JournalAmount is what a journal posted to one account, or in total.
type JournalAmount struct {
	Ref            string
	Debit, Credit  int64
	AccountingDate string
}

// LookupJournals returns the journals among refs that are posted, with their debits and
// credits on account; with no account, the journal's total debits and credits. A journal
// that never touched the account is found with zero amounts, which a caller expecting
// money there reads as a difference.
func (s Store) LookupJournals(ctx context.Context, account string, refs []string) ([]JournalAmount, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	if len(refs) > MaxLookup {
		return nil, apperr.New(apperr.Invalid, "", fmt.Sprintf("at most %d refs", MaxLookup))
	}
	if account != "" {
		if _, err := postings.Describe(account); err != nil {
			return nil, err
		}
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT r.external_ref, t.accounting_date::text,
		       COALESCE(sum(e.amount_minor) FILTER (WHERE e.direction = 'D'), 0),
		       COALESCE(sum(e.amount_minor) FILTER (WHERE e.direction = 'C'), 0)
		FROM journal_refs r
		JOIN journal_transactions t ON t.id = r.txn_id
		LEFT JOIN ledger_entries e ON e.txn_id = t.id
		     AND ($2 = '' OR e.account_id = (SELECT id FROM accounts WHERE code = $2))
		WHERE r.external_ref = ANY($1)
		GROUP BY r.external_ref, t.accounting_date
		ORDER BY r.external_ref`, refs, account)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (JournalAmount, error) {
		var j JournalAmount
		err := r.Scan(&j.Ref, &j.AccountingDate, &j.Debit, &j.Credit)
		return j, err
	})
}

// ReconDay is the open reconciliation breaks of one business date.
type ReconDay struct {
	Date  string
	Count int
	Minor int64
}

// ReportReconStatus replaces the open breaks payments reported last (PAY-BR-26).
func (s Store) ReportReconStatus(ctx context.Context, days []ReconDay) error {
	for _, d := range days {
		if _, err := time.Parse(time.DateOnly, d.Date); err != nil || d.Count <= 0 || d.Minor < 0 {
			return apperr.New(apperr.Invalid, "", fmt.Sprintf("recon day %+v", d))
		}
	}
	return pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM recon_status`); err != nil {
			return err
		}
		for _, d := range days {
			if _, err := tx.Exec(ctx, `INSERT INTO recon_status (day, open_breaks, open_minor) VALUES ($1, $2, $3)
				ON CONFLICT (day) DO UPDATE SET open_breaks = recon_status.open_breaks + EXCLUDED.open_breaks,
				open_minor = recon_status.open_minor + EXCLUDED.open_minor`, d.Date, d.Count, d.Minor); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO recon_reported (id, reported_at) VALUES (true, $1)
			ON CONFLICT (id) DO UPDATE SET reported_at = EXCLUDED.reported_at`, s.now().UTC())
		return err
	})
}

// reconClean refuses to close a month ending on last while reconciliation has not run
// since it ended, or its open breaks dated in or before it exceed PAY-P-19.
func (s Store) reconClean(ctx context.Context, last string) error {
	end, err := postings.DayStart(last)
	if err != nil {
		return err
	}
	end = end.AddDate(0, 0, 1)
	var at time.Time
	err = s.Pool.QueryRow(ctx, `SELECT reported_at FROM recon_reported`).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && at.Before(end)) {
		return apperr.New(apperr.FailedPrecondition, ReasonReconNotCurrent,
			"reconciliation has not run since the month ended")
	}
	if err != nil {
		return err
	}
	var n int
	var minor int64
	if err := s.Pool.QueryRow(ctx, `SELECT COALESCE(sum(open_breaks), 0), COALESCE(sum(open_minor), 0)
		FROM recon_status WHERE day <= $1`, last).Scan(&n, &minor); err != nil {
		return err
	}
	if tol := s.settings().ReconToleranceMinor; n > 0 && minor > tol {
		return apperr.New(apperr.FailedPrecondition, ReasonReconBreaksOpen,
			fmt.Sprintf("%d reconciliation breaks of %d sen are open for the month or before (tolerance %d)", n, minor, tol))
	}
	return nil
}
