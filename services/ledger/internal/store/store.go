// Package store is the ledger's posting engine and reads on PostgreSQL (payments-ledger
// TSD §5.6): one transaction claims the journal's external_ref, writes the journal and its
// entries, moves the maintained balances, the open receivable items and the earnings read
// model, and queues JournalPosted.
package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	ledgerv1 "github.com/h2a26/go/gen/rh/ledger/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/ledger/internal/postings"
)

// TopicJournalPosted is where JournalPosted goes (key: the first driver, else the subject).
const TopicJournalPosted = "ledger.journal.posted.v1"

// ReasonJournalNotFound is GetJournal for an unknown reference.
const ReasonJournalNotFound = "JOURNAL_NOT_FOUND"

// Store is the ledger on a pool.
type Store struct {
	Pool *pgxpool.Pool
	Now  func() time.Time
}

func (s Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Posted is the outcome of Post.
type Posted struct {
	TxnID string
	// Replay is true when the external_ref was already posted: nothing changed.
	Replay bool
}

// Post writes j once per external_ref (invariant 3: balanced; idempotent by reference).
func (s Store) Post(ctx context.Context, j postings.Journal) (Posted, error) {
	if err := j.Check(); err != nil {
		return Posted{}, err
	}
	var out Posted
	err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		var txn string
		err = tx.QueryRow(ctx, `INSERT INTO journal_refs (external_ref, txn_id) VALUES ($1, $2)
			ON CONFLICT (external_ref) DO NOTHING RETURNING txn_id::text`, j.Ref, id).Scan(&txn)
		if errors.Is(err, pgx.ErrNoRows) {
			out.Replay = true
			return tx.QueryRow(ctx, "SELECT txn_id::text FROM journal_refs WHERE external_ref = $1", j.Ref).Scan(&out.TxnID)
		}
		if err != nil {
			return err
		}
		out.TxnID = txn
		accounts, err := ensureAccounts(ctx, tx, j.Lines)
		if err != nil {
			return err
		}
		postedAt := s.now().UTC()
		if _, err := tx.Exec(ctx, `INSERT INTO journal_transactions (id, external_ref, type, template_version, occurred_at, posted_at)
			VALUES ($1, $2, $3, $4, $5, $6)`, txn, j.Ref, j.Type, j.Version, j.OccurredAt, postedAt); err != nil {
			return err
		}
		b := &pgx.Batch{}
		for i, l := range j.Lines {
			b.Queue(`INSERT INTO ledger_entries (txn_id, line, account_id, direction, amount_minor, line_kind, subject_id)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`, txn, i+1, accounts[l.Account].id, string(l.Side), l.Amount, l.Kind, nullUUID(l.Subject))
		}
		if err := tx.SendBatch(ctx, b).Close(); err != nil {
			return err
		}
		if err := moveBalances(ctx, tx, j.Lines, accounts); err != nil {
			return err
		}
		if err := moveReceivables(ctx, tx, j.Lines, postedAt); err != nil {
			return err
		}
		if err := addEarnings(ctx, tx, j.Earnings); err != nil {
			return err
		}
		return outbox.Write(ctx, tx, journalPosted(txn, j, postedAt))
	})
	return out, err
}

type account struct {
	id         string
	normal     postings.Side
	maintained bool
}

// ensureAccounts creates the journal's accounts on first use and returns them by code.
func ensureAccounts(ctx context.Context, tx pgx.Tx, lines []postings.Line) (map[string]account, error) {
	codes := make([]string, 0, len(lines))
	for _, l := range lines {
		if !slices.Contains(codes, l.Account) {
			codes = append(codes, l.Account)
		}
	}
	slices.Sort(codes)
	b := &pgx.Batch{}
	for _, c := range codes {
		a, err := postings.Describe(c)
		if err != nil {
			return nil, err
		}
		id, _ := uuid.NewV7()
		b.Queue(`INSERT INTO accounts (id, code, kind, owner_type, owner_id, normal_side, balance_maintained)
			VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (code) DO NOTHING`,
			id, a.Code, a.Kind, nullText(a.OwnerType), nullUUID(a.OwnerID), string(a.NormalSide), a.Maintained)
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, "SELECT code, id::text, normal_side, balance_maintained FROM accounts WHERE code = ANY($1)", codes)
	if err != nil {
		return nil, err
	}
	out := map[string]account{}
	for rows.Next() {
		var code, side string
		var a account
		if err := rows.Scan(&code, &a.id, &side, &a.maintained); err != nil {
			return nil, err
		}
		a.normal = postings.Side(side)
		out[code] = a
	}
	return out, rows.Err()
}

// moveBalances updates maintained balances, locking them in account order (no deadlocks).
func moveBalances(ctx context.Context, tx pgx.Tx, lines []postings.Line, accounts map[string]account) error {
	delta := map[string]int64{}
	for _, l := range lines {
		a := accounts[l.Account]
		if !a.maintained {
			continue
		}
		if l.Side == a.normal {
			delta[a.id] += l.Amount
		} else {
			delta[a.id] -= l.Amount
		}
	}
	for _, id := range slices.Sorted(maps.Keys(delta)) {
		if _, err := tx.Exec(ctx, `INSERT INTO account_balances (account_id, balance_minor, version) VALUES ($1, $2, 1)
			ON CONFLICT (account_id) DO UPDATE SET balance_minor = account_balances.balance_minor + excluded.balance_minor,
			version = account_balances.version + 1`, id, delta[id]); err != nil {
			return err
		}
	}
	return nil
}

// moveReceivables keeps receivable_items: a debit to rider_receivable opens or grows the
// trip's item, a credit settles it (and may come first).
func moveReceivables(ctx context.Context, tx pgx.Tx, lines []postings.Line, at time.Time) error {
	for _, l := range lines {
		rider, ok := strings.CutPrefix(l.Account, "rider_receivable:")
		if !ok || l.Subject == "" {
			continue
		}
		var original, open int64 = 0, -l.Amount
		if l.Side == postings.Debit {
			original, open = l.Amount, l.Amount
		}
		if _, err := tx.Exec(ctx, `INSERT INTO receivable_items AS r (trip_id, rider_id, original_minor, open_minor, opened_at, closed_at)
			VALUES ($1, $2, $3, $4::bigint, $5, CASE WHEN $4::bigint = 0 THEN $5::timestamptz END)
			ON CONFLICT (trip_id) DO UPDATE SET original_minor = r.original_minor + excluded.original_minor,
			  open_minor = r.open_minor + excluded.open_minor,
			  closed_at = CASE WHEN r.open_minor + excluded.open_minor = 0 THEN $5::timestamptz END`,
			l.Subject, rider, original, open, at); err != nil {
			return err
		}
	}
	return nil
}

func addEarnings(ctx context.Context, tx pgx.Tx, es []postings.Earning) error {
	for _, e := range es {
		if _, err := tx.Exec(ctx, `INSERT INTO driver_earnings_daily AS d (driver_id, business_date, line_kind, amount_minor, trips)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT (driver_id, business_date, line_kind)
			DO UPDATE SET amount_minor = d.amount_minor + excluded.amount_minor, trips = d.trips + excluded.trips`,
			e.DriverID, e.Date, e.Kind, e.Amount, e.Trips); err != nil {
			return err
		}
	}
	return nil
}

func journalPosted(txn string, j postings.Journal, postedAt time.Time) outbox.Message {
	e := &ledgerv1.JournalPosted{TxnId: txn, ExternalRef: j.Ref, Type: j.Type,
		OccurredAtMs: j.OccurredAt.UnixMilli(), PostedAtMs: postedAt.UnixMilli()}
	for _, l := range j.Lines {
		if !slices.Contains(e.AccountCodes, l.Account) {
			e.AccountCodes = append(e.AccountCodes, l.Account)
		}
		if l.Subject != "" && !slices.Contains(e.SubjectIds, l.Subject) {
			e.SubjectIds = append(e.SubjectIds, l.Subject)
		}
		a, _ := postings.Describe(l.Account)
		if a.OwnerType == "DRIVER" && !slices.Contains(e.DriverIds, a.OwnerID) {
			e.DriverIds = append(e.DriverIds, a.OwnerID)
		}
	}
	key := j.Ref
	switch {
	case len(e.DriverIds) > 0:
		key = e.DriverIds[0]
	case len(e.SubjectIds) > 0:
		key = e.SubjectIds[0]
	}
	return outbox.Message{Topic: TopicJournalPosted, Key: key, Payload: e}
}

// Balance is one account's balance on its normal side.
type Balance struct {
	Code   string
	Amount int64
	Normal postings.Side
}

// Balances returns each code's balance; an account never posted to is 0. Maintained
// accounts are read from account_balances, the others summed from entries.
func (s Store) Balances(ctx context.Context, codes []string) ([]Balance, error) {
	out := make([]Balance, 0, len(codes))
	for _, c := range codes {
		a, err := postings.Describe(c)
		if err != nil {
			return nil, err
		}
		var amt int64
		if a.Maintained {
			err = s.Pool.QueryRow(ctx, `SELECT coalesce((SELECT b.balance_minor FROM account_balances b JOIN accounts a ON a.id = b.account_id
				WHERE a.code = $1), 0)`, c).Scan(&amt)
		} else {
			err = s.Pool.QueryRow(ctx, `SELECT coalesce(sum(CASE WHEN e.direction = a.normal_side THEN e.amount_minor ELSE -e.amount_minor END), 0)
				FROM ledger_entries e JOIN accounts a ON a.id = e.account_id WHERE a.code = $1`, c).Scan(&amt)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, Balance{Code: c, Amount: amt, Normal: a.NormalSide})
	}
	return out, nil
}

// Position is what the platform owes a driver and what they owe it.
type Position struct{ Payable, Receivable int64 }

// DriverPosition reads driver_payable and driver_commission_receivable.
func (s Store) DriverPosition(ctx context.Context, driverID string) (Position, error) {
	bs, err := s.Balances(ctx, []string{postings.DriverPayable(driverID), postings.DriverCommissionReceivable(driverID)})
	if err != nil {
		return Position{}, err
	}
	return Position{Payable: bs[0].Amount, Receivable: bs[1].Amount}, nil
}

// EarningsRow is one line of one day.
type EarningsRow struct {
	Date   string
	Kind   string
	Amount int64
	Trips  int
}

// Earnings returns the driver's read-model rows between two business dates, inclusive.
func (s Store) Earnings(ctx context.Context, driverID, from, to string) ([]EarningsRow, error) {
	rows, err := s.Pool.Query(ctx, `SELECT to_char(business_date, 'YYYY-MM-DD'), line_kind, amount_minor, trips
		FROM driver_earnings_daily WHERE driver_id = $1 AND business_date BETWEEN $2 AND $3
		ORDER BY business_date, line_kind`, driverID, from, to)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (EarningsRow, error) {
		var e EarningsRow
		err := r.Scan(&e.Date, &e.Kind, &e.Amount, &e.Trips)
		return e, err
	})
}

// Journal reads one transaction by external reference.
func (s Store) Journal(ctx context.Context, ref string) (*ledgerv1.JournalTransaction, error) {
	t := &ledgerv1.JournalTransaction{ExternalRef: ref}
	var occurred, posted time.Time
	err := s.Pool.QueryRow(ctx, `SELECT t.id::text, t.type, t.template_version, t.occurred_at, t.posted_at
		FROM journal_refs r JOIN journal_transactions t ON t.id = r.txn_id WHERE r.external_ref = $1`, ref).
		Scan(&t.TxnId, &t.Type, &t.TemplateVersion, &occurred, &posted)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(apperr.NotFound, ReasonJournalNotFound, fmt.Sprintf("no journal %q", ref))
	}
	if err != nil {
		return nil, err
	}
	t.OccurredAtMs, t.PostedAtMs = occurred.UnixMilli(), posted.UnixMilli()
	rows, err := s.Pool.Query(ctx, `SELECT a.code, e.direction, e.amount_minor, e.line_kind, coalesce(e.subject_id::text, '')
		FROM ledger_entries e JOIN accounts a ON a.id = e.account_id WHERE e.txn_id = $1 ORDER BY e.line`, t.TxnId)
	if err != nil {
		return nil, err
	}
	t.Entries, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (*ledgerv1.Entry, error) {
		e := &ledgerv1.Entry{}
		err := r.Scan(&e.AccountCode, &e.Direction, &e.AmountMinor, &e.LineKind, &e.SubjectId)
		return e, err
	})
	return t, err
}

// TrialBalance is Σ debits − Σ credits over every entry; anything but 0 is a page.
func (s Store) TrialBalance(ctx context.Context) (int64, error) {
	var tb int64
	err := s.Pool.QueryRow(ctx, `SELECT coalesce(sum(CASE direction WHEN 'D' THEN amount_minor ELSE -amount_minor END), 0)
		FROM ledger_entries`).Scan(&tb)
	return tb, err
}

func nullUUID(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}
