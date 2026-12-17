package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Reports, blocks and disclosures (TSD §13.8, slice T4).

// Report is a person's safety report on a trip.
type Report struct {
	TripID, ReporterID, Role, Category, CaseID string
	Created                                    time.Time
}

// GetReport reads the person's report on the trip, locked; ErrNotFound when there is none.
func GetReport(ctx context.Context, tx pgx.Tx, tripID, reporterID string) (Report, error) {
	var r Report
	err := tx.QueryRow(ctx, `SELECT trip_id::text, reporter_id::text, role, category, case_id::text, created_at
		FROM reports WHERE trip_id = $1 AND reporter_id = $2 FOR UPDATE`, tripID, reporterID).
		Scan(&r.TripID, &r.ReporterID, &r.Role, &r.Category, &r.CaseID, &r.Created)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// InsertReport records a report; false when the person has one on the trip already (a race).
func InsertReport(ctx context.Context, tx pgx.Tx, r Report) (bool, error) {
	tag, err := tx.Exec(ctx, `INSERT INTO reports (trip_id, reporter_id, role, category, case_id, created_at)
		VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT DO NOTHING`, r.TripID, r.ReporterID, r.Role, r.Category, r.CaseID, r.Created)
	return tag.RowsAffected() == 1, err
}

// SetReportCategory keeps the more serious category on a report.
func SetReportCategory(ctx context.Context, tx pgx.Tx, tripID, reporterID, category string) error {
	_, err := tx.Exec(ctx, `UPDATE reports SET category = $3 WHERE trip_id = $1 AND reporter_id = $2`, tripID, reporterID, category)
	return err
}

// Reprioritize sets a locked case's priority and SLA deadlines.
func Reprioritize(ctx context.Context, tx pgx.Tx, c Case) error {
	_, err := tx.Exec(ctx, `UPDATE cases SET priority = $2, sla_ack_by = $3, sla_resolve_by = $4, version = version + 1
		WHERE id = $1`, c.ID, c.Priority, c.AckBy, c.ResolveBy)
	return err
}

// NotReturned counts the driver's lost-item cases closed NOT_RETURNED since the time.
func NotReturned(ctx context.Context, q Q, driverID string, since time.Time) (int, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT count(*) FROM cases WHERE subject_driver_id = $1 AND kind = 'LOST_ITEM'
		AND resolution_code = 'NOT_RETURNED' AND resolved_at >= $2`, driverID, since).Scan(&n)
	return n, err
}

// AddBlock blocks the pair; false when they were blocked already.
func AddBlock(ctx context.Context, tx pgx.Tx, riderID, driverID, source, caseID string, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `INSERT INTO blocks (rider_id, driver_id, source, case_id, created_at) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT DO NOTHING`, riderID, driverID, source, null(caseID), at)
	return tag.RowsAffected() == 1, err
}

// Blocks are the drivers the rider is blocked with.
func Blocks(ctx context.Context, q Q, riderID string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT driver_id::text FROM blocks WHERE rider_id = $1 ORDER BY driver_id`, riderID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// DataRequest is an entry of the disclosure log (SAF-BR-11).
type DataRequest struct {
	ID, Authority, Reference, Scope, CaseID, Note, ApprovedBy string
	Created                                                   time.Time
	Disclosed                                                 *time.Time
}

const dataRequestCols = `id::text, authority, reference, scope, coalesce(case_id::text, ''), note, approved_by, created_at, disclosed_at`

func scanDataRequest(r pgx.Row) (DataRequest, error) {
	var d DataRequest
	err := r.Scan(&d.ID, &d.Authority, &d.Reference, &d.Scope, &d.CaseID, &d.Note, &d.ApprovedBy, &d.Created, &d.Disclosed)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

// InsertDataRequest logs a request.
func InsertDataRequest(ctx context.Context, tx pgx.Tx, d DataRequest) error {
	_, err := tx.Exec(ctx, `INSERT INTO data_requests (id, authority, reference, scope, case_id, note, approved_by, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, d.ID, d.Authority, d.Reference, d.Scope, null(d.CaseID), d.Note, d.ApprovedBy, d.Created)
	return err
}

// GetDataRequest reads a request, locked.
func GetDataRequest(ctx context.Context, tx pgx.Tx, id string) (DataRequest, error) {
	return scanDataRequest(tx.QueryRow(ctx, `SELECT `+dataRequestCols+` FROM data_requests WHERE id = $1 FOR UPDATE`, id))
}

// SetDisclosed records when the data went out.
func SetDisclosed(ctx context.Context, tx pgx.Tx, id string, at time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE data_requests SET disclosed_at = $2 WHERE id = $1`, id, at)
	return err
}

// DataRequests are the log, newest first.
func DataRequests(ctx context.Context, q Q, limit int) ([]DataRequest, error) {
	rows, err := q.Query(ctx, `SELECT `+dataRequestCols+` FROM data_requests ORDER BY created_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DataRequest
	for rows.Next() {
		d, err := scanDataRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
