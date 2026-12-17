package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Ride check (TSD §5.3, slice T3 in §13.6).

// RideTrip is a trip under ride check.
type RideTrip struct {
	DriverID, TripID, RiderID, Polyline string
	Started                             time.Time
}

// PutRideTrip records a started trip; a repeat changes nothing.
func PutRideTrip(ctx context.Context, tx pgx.Tx, t RideTrip) (bool, error) {
	tag, err := tx.Exec(ctx, `INSERT INTO ride_trips (driver_id, trip_id, rider_id, polyline, started_at)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT (driver_id) DO UPDATE SET trip_id = excluded.trip_id,
		rider_id = excluded.rider_id, polyline = excluded.polyline, started_at = excluded.started_at
		WHERE ride_trips.trip_id <> excluded.trip_id`, t.DriverID, t.TripID, t.RiderID, t.Polyline, t.Started)
	return tag.RowsAffected() == 1, err
}

// EndRideTrip removes a trip and returns its driver; "" when it was not under ride check.
func EndRideTrip(ctx context.Context, tx pgx.Tx, tripID string) (string, error) {
	var driver string
	err := tx.QueryRow(ctx, `DELETE FROM ride_trips WHERE trip_id = $1 RETURNING driver_id::text`, tripID).Scan(&driver)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return driver, err
}

// RideTrips are all trips under ride check (at most the drivers on a trip).
func RideTrips(ctx context.Context, q Q) ([]RideTrip, error) {
	rows, err := q.Query(ctx, `SELECT driver_id::text, trip_id::text, rider_id::text, polyline, started_at FROM ride_trips`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[RideTrip])
}

// Check is a ride check.
type Check struct {
	ID, TripID, Kind, RiderID, DriverID string
	RiderAnswer, DriverAnswer, CaseID   string
	Detected, AnswerBy                  time.Time
	Closed                              *time.Time
}

const checkCols = `id::text, trip_id::text, kind, rider_id::text, driver_id::text, coalesce(rider_answer, ''),
	coalesce(driver_answer, ''), coalesce(escalated_case_id::text, ''), detected_at, answer_by, closed_at`

func scanCheck(r pgx.Row) (Check, error) {
	var c Check
	err := r.Scan(&c.ID, &c.TripID, &c.Kind, &c.RiderID, &c.DriverID, &c.RiderAnswer, &c.DriverAnswer, &c.CaseID,
		&c.Detected, &c.AnswerBy, &c.Closed)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// RecentCheck says whether the trip had a check of the kind since the time.
func RecentCheck(ctx context.Context, q Q, tripID, kind string, since time.Time) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ride_checks WHERE trip_id = $1 AND kind = $2 AND detected_at > $3)`,
		tripID, kind, since).Scan(&ok)
	return ok, err
}

// InsertCheck records a check.
func InsertCheck(ctx context.Context, tx pgx.Tx, c Check) error {
	_, err := tx.Exec(ctx, `INSERT INTO ride_checks (id, trip_id, kind, rider_id, driver_id, detected_at, answer_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, c.ID, c.TripID, c.Kind, c.RiderID, c.DriverID, c.Detected, c.AnswerBy)
	return err
}

// GetCheck reads a check; lock takes its row.
func GetCheck(ctx context.Context, q Q, id string, lock bool) (Check, error) {
	sql := `SELECT ` + checkCols + ` FROM ride_checks WHERE id = $1`
	if lock {
		sql += ` FOR UPDATE`
	}
	return scanCheck(q.QueryRow(ctx, sql, id))
}

// SaveCheck writes a locked check's answers, case and closing.
func SaveCheck(ctx context.Context, tx pgx.Tx, c Check) error {
	_, err := tx.Exec(ctx, `UPDATE ride_checks SET rider_answer = $2, driver_answer = $3, escalated_case_id = $4,
		closed_at = $5 WHERE id = $1`, c.ID, null(c.RiderAnswer), null(c.DriverAnswer), null(c.CaseID), c.Closed)
	return err
}

// ChecksDue are open checks past their answer time.
func ChecksDue(ctx context.Context, q Q, now time.Time, limit int) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT id::text FROM ride_checks WHERE closed_at IS NULL AND answer_by < $1
		ORDER BY answer_by LIMIT $2`, now, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
