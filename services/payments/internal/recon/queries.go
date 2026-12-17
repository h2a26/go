package recon

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/pgdb"
)

// Break is one row of recon_breaks.
type Break struct {
	ID, Kind, Rail, Subject string
	Amount                  int64
	SubjectDate             string
	DetectedAt              time.Time
	State, Resolution       string
	JournalRef, Note        string
	ResolvedBy              string
	ResolvedAt              time.Time
}

const breakCols = `id::text, kind, rail, subject, amount_minor, subject_date::text, detected_at, state, coalesce(resolution, ''),
	coalesce(journal_ref, ''), coalesce(note, ''), coalesce(resolved_by, ''), coalesce(resolved_at, 'epoch')`

// Breaks lists breaks in a state, newest first.
func (e *Engine) Breaks(ctx context.Context, state string, limit int) ([]Break, error) {
	if state == "" {
		state = "OPEN"
	}
	if state != "OPEN" && state != "RESOLVED" {
		return nil, apperr.New(apperr.Invalid, "", "state is OPEN or RESOLVED")
	}
	rows, err := e.Pool.Query(ctx, `SELECT `+breakCols+` FROM recon_breaks WHERE state = $1
		ORDER BY detected_at DESC, id DESC LIMIT $2`, state, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Break])
}

// Count is the open breaks of one kind and age.
type Count struct {
	Kind, Age string
	Count     int
	Amount    int64
}

// Counts totals the open breaks by kind and age.
func (e *Engine) Counts(ctx context.Context, now time.Time) ([]Count, error) {
	rows, err := e.Pool.Query(ctx, `SELECT kind, `+ageSQL+` AS age, count(*)::int, sum(amount_minor) FROM recon_breaks
		WHERE state = 'OPEN' GROUP BY kind, age ORDER BY kind, age`, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Count])
}

// LastRun is when reconciliation last finished; zero if never.
func (e *Engine) LastRun(ctx context.Context) (time.Time, error) {
	var at time.Time
	err := e.Pool.QueryRow(ctx, `SELECT last_run_at FROM recon_runs`).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil
	}
	return at, err
}

// Resolve closes an open break (PAY-BR-25): ADJUSTED citing a posted journal, or
// NO_ACTION with a note; a break whose money is in suspense only ADJUSTED. One Finance user
// resolves; moving money stays four-eyes through the manual journal it cites.
func (e *Engine) Resolve(ctx context.Context, id, resolution, journalRef, note, staff string) (Break, error) {
	note = strings.TrimSpace(note)
	journalRef = strings.TrimSpace(journalRef)
	switch {
	case staff == "":
		return Break{}, apperr.New(apperr.PermissionDenied, "", "a staff member is required")
	case resolution != Adjusted && resolution != NoAction:
		return Break{}, apperr.New(apperr.Invalid, "", "resolution is ADJUSTED or NO_ACTION")
	case utf8.RuneCountInString(note) < 10 || utf8.RuneCountInString(note) > 500:
		return Break{}, apperr.New(apperr.Invalid, "", "a note of 10 to 500 characters is required")
	case resolution == Adjusted && (journalRef == "" || len(journalRef) > 200):
		return Break{}, apperr.New(apperr.Invalid, ReasonAdjustmentRequired, "ADJUSTED cites the journal that corrects the break")
	case resolution == NoAction:
		journalRef = ""
	}
	if uuid.Validate(id) != nil {
		return Break{}, apperr.New(apperr.NotFound, ReasonBreakNotFound, "break not found")
	}
	b, err := e.get(ctx, e.Pool, id)
	if err != nil {
		return Break{}, err
	}
	if b.State != "OPEN" {
		return Break{}, apperr.New(apperr.FailedPrecondition, ReasonBreakResolved, "the break is already resolved")
	}
	if Suspense(b.Kind) && resolution != Adjusted {
		return Break{}, apperr.New(apperr.Invalid, ReasonAdjustmentRequired,
			"the money is in suspense: resolve it with the journal that moves it")
	}
	if resolution == Adjusted {
		found, err := e.Ledger.LookupJournals(ctx, "", []string{journalRef})
		if err != nil {
			return Break{}, err
		}
		if _, ok := found[journalRef]; !ok {
			return Break{}, apperr.New(apperr.FailedPrecondition, ReasonJournalNotFound, "no posted journal "+journalRef)
		}
	}
	err = pgdb.InTx(ctx, e.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE recon_breaks SET state = 'RESOLVED', resolution = $2, journal_ref = $3, note = $4,
			resolved_by = $5, resolved_at = $6 WHERE id = $1 AND state = 'OPEN'`,
			id, resolution, nullable(journalRef), note, staff, e.now())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(apperr.FailedPrecondition, ReasonBreakResolved, "the break is already resolved")
		}
		b, err = e.get(ctx, tx, id)
		return err
	})
	return b, err
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (e *Engine) get(ctx context.Context, q querier, id string) (Break, error) {
	rows := q.QueryRow(ctx, `SELECT `+breakCols+` FROM recon_breaks WHERE id = $1`, id)
	var b Break
	err := rows.Scan(&b.ID, &b.Kind, &b.Rail, &b.Subject, &b.Amount, &b.SubjectDate, &b.DetectedAt, &b.State, &b.Resolution,
		&b.JournalRef, &b.Note, &b.ResolvedBy, &b.ResolvedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, apperr.New(apperr.NotFound, ReasonBreakNotFound, "break not found")
	}
	return b, err
}

// Batch is one imported settlement batch.
type Batch struct {
	Rail, BatchID, ValueDate     string
	Gross, Fee, Net, Unexplained int64
	Lines, Matched               int
	BankAccount, BankRef         string
	ImportedAt                   time.Time
}

// Batches lists imported settlement batches, newest first.
func (e *Engine) Batches(ctx context.Context, limit int) ([]Batch, error) {
	rows, err := e.Pool.Query(ctx, `SELECT rail, batch_id, value_date::text, gross_minor, fee_minor, net_minor, unexplained_minor,
		lines, matched_lines, coalesce(bank_account, ''), coalesce(bank_ref, ''), imported_at FROM settlement_batches
		ORDER BY imported_at DESC, batch_id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Batch])
}
