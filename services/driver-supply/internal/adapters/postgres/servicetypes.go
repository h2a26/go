package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/h2a26/go/services/driver-supply/internal/app"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

// Service types (ADR-0020): the vehicle model catalog, driver quality and
// driver_service_types.

const selectModel = `SELECT id, make, model, body, segment, seat_options, has_picture FROM vehicle_models`

func scanModel(r pgx.Row) (domain.VehicleModel, error) {
	var m domain.VehicleModel
	var seats []int16
	err := r.Scan(&m.ID, &m.Make, &m.Model, &m.Body, &m.Segment, &seats, &m.HasPicture)
	for _, s := range seats {
		m.SeatOptions = append(m.SeatOptions, int(s))
	}
	return m, err
}

// VehicleModel implements app.Tx: an active catalog model.
func (x txn) VehicleModel(ctx context.Context, id string) (domain.VehicleModel, bool, error) {
	m, err := scanModel(x.tx.QueryRow(ctx, selectModel+` WHERE id = $1 AND state = 'ACTIVE'`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.VehicleModel{}, false, nil
	}
	return m, err == nil, err
}

// SearchVehicleModels implements app.Store: active models where every word of q starts a
// word of the make or model ("toyota v" finds Veloz and Vios, not Innova), by make and model.
func (s Store) SearchVehicleModels(ctx context.Context, q string, limit int) ([]domain.VehicleModel, error) {
	rows, err := s.Pool.Query(ctx, selectModel+` WHERE state = 'ACTIVE' AND NOT EXISTS (
			SELECT 1 FROM regexp_split_to_table(lower(trim($1)), '\s+') AS w WHERE w <> '' AND NOT EXISTS (
				SELECT 1 FROM regexp_split_to_table(lower(make || ' ' || model), '[\s-]+') AS mw WHERE starts_with(mw, w)))
		ORDER BY make, model LIMIT $2`, q, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.VehicleModel, error) { return scanModel(r) })
}

// Quality implements app.Tx; zero for a driver with no trips yet.
func (x txn) Quality(ctx context.Context, driverID string) (domain.Quality, error) {
	var q domain.Quality
	var avg, rate float32
	err := x.tx.QueryRow(ctx, `SELECT rating_avg, rated_trips, cancel_rate FROM driver_quality WHERE driver_id = $1`, driverID).
		Scan(&avg, &q.RatedTrips, &rate)
	if errors.Is(err, pgx.ErrNoRows) {
		return q, nil
	}
	q.RatingAvg, q.CancelRate = float64(avg), float64(rate)
	return q, err
}

// ServiceTypes implements app.Tx.
func (x txn) ServiceTypes(ctx context.Context, driverID string) ([]domain.Held, error) {
	rows, err := x.tx.Query(ctx, `SELECT tier, held, switched_off, failing, rules_version FROM driver_service_types
		WHERE driver_id = $1`, driverID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Held, error) {
		var h domain.Held
		var failing []byte
		if err := r.Scan(&h.Tier, &h.Held, &h.SwitchedOff, &failing, &h.RulesVersion); err != nil {
			return h, err
		}
		return h, json.Unmarshal(failing, &h.Failing)
	})
}

// PutServiceTypes implements app.Tx: upserts the rows, moving since only when held
// changes, and reports whether any held value changed.
func (x txn) PutServiceTypes(ctx context.Context, driverID string, rows []domain.Held, now time.Time) (bool, error) {
	changed := false
	for _, h := range rows {
		failing := h.Failing
		if failing == nil {
			failing = []domain.Failure{}
		}
		b, err := json.Marshal(failing)
		if err != nil {
			return false, err
		}
		var flipped bool
		err = x.tx.QueryRow(ctx, `INSERT INTO driver_service_types AS t (driver_id, tier, held, switched_off, failing, rules_version,
				since, evaluated_at)
			VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7, $7)
			ON CONFLICT (driver_id, tier) DO UPDATE SET held = excluded.held, switched_off = excluded.switched_off,
				failing = excluded.failing, rules_version = excluded.rules_version, evaluated_at = excluded.evaluated_at,
				since = CASE WHEN t.held = excluded.held THEN t.since ELSE excluded.since END
			RETURNING since = $7`, driverID, h.Tier, h.Held, h.SwitchedOff, string(b), h.RulesVersion, now).Scan(&flipped)
		if err != nil {
			return false, err
		}
		changed = changed || flipped
	}
	return changed, nil
}

// SetSwitchedOff implements app.Tx.
func (x txn) SetSwitchedOff(ctx context.Context, driverID, tier string, off bool) (bool, error) {
	tag, err := x.tx.Exec(ctx, `UPDATE driver_service_types SET switched_off = $3 WHERE driver_id = $1 AND tier = $2`,
		driverID, tier, off)
	return tag.RowsAffected() == 1, err
}

// SetSessionTierMask implements app.Tx.
func (x txn) SetSessionTierMask(ctx context.Context, sessionID string, mask uint32) error {
	_, err := x.tx.Exec(ctx, `UPDATE online_sessions SET tier_mask = $2 WHERE id = $1`, sessionID, int32(mask))
	return err
}

// ActiveDriversAfter implements app.Store: ACTIVE driver IDs after `after`, in ID order.
func (s Store) ActiveDriversAfter(ctx context.Context, after string, limit int) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id::text FROM drivers WHERE status = 'ACTIVE' AND id::text > $1 ORDER BY id::text LIMIT $2`,
		after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// StartRun implements app.Store: false when the run for due already started.
func (s Store) StartRun(ctx context.Context, due, now time.Time) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `INSERT INTO service_type_runs (due_at, started_at) VALUES ($1, $2) ON CONFLICT DO NOTHING`, due, now)
	return tag.RowsAffected() == 1, err
}

// FinishRun implements app.Store.
func (s Store) FinishRun(ctx context.Context, due, now time.Time, drivers, changed int) error {
	_, err := s.Pool.Exec(ctx, `UPDATE service_type_runs SET finished_at = $2, drivers = $3, changed = $4 WHERE due_at = $1`,
		due, now, drivers, changed)
	return err
}

// SetQuality implements app.Store (tests and, later, the ratings consumer).
func (s Store) SetQuality(ctx context.Context, driverID string, q domain.Quality, now time.Time) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO driver_quality (driver_id, rating_avg, rated_trips, cancel_rate, updated_at)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT (driver_id) DO UPDATE SET rating_avg = excluded.rating_avg,
		rated_trips = excluded.rated_trips, cancel_rate = excluded.cancel_rate, updated_at = excluded.updated_at`,
		driverID, q.RatingAvg, q.RatedTrips, q.CancelRate, now)
	return err
}

var _ app.Store = Store{}
