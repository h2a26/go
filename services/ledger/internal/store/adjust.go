package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/ledger/internal/chart"
	"github.com/h2a26/go/services/ledger/internal/postings"
)

// Adjustment kinds, states, journal types and reasons (PAY-BR-21, TSD §5.12).
const (
	KindManual   = "MANUAL"
	KindReversal = "REVERSAL"

	StatePending  = "PENDING"
	StatePosted   = "POSTED"
	StateRejected = "REJECTED"

	TypeManual   = "MANUAL_ADJUSTMENT"
	TypeReversal = "REVERSAL"

	ReasonAdjustmentNotFound = "ADJUSTMENT_NOT_FOUND"
	ReasonAdjustmentDecided  = "ADJUSTMENT_DECIDED"
	ReasonAlreadyReversed    = "ALREADY_REVERSED"
	ReasonNotReversible      = "NOT_REVERSIBLE"
)

// ReasonCodes are why Finance adjusts the books.
var ReasonCodes = []string{"CORRECTION", "RECLASSIFICATION", "DUPLICATE_POSTING", "OPENING_BALANCE", "OTHER"}

// Limits on a manual journal.
const (
	maxLines  = 20
	maxAmount = 100_000_000_00 // RM 100 million, in sen
)

// AdjustmentLine is one line of a manual journal.
type AdjustmentLine struct {
	Account string `json:"account"`
	Side    string `json:"side"`
	Amount  int64  `json:"amount_minor"`
	Subject string `json:"subject_id,omitempty"`
}

// Adjustment is a proposed manual journal or reversal.
type Adjustment struct {
	ID, RequestID, Kind, State string
	Lines                      []AdjustmentLine
	ReversesRef, Reason, Note  string
	ProposedBy                 string
	ProposedAt                 time.Time
	DecidedBy, DecisionNote    string
	DecidedAt                  *time.Time
}

// Ref is the journal an approved adjustment posts.
func (a Adjustment) Ref() string { return "adj:" + a.ID }

func invalid(format string, args ...any) error {
	return apperr.New(apperr.Invalid, "", fmt.Sprintf(format, args...))
}

// checkProposal validates a proposal against the chart (it is checked again at approval).
func checkProposal(a Adjustment, ch chart.Chart) error {
	if a.ProposedBy == "" {
		return apperr.New(apperr.PermissionDenied, "", "a staff member is required")
	}
	if a.RequestID == "" || len(a.RequestID) > 100 {
		return invalid("request_id is 1 to 100 characters")
	}
	if !slices.Contains(ReasonCodes, a.Reason) {
		return invalid("reason_code is one of %v", ReasonCodes)
	}
	if n := len(strings.TrimSpace(a.Note)); n < 10 || n > 500 {
		return invalid("note is 10 to 500 characters")
	}
	switch a.Kind {
	case KindReversal:
		if a.ReversesRef == "" || len(a.Lines) > 0 {
			return invalid("a reversal names reverses_ref and no lines")
		}
		return nil
	case KindManual:
		if a.ReversesRef != "" {
			return invalid("a manual journal has no reverses_ref")
		}
		return checkLines(a.Lines, ch)
	}
	return invalid("kind is MANUAL or REVERSAL")
}

func checkLines(lines []AdjustmentLine, ch chart.Chart) error {
	if len(lines) < 2 || len(lines) > maxLines {
		return invalid("a manual journal has 2 to %d lines", maxLines)
	}
	var d, c int64
	for i, l := range lines {
		if l.Side != string(postings.Debit) && l.Side != string(postings.Credit) {
			return invalid("line %d: direction is D or C", i+1)
		}
		if l.Amount <= 0 || l.Amount > maxAmount {
			return invalid("line %d: amount_minor is 1 to %d", i+1, int64(maxAmount))
		}
		if err := ch.Allow(l.Account); err != nil {
			return err
		}
		if l.Subject != "" {
			if _, err := uuid.Parse(l.Subject); err != nil {
				return invalid("line %d: subject_id is not a UUID", i+1)
			}
		}
		if strings.HasPrefix(l.Account, "rider_receivable:") && l.Subject == "" {
			return invalid("line %d: a rider_receivable line names its trip in subject_id", i+1)
		}
		if l.Side == string(postings.Debit) {
			d += l.Amount
		} else {
			c += l.Amount
		}
	}
	if d != c {
		return apperr.New(apperr.Invalid, postings.ReasonUnbalanced, fmt.Sprintf("debits %d, credits %d", d, c))
	}
	return nil
}

// ProposeAdjustment records a proposal; the same staff member and request ID return the
// existing one.
func (s Store) ProposeAdjustment(ctx context.Context, a Adjustment) (Adjustment, error) {
	if err := checkProposal(a, s.chart()); err != nil {
		return Adjustment{}, err
	}
	if a.Kind == KindReversal {
		if err := s.reversible(ctx, s.Pool, a.ReversesRef); err != nil {
			return Adjustment{}, err
		}
	}
	id, _ := uuid.NewV7()
	lines, _ := json.Marshal(nonNil(a.Lines))
	_, err := s.Pool.Exec(ctx, `INSERT INTO adjustments (id, request_id, kind, state, lines, reverses_ref, reason_code, note, proposed_by, proposed_at)
		VALUES ($1, $2, $3, 'PENDING', $4, $5, $6, $7, $8, $9) ON CONFLICT (proposed_by, request_id) DO NOTHING`,
		id, a.RequestID, a.Kind, lines, nullText(a.ReversesRef), a.Reason, strings.TrimSpace(a.Note), a.ProposedBy, s.now().UTC())
	if pgdb.UniqueViolation(err, "one_pending_reversal") {
		return Adjustment{}, apperr.New(apperr.AlreadyExists, ReasonAlreadyReversed, "a reversal of "+a.ReversesRef+" is already pending")
	}
	if err != nil {
		return Adjustment{}, err
	}
	return s.adjustmentBy(ctx, s.Pool, "proposed_by = $1 AND request_id = $2", false, a.ProposedBy, a.RequestID)
}

func nonNil(l []AdjustmentLine) []AdjustmentLine {
	if l == nil {
		return []AdjustmentLine{}
	}
	return l
}

// reversible checks that ref is a posted journal that is not a reversal and not reversed.
func (s Store) reversible(ctx context.Context, q querier, ref string) error {
	var reverses, reversedBy *string
	err := q.QueryRow(ctx, `SELECT t.reverses::text, (SELECT r.id::text FROM journal_transactions r WHERE r.reverses = t.id)
		FROM journal_refs j JOIN journal_transactions t ON t.id = j.txn_id WHERE j.external_ref = $1`, ref).Scan(&reverses, &reversedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return apperr.New(apperr.NotFound, ReasonJournalNotFound, fmt.Sprintf("no journal %q", ref))
	}
	if err != nil {
		return err
	}
	if reverses != nil {
		return apperr.New(apperr.FailedPrecondition, ReasonNotReversible, ref+" is a reversal; post a new journal instead")
	}
	if reversedBy != nil {
		return apperr.New(apperr.AlreadyExists, ReasonAlreadyReversed, ref+" is already reversed")
	}
	return nil
}

// ApproveAdjustment posts a pending adjustment as journal adj:{id}; the approver is not
// the proposer. Approving again by the same approver returns the posted adjustment.
func (s Store) ApproveAdjustment(ctx context.Context, staff, id, note string) (Adjustment, error) {
	var out Adjustment
	err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		a, err := s.decidable(ctx, tx, staff, id, StatePosted)
		if err != nil || a.State == StatePosted {
			out = a
			return err
		}
		if a.ProposedBy == staff {
			return apperr.New(apperr.PermissionDenied, ReasonSameStaff, "the proposer cannot also approve (four-eyes)")
		}
		j, err := s.adjustmentJournal(ctx, tx, a)
		if err != nil {
			return err
		}
		if _, err := s.post(ctx, tx, j); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE adjustments SET state = 'POSTED', decided_by = $2, decided_at = $3, decision_note = $4 WHERE id = $1`,
			id, staff, s.now().UTC(), strings.TrimSpace(note)); err != nil {
			return err
		}
		out, err = s.adjustmentBy(ctx, tx, "id = $1", false, id)
		return err
	})
	return out, err
}

// RejectAdjustment closes a pending adjustment without posting; the proposer may withdraw
// their own.
func (s Store) RejectAdjustment(ctx context.Context, staff, id, note string) (Adjustment, error) {
	var out Adjustment
	err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		a, err := s.decidable(ctx, tx, staff, id, StateRejected)
		if err != nil || a.State == StateRejected {
			out = a
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE adjustments SET state = 'REJECTED', decided_by = $2, decided_at = $3, decision_note = $4 WHERE id = $1`,
			id, staff, s.now().UTC(), strings.TrimSpace(note)); err != nil {
			return err
		}
		out, err = s.adjustmentBy(ctx, tx, "id = $1", false, id)
		return err
	})
	return out, err
}

// decidable locks a pending adjustment. An adjustment already decided the same way by the
// same staff member is returned as is (a retried call); otherwise a decided one is refused.
func (s Store) decidable(ctx context.Context, tx pgx.Tx, staff, id, decision string) (Adjustment, error) {
	if staff == "" {
		return Adjustment{}, apperr.New(apperr.PermissionDenied, "", "a staff member is required")
	}
	if _, err := uuid.Parse(id); err != nil {
		return Adjustment{}, apperr.New(apperr.NotFound, ReasonAdjustmentNotFound, "no adjustment "+id)
	}
	a, err := s.adjustmentBy(ctx, tx, "id = $1", true, id)
	if err != nil {
		return a, err
	}
	switch {
	case a.State == StatePending:
		return a, nil
	case a.State == decision && a.DecidedBy == staff:
		return a, nil
	}
	return Adjustment{}, apperr.New(apperr.FailedPrecondition, ReasonAdjustmentDecided, "the adjustment is already "+a.State)
}

// adjustmentJournal builds the journal an adjustment posts.
func (s Store) adjustmentJournal(ctx context.Context, tx pgx.Tx, a Adjustment) (postings.Journal, error) {
	now := s.now().UTC()
	j := postings.Journal{Ref: a.Ref(), Version: postings.TemplateVersion, OccurredAt: now}
	switch a.Kind {
	case KindManual:
		if err := checkLines(a.Lines, s.chart()); err != nil {
			return j, err // the chart changed since the proposal
		}
		j.Type = TypeManual
		for _, l := range a.Lines {
			j.Lines = append(j.Lines, postings.Line{Account: l.Account, Side: postings.Side(l.Side), Amount: l.Amount,
				Kind: postings.KindAdjustment, Subject: l.Subject})
		}
	case KindReversal:
		if err := s.reversible(ctx, tx, a.ReversesRef); err != nil {
			return j, err
		}
		j.Type = TypeReversal
		if err := tx.QueryRow(ctx, "SELECT txn_id::text FROM journal_refs WHERE external_ref = $1", a.ReversesRef).Scan(&j.Reverses); err != nil {
			return j, err
		}
		rows, err := tx.Query(ctx, `SELECT a.code, e.direction, e.amount_minor, e.line_kind, coalesce(e.subject_id::text, '')
			FROM ledger_entries e JOIN accounts a ON a.id = e.account_id WHERE e.txn_id = $1 ORDER BY e.line`, j.Reverses)
		if err != nil {
			return j, err
		}
		j.Lines, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (postings.Line, error) {
			var l postings.Line
			var side string
			err := r.Scan(&l.Account, &side, &l.Amount, &l.Kind, &l.Subject)
			l.Side = postings.Debit
			if side == string(postings.Debit) {
				l.Side = postings.Credit
			}
			return l, err
		})
		if err != nil {
			return j, err
		}
	}
	// A driver's payable moved by hand shows on their earnings, so earnings still add up to
	// the payable.
	byDriver := map[string]int64{}
	for _, l := range j.Lines {
		if d, ok := strings.CutPrefix(l.Account, "driver_payable:"); ok {
			if l.Side == postings.Credit {
				byDriver[d] += l.Amount
			} else {
				byDriver[d] -= l.Amount
			}
		}
	}
	for _, d := range slices.Sorted(maps.Keys(byDriver)) {
		if byDriver[d] != 0 {
			j.Earnings = append(j.Earnings, postings.Earning{DriverID: d, Date: postings.BusinessDate(now),
				Kind: postings.KindAdjustment, Amount: byDriver[d]})
		}
	}
	return j, nil
}

func (s Store) adjustmentBy(ctx context.Context, q querier, where string, lock bool, args ...any) (Adjustment, error) {
	sql := `SELECT id::text, request_id, kind, state, lines, coalesce(reverses_ref, ''), reason_code, note, proposed_by, proposed_at,
		coalesce(decided_by, ''), decided_at, decision_note FROM adjustments WHERE ` + where
	if lock {
		sql += " FOR UPDATE"
	}
	a, err := scanAdjustment(q.QueryRow(ctx, sql, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return a, apperr.New(apperr.NotFound, ReasonAdjustmentNotFound, "no such adjustment")
	}
	return a, err
}

func scanAdjustment(r pgx.Row) (Adjustment, error) {
	var a Adjustment
	var lines []byte
	if err := r.Scan(&a.ID, &a.RequestID, &a.Kind, &a.State, &lines, &a.ReversesRef, &a.Reason, &a.Note, &a.ProposedBy,
		&a.ProposedAt, &a.DecidedBy, &a.DecidedAt, &a.DecisionNote); err != nil {
		return a, err
	}
	return a, json.Unmarshal(lines, &a.Lines)
}

// Adjustments lists adjustments in a state ("" for all), newest first.
func (s Store) Adjustments(ctx context.Context, state string, limit int) ([]Adjustment, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := s.Pool.Query(ctx, `SELECT id::text, request_id, kind, state, lines, coalesce(reverses_ref, ''), reason_code, note,
		proposed_by, proposed_at, coalesce(decided_by, ''), decided_at, decision_note FROM adjustments
		WHERE $1 = '' OR state = $1 ORDER BY proposed_at DESC LIMIT $2`, state, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Adjustment, error) { return scanAdjustment(r) })
}
