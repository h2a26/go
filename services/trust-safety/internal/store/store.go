// Package store keeps trust-safety's state on PostgreSQL with hand-written SQL
// (conventions §2). A case changes only inside a transaction that locks its row; its
// timeline and the events the change causes are written in the same transaction.
package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/h2a26/go/internal/pgdb"
)

// Q is a pool or a transaction.
type Q interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Store is trust-safety on a pool.
type Store struct{ Pool *pgxpool.Pool }

// InTx runs fn in one transaction.
func (s Store) InTx(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgdb.InTx(ctx, s.Pool, fn)
}

// ErrNotFound is a missing row.
var ErrNotFound = errors.New("not found")

// Case is one row of cases.
type Case struct {
	ID, Kind, State, TripID, RiderID, DriverID, Assignee, Resolution, ParamsVersion string
	// Signal is a FRAUD case's signal (TSD §13.10).
	Signal                       string
	Priority                     int
	AckBy, ResolveBy, Opened     time.Time
	Acked, ResolvedAt, Escalated *time.Time
	PurgeAfter, Purged           *time.Time
	LegalHold                    bool
}

const caseCols = `id::text, kind, state, coalesce(trip_id::text, ''), coalesce(subject_rider_id::text, ''),
	coalesce(subject_driver_id::text, ''), coalesce(assignee, ''), coalesce(resolution_code, ''), params_version, priority,
	sla_ack_by, sla_resolve_by, opened_at, acked_at, resolved_at, escalated_at, purge_after, purged_at,
	EXISTS (SELECT 1 FROM legal_holds h WHERE h.case_id = cases.id AND h.lifted_at IS NULL), coalesce(signal, '')`

func scanCase(r pgx.Row) (Case, error) {
	var c Case
	err := r.Scan(&c.ID, &c.Kind, &c.State, &c.TripID, &c.RiderID, &c.DriverID, &c.Assignee, &c.Resolution,
		&c.ParamsVersion, &c.Priority, &c.AckBy, &c.ResolveBy, &c.Opened, &c.Acked, &c.ResolvedAt, &c.Escalated,
		&c.PurgeAfter, &c.Purged, &c.LegalHold, &c.Signal)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

func null(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// InsertCase adds a case; when one of its kind may be open only once (an SOS or a lost item per
// trip, a quality review per driver) and already is, it returns the open case and false.
func InsertCase(ctx context.Context, tx pgx.Tx, c Case) (Case, bool, error) {
	tag, err := tx.Exec(ctx, `INSERT INTO cases (id, kind, priority, state, trip_id, subject_rider_id, subject_driver_id,
		sla_ack_by, sla_resolve_by, opened_at, params_version, signal) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
		ON CONFLICT DO NOTHING`,
		c.ID, c.Kind, c.Priority, c.State, null(c.TripID), null(c.RiderID), null(c.DriverID), c.AckBy, c.ResolveBy, c.Opened,
		c.ParamsVersion, null(c.Signal))
	if err != nil {
		return Case{}, false, err
	}
	if tag.RowsAffected() == 1 {
		return c, true, nil
	}
	// An open case of the kind already exists (one_open_sos_per_trip, one_open_lost_item_per_trip,
	// one_open_quality_review_per_driver, one_open_fraud_per_signal).
	var row pgx.Row
	switch c.Kind {
	case "QUALITY_REVIEW":
		row = tx.QueryRow(ctx, `SELECT `+caseCols+` FROM cases WHERE subject_driver_id = $1 AND kind = $2
			AND state <> 'RESOLVED'`, c.DriverID, c.Kind)
	case "FRAUD":
		row = tx.QueryRow(ctx, `SELECT `+caseCols+` FROM cases WHERE subject_driver_id IS NOT DISTINCT FROM $1::uuid
			AND subject_rider_id IS NOT DISTINCT FROM $2::uuid AND signal = $3 AND kind = 'FRAUD' AND state <> 'RESOLVED'`,
			null(c.DriverID), null(c.RiderID), c.Signal)
	default:
		row = tx.QueryRow(ctx, `SELECT `+caseCols+` FROM cases WHERE trip_id = $1 AND kind = $2 AND state <> 'RESOLVED'`,
			c.TripID, c.Kind)
	}
	open, err := scanCase(row)
	return open, false, err
}

// GetCase reads a case; lock takes its row for the transaction.
func GetCase(ctx context.Context, q Q, id string, lock bool) (Case, error) {
	sql := `SELECT ` + caseCols + ` FROM cases WHERE id = $1`
	if lock {
		sql += ` FOR UPDATE`
	}
	return scanCase(q.QueryRow(ctx, sql, id))
}

// ListCases is the queue (open cases by priority, then age) or the latest resolved ones.
func ListCases(ctx context.Context, q Q, resolved bool, limit int) ([]Case, error) {
	sql := `SELECT ` + caseCols + ` FROM cases WHERE state <> 'RESOLVED' ORDER BY priority, opened_at LIMIT $1`
	if resolved {
		sql = `SELECT ` + caseCols + ` FROM cases WHERE state = 'RESOLVED' ORDER BY resolved_at DESC LIMIT $1`
	}
	rows, err := q.Query(ctx, sql, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Case, error) { return scanCase(r) })
}

// SaveCase writes a locked case's changing fields.
func SaveCase(ctx context.Context, tx pgx.Tx, c Case) error {
	_, err := tx.Exec(ctx, `UPDATE cases SET state = $2, assignee = $3, acked_at = $4, resolved_at = $5,
		resolution_code = $6, escalated_at = $7, subject_driver_id = $8, purge_after = $9, version = version + 1 WHERE id = $1`,
		c.ID, c.State, null(c.Assignee), c.Acked, c.ResolvedAt, null(c.Resolution), c.Escalated, null(c.DriverID), c.PurgeAfter)
	return err
}

// Event is one timeline entry.
type Event struct {
	Seq               int
	Type, Actor, Text string
	At                time.Time
}

// AppendEvent adds a timeline entry; the case row must be locked (or new) in tx.
func AppendEvent(ctx context.Context, tx pgx.Tx, caseID string, e Event) error {
	_, err := tx.Exec(ctx, `INSERT INTO case_events (case_id, seq, type, actor, text, at)
		SELECT $1, coalesce(max(seq), 0) + 1, $2, $3, $4, $5 FROM case_events WHERE case_id = $1`,
		caseID, e.Type, e.Actor, e.Text, e.At)
	return err
}

// Timeline is a case's entries in order.
func Timeline(ctx context.Context, q Q, caseID string) ([]Event, error) {
	rows, err := q.Query(ctx, `SELECT seq, type, actor, text, at FROM case_events WHERE case_id = $1 ORDER BY seq`, caseID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Event])
}

// Flag is one row of risk_flags.
type Flag struct {
	ID, SubjectType, SubjectID, Flag, Source, CaseID, Action, Reason, Actor, ClearedBy string
	Created                                                                            time.Time
	Cleared                                                                            *time.Time
}

const flagCols = `id::text, subject_type, subject_id, flag, source, coalesce(case_id::text, ''), action, reason, actor,
	coalesce(cleared_by, ''), created_at, cleared_at`

func scanFlag(r pgx.Row) (Flag, error) {
	var f Flag
	err := r.Scan(&f.ID, &f.SubjectType, &f.SubjectID, &f.Flag, &f.Source, &f.CaseID, &f.Action, &f.Reason, &f.Actor,
		&f.ClearedBy, &f.Created, &f.Cleared)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, ErrNotFound
	}
	return f, err
}

// InsertFlag adds a flag.
func InsertFlag(ctx context.Context, tx pgx.Tx, f Flag) error {
	_, err := tx.Exec(ctx, `INSERT INTO risk_flags (id, subject_type, subject_id, flag, source, case_id, action, reason,
		actor, created_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, f.ID, f.SubjectType, f.SubjectID, f.Flag, f.Source,
		null(f.CaseID), f.Action, f.Reason, f.Actor, f.Created)
	return err
}

// GetFlag reads a flag, locked.
func GetFlag(ctx context.Context, tx pgx.Tx, id string) (Flag, error) {
	return scanFlag(tx.QueryRow(ctx, `SELECT `+flagCols+` FROM risk_flags WHERE id = $1 FOR UPDATE`, id))
}

// ClearFlag marks a flag cleared.
func ClearFlag(ctx context.Context, tx pgx.Tx, id, by string, at time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE risk_flags SET cleared_by = $2, cleared_at = $3 WHERE id = $1`, id, by, at)
	return err
}

// CaseFlags are a case's flags, oldest first.
func CaseFlags(ctx context.Context, q Q, caseID string) ([]Flag, error) {
	rows, err := q.Query(ctx, `SELECT `+flagCols+` FROM risk_flags WHERE case_id = $1 ORDER BY created_at, id`, caseID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Flag, error) { return scanFlag(r) })
}

// OpenFlags are a subject's uncleared flags with the given action.
func OpenFlags(ctx context.Context, q Q, subjectType, subjectID, action string) ([]Flag, error) {
	rows, err := q.Query(ctx, `SELECT `+flagCols+` FROM risk_flags WHERE subject_type = $1 AND subject_id = $2
		AND cleared_by IS NULL AND action = $3 ORDER BY created_at`, subjectType, subjectID, action)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Flag, error) { return scanFlag(r) })
}

// ReplaceLink revokes the owner's live link for the trip and stores a new one.
func ReplaceLink(ctx context.Context, tx pgx.Tx, hash []byte, tripID, owner string, at time.Time) error {
	if _, err := tx.Exec(ctx, `UPDATE share_links SET revoked_at = $3 WHERE trip_id = $1 AND owner_user_id = $2
		AND revoked_at IS NULL`, tripID, owner, at); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO share_links (token_hash, trip_id, owner_user_id, created_at) VALUES ($1,$2,$3,$4)`,
		hash, tripID, owner, at)
	return err
}

// RevokeLinks revokes the owner's live link for the trip.
func RevokeLinks(ctx context.Context, q Q, tripID, owner string, at time.Time) error {
	_, err := q.Exec(ctx, `UPDATE share_links SET revoked_at = $3 WHERE trip_id = $1 AND owner_user_id = $2
		AND revoked_at IS NULL`, tripID, owner, at)
	return err
}

// ResolveLink is a live link's trip and expiry (zero while the trip runs).
func ResolveLink(ctx context.Context, q Q, hash []byte, now time.Time) (string, *time.Time, error) {
	var trip string
	var exp *time.Time
	err := q.QueryRow(ctx, `SELECT trip_id::text, expires_at FROM share_links WHERE token_hash = $1 AND revoked_at IS NULL
		AND (expires_at IS NULL OR expires_at > $2)`, hash, now).Scan(&trip, &exp)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, ErrNotFound
	}
	return trip, exp, err
}

// HasLiveLink says whether the owner has a link to the trip that still opens.
func HasLiveLink(ctx context.Context, q Q, tripID, owner string, now time.Time) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM share_links WHERE trip_id = $1 AND owner_user_id = $2
		AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > $3))`, tripID, owner, now).Scan(&ok)
	return ok, err
}

// ExpireLinks sets the expiry of a trip's live links once it ends.
func ExpireLinks(ctx context.Context, q Q, tripID string, at time.Time) error {
	_, err := q.Exec(ctx, `UPDATE share_links SET expires_at = $2 WHERE trip_id = $1 AND expires_at IS NULL`, tripID, at)
	return err
}

// AckOverdue are unacknowledged, unescalated open cases past their acknowledgement target.
func AckOverdue(ctx context.Context, q Q, now time.Time, limit int) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT id::text FROM cases WHERE acked_at IS NULL AND escalated_at IS NULL
		AND state <> 'RESOLVED' AND sla_ack_by < $1 ORDER BY sla_ack_by LIMIT $2`, now, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
