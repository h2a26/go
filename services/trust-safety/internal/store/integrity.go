package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// AddTripSignal records that a trip counts against its driver (SAF-BR-07); false when it
// was recorded already.
func AddTripSignal(ctx context.Context, tx pgx.Tx, tripID, kind, driverID string, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `INSERT INTO trip_signals (trip_id, kind, driver_id, at) VALUES ($1, $2, $3, $4)
		ON CONFLICT DO NOTHING`, tripID, kind, driverID, at)
	return tag.RowsAffected() == 1, err
}

// FlaggedTrips counts the driver's distinct trips with a signal since from.
func FlaggedTrips(ctx context.Context, tx pgx.Tx, driverID string, from time.Time) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT count(DISTINCT trip_id) FROM trip_signals WHERE driver_id = $1 AND at >= $2`,
		driverID, from).Scan(&n)
	return n, err
}

// AddPairCancel records a rider's cancel after assignment (threat model TM-10); false when
// it was recorded already.
func AddPairCancel(ctx context.Context, tx pgx.Tx, tripID, riderID, driverID string, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `INSERT INTO pair_cancels (trip_id, rider_id, driver_id, at) VALUES ($1, $2, $3, $4)
		ON CONFLICT DO NOTHING`, tripID, riderID, driverID, at)
	return tag.RowsAffected() == 1, err
}

// PairCancels counts the rider's cancels with the driver since from.
func PairCancels(ctx context.Context, tx pgx.Tx, riderID, driverID string, from time.Time) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM pair_cancels WHERE rider_id = $1 AND driver_id = $2 AND at >= $3`,
		riderID, driverID, from).Scan(&n)
	return n, err
}

// PurgeSignals deletes trip signals and cancels older than before.
func PurgeSignals(ctx context.Context, q Q, before time.Time) (int64, error) {
	a, err := q.Exec(ctx, `DELETE FROM trip_signals WHERE at < $1`, before)
	if err != nil {
		return 0, err
	}
	b, err := q.Exec(ctx, `DELETE FROM pair_cancels WHERE at < $1`, before)
	return a.RowsAffected() + b.RowsAffected(), err
}
