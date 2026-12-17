package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Evidence tasks, case evidence, the purge and legal holds (TSD §5.7, slice T2 in §13.4).

// Task is one capture still to do.
type Task struct {
	CaseID, Phase string
	FinalSeq      uint64
	Attempts      int
}

// AddTask schedules a capture; a second one for the same case and phase is ignored.
func AddTask(ctx context.Context, q Q, caseID, phase string, finalSeq uint64, now time.Time) error {
	_, err := q.Exec(ctx, `INSERT INTO evidence_tasks (case_id, phase, final_seq, due_at, created_at)
		VALUES ($1, $2, $3, $4, $4) ON CONFLICT DO NOTHING`, caseID, phase, int64(finalSeq), now) //nolint:gosec // seq fits
	return err
}

// AddTripEndTasks schedules the trip-end capture for each open case on the trip.
func AddTripEndTasks(ctx context.Context, q Q, tripID string, finalSeq uint64, now time.Time) error {
	_, err := q.Exec(ctx, `INSERT INTO evidence_tasks (case_id, phase, final_seq, due_at, created_at)
		SELECT id, 'TRIP_END', $2, $3, $3 FROM cases WHERE trip_id = $1 AND state <> 'RESOLVED'
		ON CONFLICT DO NOTHING`, tripID, int64(finalSeq), now) //nolint:gosec // seq fits
	return err
}

// DueTasks are the captures due now, oldest first.
func DueTasks(ctx context.Context, q Q, now time.Time, limit int) ([]Task, error) {
	rows, err := q.Query(ctx, `SELECT case_id::text, phase, final_seq, attempts FROM evidence_tasks
		WHERE due_at <= $1 ORDER BY due_at LIMIT $2`, now, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Task, error) {
		var t Task
		var seq int64
		err := r.Scan(&t.CaseID, &t.Phase, &seq, &t.Attempts)
		t.FinalSeq = uint64(seq) //nolint:gosec // written from a uint64
		return t, err
	})
}

// RetryTask moves a failed capture to due.
func RetryTask(ctx context.Context, q Q, t Task, due time.Time) error {
	_, err := q.Exec(ctx, `UPDATE evidence_tasks SET attempts = attempts + 1, due_at = $3 WHERE case_id = $1 AND phase = $2`,
		t.CaseID, t.Phase, due)
	return err
}

// DoneTask removes a finished capture.
func DoneTask(ctx context.Context, q Q, t Task) error {
	_, err := q.Exec(ctx, `DELETE FROM evidence_tasks WHERE case_id = $1 AND phase = $2`, t.CaseID, t.Phase)
	return err
}

// StaleTasks counts captures still not done after the cut-off (rh_safety_evidence_missing).
func StaleTasks(ctx context.Context, q Q, before time.Time) (int64, error) {
	var n int64
	err := q.QueryRow(ctx, `SELECT count(*) FROM evidence_tasks WHERE created_at < $1`, before).Scan(&n)
	return n, err
}

// Item is one piece of evidence.
type Item struct {
	Seq                      int
	Source, Phase, ObjectKey string
	SHA256                   []byte
	Size                     int64
	Captured                 time.Time
}

// AddItem records captured evidence; false when the case already has this phase and source.
func AddItem(ctx context.Context, tx pgx.Tx, caseID string, it Item) (bool, error) {
	tag, err := tx.Exec(ctx, `INSERT INTO case_evidence (case_id, seq, source, phase, object_key, sha256, size_bytes, captured_at)
		SELECT $1, coalesce(max(seq), 0) + 1, $2, $3, $4, $5, $6, $7 FROM case_evidence WHERE case_id = $1
		ON CONFLICT (case_id, phase, source) DO NOTHING`, caseID, it.Source, it.Phase, it.ObjectKey, it.SHA256, it.Size, it.Captured)
	return tag.RowsAffected() == 1, err
}

// Items are a case's evidence in order.
func Items(ctx context.Context, q Q, caseID string) ([]Item, error) {
	rows, err := q.Query(ctx, `SELECT seq, source, phase, object_key, sha256, size_bytes, captured_at FROM case_evidence
		WHERE case_id = $1 ORDER BY seq`, caseID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Item])
}

// PurgeDue are resolved cases past purge_after without an active legal hold.
func PurgeDue(ctx context.Context, q Q, now time.Time, limit int) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT id::text FROM cases c WHERE purged_at IS NULL AND purge_after < $1
		AND NOT EXISTS (SELECT 1 FROM legal_holds h WHERE h.case_id = c.id AND h.lifted_at IS NULL)
		ORDER BY purge_after LIMIT $2`, now, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Purge removes a locked case's evidence rows, tasks and timeline and its personal fields,
// keeping kind, priority, timings and resolution for statistics (SAF-BR-13). The objects
// must be deleted first.
func Purge(ctx context.Context, tx pgx.Tx, caseID string, now time.Time) error {
	for _, sql := range []string{
		`DELETE FROM case_evidence WHERE case_id = $1`,
		`DELETE FROM evidence_tasks WHERE case_id = $1`,
		`DELETE FROM case_events WHERE case_id = $1`,
		`DELETE FROM ride_checks WHERE escalated_case_id = $1`,
		`DELETE FROM reports WHERE case_id = $1`,
	} {
		if _, err := tx.Exec(ctx, sql, caseID); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE cases SET trip_id = NULL, subject_rider_id = NULL, subject_driver_id = NULL,
		assignee = NULL, purged_at = $2, version = version + 1 WHERE id = $1`, caseID, now)
	return err
}

// Hold is a legal hold.
type Hold struct {
	ID, CaseID, Reason, AuthorityRef, PlacedBy, LiftedBy string
	Placed, ReviewBy                                     time.Time
	Lifted                                               *time.Time
}

const holdCols = `id::text, case_id::text, reason, coalesce(authority_ref, ''), placed_by, coalesce(lifted_by, ''),
	placed_at, review_by, lifted_at`

func scanHold(r pgx.Row) (Hold, error) {
	var h Hold
	err := r.Scan(&h.ID, &h.CaseID, &h.Reason, &h.AuthorityRef, &h.PlacedBy, &h.LiftedBy, &h.Placed, &h.ReviewBy, &h.Lifted)
	if errors.Is(err, pgx.ErrNoRows) {
		return h, ErrNotFound
	}
	return h, err
}

// InsertHold places a hold.
func InsertHold(ctx context.Context, tx pgx.Tx, h Hold) error {
	_, err := tx.Exec(ctx, `INSERT INTO legal_holds (id, case_id, reason, authority_ref, placed_by, placed_at, review_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, h.ID, h.CaseID, h.Reason, null(h.AuthorityRef), h.PlacedBy, h.Placed, h.ReviewBy)
	return err
}

// GetHold reads a hold.
func GetHold(ctx context.Context, q Q, id string) (Hold, error) {
	return scanHold(q.QueryRow(ctx, `SELECT `+holdCols+` FROM legal_holds WHERE id = $1`, id))
}

// SaveHold writes a hold's review date and lifting.
func SaveHold(ctx context.Context, tx pgx.Tx, h Hold) error {
	_, err := tx.Exec(ctx, `UPDATE legal_holds SET review_by = $2, lifted_by = $3, lifted_at = $4 WHERE id = $1`,
		h.ID, h.ReviewBy, null(h.LiftedBy), h.Lifted)
	return err
}

// ListHolds are a case's holds (lifted too), or the active ones, optionally only those due a review.
func ListHolds(ctx context.Context, q Q, caseID string, reviewDue bool, now time.Time) ([]Hold, error) {
	sql, args := `SELECT `+holdCols+` FROM legal_holds WHERE lifted_at IS NULL`, []any{}
	if caseID != "" {
		sql, args = `SELECT `+holdCols+` FROM legal_holds WHERE case_id = $1`, []any{caseID}
	}
	if reviewDue {
		args = append(args, now)
		sql += ` AND lifted_at IS NULL AND review_by < $` + string(rune('0'+len(args)))
	}
	rows, err := q.Query(ctx, sql+` ORDER BY review_by LIMIT 500`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Hold, error) { return scanHold(r) })
}

// HoldsDue counts active holds past their review date (rh_safety_legal_holds_review_due).
func HoldsDue(ctx context.Context, q Q, now time.Time) (int64, error) {
	var n int64
	err := q.QueryRow(ctx, `SELECT count(*) FROM legal_holds WHERE lifted_at IS NULL AND review_by < $1`, now).Scan(&n)
	return n, err
}
