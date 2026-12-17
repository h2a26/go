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

// PurgeSignals deletes trip signals, cancels, risk attempts and sign-ups older than before.
func PurgeSignals(ctx context.Context, q Q, before time.Time) (int64, error) {
	a, err := q.Exec(ctx, `DELETE FROM trip_signals WHERE at < $1`, before)
	if err != nil {
		return 0, err
	}
	n := a.RowsAffected()
	for _, table := range []string{"pair_cancels", "risk_attempts", "signups"} {
		t, err := q.Exec(ctx, `DELETE FROM `+table+` WHERE at < $1`, before)
		if err != nil {
			return n, err
		}
		n += t.RowsAffected()
	}
	return n, nil
}

// AddAttempt records one CheckRisk call (TSD §13.12).
func AddAttempt(ctx context.Context, tx pgx.Tx, riskContext, keyType, key string, at time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO risk_attempts (context, key_type, key, at) VALUES ($1, $2, $3, $4)`,
		riskContext, keyType, key, at)
	return err
}

// Attempts counts the calls for a key since from.
func Attempts(ctx context.Context, tx pgx.Tx, riskContext, keyType, key string, from time.Time) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM risk_attempts WHERE context = $1 AND key_type = $2 AND key = $3
		AND at >= $4`, riskContext, keyType, key, from).Scan(&n)
	return n, err
}

// AddSignup records a new rider account; false when it was recorded already.
func AddSignup(ctx context.Context, tx pgx.Tx, userID, deviceID, phoneRange string, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `INSERT INTO signups (user_id, device_id, phone_range, at) VALUES ($1, $2, $3, $4)
		ON CONFLICT DO NOTHING`, userID, deviceID, phoneRange, at)
	return tag.RowsAffected() == 1, err
}

// Signups counts the accounts of a device or a number range since from (column is
// "device_id" or "phone_range").
func Signups(ctx context.Context, tx pgx.Tx, column, value string, from time.Time) (int, error) {
	if column != "device_id" && column != "phone_range" {
		panic("signups: unknown column " + column)
	}
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM signups WHERE `+column+` = $1 AND at >= $2`, value, from).Scan(&n)
	return n, err
}
