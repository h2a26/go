// Package postgres implements the trip ports on PostgreSQL with hand-written SQL
// (conventions §2). Uniqueness rules are enforced by the database, not by reads first:
// a claim is an INSERT … ON CONFLICT DO NOTHING whose row count says who won.
package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/idem"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/trip/internal/app"
	"github.com/h2a26/go/services/trip/internal/domain"
)

// Store is the app.Store on a pool.
type Store struct{ Pool *pgxpool.Pool }

var _ app.Store = Store{}

// Tx implements app.Store.
func (s Store) Tx(ctx context.Context, fn func(app.Tx) error) error {
	return pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error { return fn(txn{tx}) })
}

// Trip implements app.Store.
func (s Store) Trip(ctx context.Context, id string) (*domain.Trip, error) {
	return scanTrip(s.Pool.QueryRow(ctx, selectTrip+" WHERE t.id = $1", id))
}

// ActiveAssignment implements app.Store.
func (s Store) ActiveAssignment(ctx context.Context, driverID string) (string, error) {
	var id string
	err := s.Pool.QueryRow(ctx, "SELECT trip_id::text FROM driver_active_assignment WHERE driver_id = $1", driverID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// ActiveRiderTrip implements app.Store.
func (s Store) ActiveRiderTrip(ctx context.Context, riderID string) (string, error) {
	var id string
	err := s.Pool.QueryRow(ctx, "SELECT trip_id::text FROM rider_active_trip WHERE rider_id = $1", riderID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// Response implements app.Store.
func (s Store) Response(ctx context.Context, scope, key string, hash []byte) ([]byte, bool, error) {
	return idem.Done(ctx, s.Pool, scope, key, hash)
}

// PendingFares implements app.Store.
func (s Store) PendingFares(ctx context.Context, before time.Time, limit int) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id::text FROM trips WHERE state = 'COMPLETED_PENDING_FARE' AND completed_at < $1
		AND NOT 'FARE_UNPRICED' = ANY(review_flags) ORDER BY completed_at LIMIT $2`, before, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// LostSearches implements app.Store.
func (s Store) LostSearches(ctx context.Context, before time.Time, limit int) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id::text FROM trips WHERE state = 'SEARCHING' AND updated_at < $1
		ORDER BY updated_at LIMIT $2`, before, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// RiderTrips implements app.Store.
func (s Store) RiderTrips(ctx context.Context, riderID, before string, limit int) ([]domain.PastTrip, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id::text, state, pickup_place, dropoff_place, coalesce(final_fare_minor, 0),
		coalesce(cancel_fee_minor, 0), created_at, coalesce(completed_at, updated_at)
		FROM trips WHERE rider_id = $1 AND ($2 = '' OR id < nullif($2, '')::uuid)
		AND (state IN ('COMPLETED', 'COMPLETED_PENDING_FARE')
		  OR (driver_id IS NOT NULL AND state IN ('CANCELLED_BY_RIDER', 'CANCELLED_BY_OPS', 'NO_SHOW')))
		ORDER BY id DESC LIMIT $3`, riderID, before, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.PastTrip, error) {
		var t domain.PastTrip
		var state string
		var from, to *domain.Place
		err := row.Scan(&t.ID, &state, &from, &to, &t.FinalFareSen, &t.CancelFeeSen, &t.CreatedAt, &t.EndedAt)
		t.State = domain.State(state)
		if from != nil {
			t.PickupPlace = *from
		}
		if to != nil {
			t.DropoffPlace = *to
		}
		return t, err
	})
}

// EnsurePartitions creates the trips partitions for this month and the next three.
func (s Store) EnsurePartitions(ctx context.Context) error {
	_, err := s.Pool.Exec(ctx, "SELECT trip_ensure_partitions(3)")
	return err
}

const selectTrip = `SELECT t.id::text, t.code, t.rider_id::text, coalesce(t.driver_id::text, ''), coalesce(t.vehicle_id::text, ''),
	t.state, t.version, t.search_round, t.city, t.tier, t.region_id,
	t.pickup_lat_e7, t.pickup_lng_e7, coalesce(t.pickup_point_id::text, ''), t.dropoff_lat_e7, t.dropoff_lng_e7,
	t.quote_snapshot, t.upfront_fare_minor, coalesce(q.quote_id, ''), t.payment_method, t.review_flags,
	a.assigned_at, t.waiting_started_at, t.started_at, t.completed_at, coalesce(t.final_seq, 0), coalesce(t.final_fare_minor, 0), t.final_fare,
	coalesce(t.cancel_actor, ''), coalesce(t.cancel_reason, ''), coalesce(t.cancel_fee_minor, 0), t.created_at, t.updated_at,
	t.est_driver_net_minor, t.route_distance_m, t.route_duration_s, t.surge_x10, coalesce(t.params_version, ''),
	t.fare_actuals, coalesce(t.fare_waiting_s, 0), coalesce(t.fare_source, ''), coalesce(t.pickup_eta_s, 0), t.pickup_place, t.dropoff_place, coalesce(t.note, '')
	FROM trips t
	LEFT JOIN trip_quotes q ON q.trip_id = t.id
	LEFT JOIN driver_active_assignment a ON a.trip_id = t.id`

func scanTrip(row pgx.Row) (*domain.Trip, error) {
	var t domain.Trip
	var assigned, waiting, started, completed *time.Time
	var state string
	var from, to *domain.Place
	err := row.Scan(&t.ID, &t.Code, &t.RiderID, &t.DriverID, &t.VehicleID,
		&state, &t.Version, &t.SearchRound, &t.Quote.City, &t.Quote.Tier, &t.Quote.RegionID,
		&t.Quote.Pickup.LatE7, &t.Quote.Pickup.LngE7, &t.Quote.PickupPointID, &t.Quote.Dropoff.LatE7, &t.Quote.Dropoff.LngE7,
		&t.Quote.Snapshot, &t.Quote.FareSen, &t.Quote.ID, &t.PaymentMethod, &t.ReviewFlags,
		&assigned, &waiting, &started, &completed, &t.FinalSeq, &t.FinalFareSen, &t.FinalFare,
		&t.CancelActor, &t.CancelReason, &t.CancelFeeSen, &t.CreatedAt, &t.UpdatedAt,
		&t.Quote.EstDriverNetSen, &t.Quote.DistanceM, &t.Quote.DurationS, &t.Quote.SurgeX10, &t.ParamsVersion,
		&t.FareActuals, &t.FareWaitingS, &t.FareSource, &t.PickupETAS, &from, &to, &t.Note)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(apperr.NotFound, domain.ReasonTripNotFound, "trip not found")
	}
	if err != nil {
		return nil, err
	}
	t.State, t.Quote.RiderID = domain.State(state), t.RiderID
	// A snapshot that cannot be read has no zones and no version: then the general rules apply, and
	// the fare goes to ops (FARE_UNPRICED).
	if q, err := app.QuoteIn(t.Quote.Snapshot); err == nil {
		t.Quote.PickupZones, t.Quote.PriceVersion = q.GetPickupZoneIds(), q.GetParamsVersion()
	}
	if from != nil {
		t.PickupPlace = *from
	}
	if to != nil {
		t.DropoffPlace = *to
	}
	t.AssignedAt, t.WaitingStartedAt, t.StartedAt, t.CompletedAt = val(assigned), val(waiting), val(started), val(completed)
	return &t, nil
}

func val(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.UTC()
}

// null maps the zero value to SQL NULL.
func null[T comparable](v T) any {
	var zero T
	if v == zero {
		return nil
	}
	return v
}

// finalFare is final_fare_minor: NULL until the fare is settled.
func finalFare(t *domain.Trip) any {
	if t.FinalFare == nil {
		return nil
	}
	return t.FinalFareSen
}

// fareWaiting is fare_waiting_s: NULL until the fare's inputs are recorded.
func fareWaiting(t *domain.Trip) any {
	if t.FareSource == "" {
		return nil
	}
	return t.FareWaitingS
}

type txn struct{ tx pgx.Tx }

func (x txn) LockTrip(ctx context.Context, id string) (*domain.Trip, error) {
	return scanTrip(x.tx.QueryRow(ctx, selectTrip+" WHERE t.id = $1 FOR UPDATE OF t", id))
}

func (x txn) InsertTrip(ctx context.Context, t *domain.Trip) error {
	q := t.Quote
	_, err := x.tx.Exec(ctx, `INSERT INTO trips (id, code, rider_id, state, version, search_round, city, tier, region_id,
		pickup_lat_e7, pickup_lng_e7, pickup_point_id, dropoff_lat_e7, dropoff_lng_e7, quote_snapshot, upfront_fare_minor,
		payment_method, created_at, updated_at, est_driver_net_minor, route_distance_m, route_duration_s, surge_x10,
		pickup_place, dropoff_place, note, params_version)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27)`,
		t.ID, t.Code, t.RiderID, string(t.State), t.Version, t.SearchRound, q.City, q.Tier, q.RegionID,
		q.Pickup.LatE7, q.Pickup.LngE7, null(q.PickupPointID), q.Dropoff.LatE7, q.Dropoff.LngE7, q.Snapshot, q.FareSen,
		t.PaymentMethod, t.CreatedAt, t.UpdatedAt, q.EstDriverNetSen, q.DistanceM, q.DurationS, max(q.SurgeX10, 10),
		null(t.PickupPlace), null(t.DropoffPlace), null(t.Note), null(t.ParamsVersion))
	return err
}

func (x txn) UpdateTrip(ctx context.Context, t *domain.Trip) error {
	tag, err := x.tx.Exec(ctx, `UPDATE trips SET driver_id = $3, vehicle_id = $4, state = $5, version = $6, search_round = $7,
		review_flags = coalesce($8::text[], '{}'), waiting_started_at = $9, started_at = $10, completed_at = $11, final_seq = $12,
		cancel_actor = $13, cancel_reason = $14, cancel_fee_minor = $15, updated_at = $16,
		final_fare_minor = $17, final_fare = $18, params_version = $19,
		fare_actuals = $20, fare_waiting_s = $21, fare_source = $22, pickup_eta_s = $23
		WHERE id = $1 AND version = $2`,
		t.ID, t.Version-1, null(t.DriverID), null(t.VehicleID), string(t.State), t.Version, t.SearchRound,
		t.ReviewFlags, null(t.WaitingStartedAt), null(t.StartedAt), null(t.CompletedAt), null(t.FinalSeq),
		null(t.CancelActor), null(t.CancelReason), null(t.CancelFeeSen), t.UpdatedAt,
		finalFare(t), t.FinalFare, null(t.ParamsVersion), t.FareActuals, fareWaiting(t), null(t.FareSource), null(t.PickupETAS))
	if err == nil && tag.RowsAffected() != 1 {
		err = errors.New("trip changed under its row lock") // a bug, never a race
	}
	return err
}

func (x txn) claim(ctx context.Context, sql string, args ...any) (bool, error) {
	tag, err := x.tx.Exec(ctx, sql, args...)
	return err == nil && tag.RowsAffected() == 1, err
}

func (x txn) ClaimCode(ctx context.Context, code, tripID string) (bool, error) {
	return x.claim(ctx, "INSERT INTO trip_codes (code, trip_id) VALUES ($1, $2) ON CONFLICT DO NOTHING", code, tripID)
}

func (x txn) ClaimQuote(ctx context.Context, quoteID, tripID string) error {
	ok, err := x.claim(ctx, "INSERT INTO trip_quotes (quote_id, trip_id) VALUES ($1, $2) ON CONFLICT DO NOTHING", quoteID, tripID)
	if err == nil && !ok {
		err = apperr.New(apperr.FailedPrecondition, domain.ReasonQuoteAlreadyClaimed, "quote already booked")
	}
	return err
}

func (x txn) RiderBlocked(ctx context.Context, riderID string) (bool, error) {
	var blocked bool
	err := x.tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM rider_payment_blocks WHERE rider_id = $1 AND blocking_minor > 0)",
		riderID).Scan(&blocked)
	return blocked, err
}

func (x txn) ClaimRider(ctx context.Context, riderID, tripID string) error {
	ok, err := x.claim(ctx, "INSERT INTO rider_active_trip (rider_id, trip_id) VALUES ($1, $2) ON CONFLICT DO NOTHING", riderID, tripID)
	if err == nil && !ok {
		err = apperr.New(apperr.FailedPrecondition, domain.ReasonActiveTripExists, "rider has an active trip")
	}
	return err
}

func (x txn) RiderCancels(ctx context.Context, riderID, reason string, since time.Time) (int, error) {
	var n int
	err := x.tx.QueryRow(ctx, `SELECT count(*) FROM trips
		WHERE rider_id = $1 AND state = 'CANCELLED_BY_RIDER' AND cancel_reason = $2 AND updated_at >= $3`, riderID, reason, since).Scan(&n)
	return n, err
}

func (x txn) ReleaseRider(ctx context.Context, riderID, tripID string) error {
	_, err := x.tx.Exec(ctx, "DELETE FROM rider_active_trip WHERE rider_id = $1 AND trip_id = $2", riderID, tripID)
	return err
}

// ClaimDriver is the database guard of NFR §3 invariant 1: a concurrent claim for the
// same driver waits for the first transaction and then finds the row.
func (x txn) ClaimDriver(ctx context.Context, driverID, tripID string, at time.Time) error {
	ok, err := x.claim(ctx, `INSERT INTO driver_active_assignment (driver_id, trip_id, assigned_at)
		VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, driverID, tripID, at)
	if err == nil && !ok {
		err = apperr.New(apperr.FailedPrecondition, domain.ReasonDriverAlreadyAssigned, "driver is on another trip")
	}
	return err
}

func (x txn) ReleaseDriver(ctx context.Context, driverID, tripID string) error {
	_, err := x.tx.Exec(ctx, "DELETE FROM driver_active_assignment WHERE driver_id = $1 AND trip_id = $2", driverID, tripID)
	return err
}

func (x txn) Record(ctx context.Context, tripID string, seq int, typ, actor string, at time.Time) error {
	_, err := x.tx.Exec(ctx, "INSERT INTO trip_events (trip_id, seq, type, actor, at) VALUES ($1, $2, $3, $4, $5)",
		tripID, seq, typ, actor, at)
	return err
}

func (x txn) Publish(ctx context.Context, events ...app.Event) error {
	msgs := make([]outbox.Message, len(events))
	for i, e := range events {
		msgs[i] = outbox.Message{Topic: e.Topic, Key: e.Key, Partition: e.Partition, Payload: e.Payload}
	}
	return outbox.Write(ctx, x.tx, msgs...)
}

func (x txn) Request(ctx context.Context, scope, key string, hash []byte) ([]byte, bool, error) {
	return idem.Begin(ctx, x.tx, scope, key, hash)
}

func (x txn) Respond(ctx context.Context, scope, key string, resp []byte) error {
	return idem.Finish(ctx, x.tx, scope, key, resp)
}

func (x txn) SetRiderBlock(ctx context.Context, riderID string, blockingSen int64) error {
	if blockingSen <= 0 {
		_, err := x.tx.Exec(ctx, "DELETE FROM rider_payment_blocks WHERE rider_id = $1", riderID)
		return err
	}
	_, err := x.tx.Exec(ctx, `INSERT INTO rider_payment_blocks (rider_id, blocking_minor) VALUES ($1, $2)
		ON CONFLICT (rider_id) DO UPDATE SET blocking_minor = excluded.blocking_minor`, riderID, blockingSen)
	return err
}

// FareChannel is the NOTIFY channel that tells CompleteTrip calls a fare is settled.
const FareChannel = "trip_fare"

func (x txn) NotifyFare(ctx context.Context, tripID string) error {
	_, err := x.tx.Exec(ctx, "SELECT pg_notify($1, $2)", FareChannel, tripID)
	return err
}
