// Package postgres implements dispatch's store on PostgreSQL with hand-written SQL
// (conventions §2). The partial unique indexes on offers are the database's guard against
// two open offers to one driver or for one job, whatever the actors believe.
package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/dispatch/internal/app"
	"github.com/h2a26/go/services/dispatch/internal/domain"
)

// Retention of closed jobs, offers and decisions (TSD §4: the lake keeps them).
const Retention = 30 * 24 * time.Hour

// Store is the app.Store on a pool.
type Store struct{ Pool *pgxpool.Pool }

var _ app.Store = Store{}

// Tx implements app.Store.
func (s Store) Tx(ctx context.Context, fn func(app.Tx) error) error {
	return pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error { return fn(txn{tx}) })
}

// Job implements app.Store.
func (s Store) Job(ctx context.Context, id string) (domain.Job, bool, error) {
	return scanJob(s.Pool.QueryRow(ctx, selectJob+" WHERE job_id = $1", id))
}

// OpenOffer implements app.Store.
func (s Store) OpenOffer(ctx context.Context, jobID string) (*domain.Offer, error) {
	return scanOffer(s.Pool.QueryRow(ctx, selectOffer+" WHERE job_id = $1 AND state IN ('OFFERED','ACCEPTING')", jobID))
}

// OpenJobs implements app.Store.
func (s Store) OpenJobs(ctx context.Context, region int32) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT job_id::text FROM jobs WHERE region_id = $1 AND state = 'SEARCHING'
		UNION SELECT job_id::text FROM offers WHERE region_id = $1 AND state IN ('OFFERED','ACCEPTING')`, region)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// OfferedDrivers implements app.Store.
func (s Store) OfferedDrivers(ctx context.Context, jobID string, round int32) ([]string, error) {
	rows, err := s.Pool.Query(ctx, "SELECT DISTINCT driver_id::text FROM offers WHERE job_id = $1 AND search_round = $2", jobID, round)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ActiveOffer implements app.Store.
func (s Store) ActiveOffer(ctx context.Context, driverID string) (*domain.Offer, error) {
	return scanOffer(s.Pool.QueryRow(ctx, selectOffer+" WHERE driver_id = $1 AND state IN ('OFFERED','ACCEPTING')", driverID))
}

// Explain implements app.Store.
func (s Store) Explain(ctx context.Context, jobID string) (domain.Job, []domain.Offer, []*dispatchv1.DecisionLogged, error) {
	j, ok, err := s.Job(ctx, jobID)
	if err != nil {
		return j, nil, nil, err
	}
	if !ok {
		return j, nil, nil, apperr.New(apperr.NotFound, domain.ReasonJobNotFound, "job not found")
	}
	rows, err := s.Pool.Query(ctx, selectOffer+" WHERE job_id = $1 ORDER BY created_at", jobID)
	if err != nil {
		return j, nil, nil, err
	}
	offers, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Offer, error) {
		o, err := scanOffer(r)
		if err != nil {
			return domain.Offer{}, err
		}
		return *o, nil
	})
	if err != nil {
		return j, nil, nil, err
	}
	rows, err = s.Pool.Query(ctx, "SELECT payload FROM decisions WHERE job_id = $1 ORDER BY search_round, search", jobID)
	if err != nil {
		return j, nil, nil, err
	}
	ds, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*dispatchv1.DecisionLogged, error) {
		var b []byte
		if err := r.Scan(&b); err != nil {
			return nil, err
		}
		d := &dispatchv1.DecisionLogged{}
		return d, proto.Unmarshal(b, d)
	})
	return j, offers, ds, err
}

// RecordDecision implements app.Store.
func (s Store) RecordDecision(ctx context.Context, d *dispatchv1.DecisionLogged) error {
	b, err := proto.Marshal(d)
	if err != nil {
		return err
	}
	_, err = s.Pool.Exec(ctx, `INSERT INTO decisions (job_id, search_round, search, payload) VALUES ($1, $2, $3, $4)
		ON CONFLICT (job_id, search_round, search) DO UPDATE SET payload = excluded.payload`,
		d.GetJobId(), d.GetSearchRound(), d.GetSearch(), b)
	return err
}

// Purge deletes closed jobs, offers and decisions older than Retention (TSD §4).
func (s Store) Purge(ctx context.Context) error {
	cut := time.Now().Add(-Retention)
	for _, q := range []string{
		"DELETE FROM offers WHERE closed_at < $1",
		"DELETE FROM jobs WHERE state <> 'SEARCHING' AND updated_at < $1",
		"DELETE FROM decisions WHERE created_at < $1",
		"DELETE FROM processed_events WHERE processed_at < $1",
		"DELETE FROM outbox WHERE published_at < $1",
	} {
		if _, err := s.Pool.Exec(ctx, q, cut); err != nil {
			return err
		}
	}
	return nil
}

const selectJob = `SELECT job_id::text, job_type, region_id, search_round, state, priority, tier, city,
	pickup_lat_e7, pickup_lng_e7, dropoff_lat_e7, dropoff_lng_e7, payment_is_cash, rider_id::text,
	excluded_driver_ids::text[], requested_at, deadline_at, est_earnings_sen, trip_distance_m, trip_duration_s,
	surge_x10, created_at, pickup_area_name, dropoff_area_name FROM jobs`

func scanJob(row pgx.Row) (domain.Job, bool, error) {
	var j domain.Job
	err := row.Scan(&j.ID, &j.Type, &j.RegionID, &j.Round, &j.State, &j.Priority, &j.Tier, &j.City,
		&j.Pickup.LatE7, &j.Pickup.LngE7, &j.Dropoff.LatE7, &j.Dropoff.LngE7, &j.PaymentIsCash, &j.RiderID,
		&j.Excluded, &j.RequestedAt, &j.DeadlineAt, &j.EstEarningsSen, &j.DistanceM, &j.DurationS,
		&j.SurgeX10, &j.CreatedAt, &j.PickupAreaName, &j.DropoffAreaName)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Job{}, false, nil
	}
	if err != nil {
		return domain.Job{}, false, err
	}
	j.RequestedAt, j.DeadlineAt, j.CreatedAt = j.RequestedAt.UTC(), j.DeadlineAt.UTC(), j.CreatedAt.UTC()
	return j, true, nil
}

const selectOffer = `SELECT offer_id::text, job_id::text, search_round, region_id, driver_id::text, state, attempt,
	created_at, delivered_at, hard_cap_at, expires_at, accepting_at, closed_at, coalesce(reason, ''),
	pickup_eta_s, score, params_version, lock_ver, payload FROM offers`

func scanOffer(row pgx.Row) (*domain.Offer, error) {
	var o domain.Offer
	var delivered, accepting, closed *time.Time
	err := row.Scan(&o.ID, &o.JobID, &o.Round, &o.RegionID, &o.DriverID, &o.State, &o.Attempt,
		&o.CreatedAt, &delivered, &o.HardCapAt, &o.ExpiresAt, &accepting, &closed, &o.Reason,
		&o.PickupETAS, &o.Score, &o.ParamsVersion, &o.LockVer, &o.Payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	o.CreatedAt, o.HardCapAt, o.ExpiresAt = o.CreatedAt.UTC(), o.HardCapAt.UTC(), o.ExpiresAt.UTC()
	o.DeliveredAt, o.AcceptingAt, o.ClosedAt = val(delivered), val(accepting), val(closed)
	return &o, nil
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

type txn struct{ tx pgx.Tx }

func (x txn) LockJob(ctx context.Context, id string) (domain.Job, bool, error) {
	return scanJob(x.tx.QueryRow(ctx, selectJob+" WHERE job_id = $1 FOR UPDATE", id))
}

func excluded(ids []string) []string {
	if ids == nil {
		return []string{}
	}
	return ids
}

func (x txn) InsertJob(ctx context.Context, j domain.Job) error {
	_, err := x.tx.Exec(ctx, `INSERT INTO jobs (job_id, job_type, region_id, search_round, state, priority, tier, city,
		pickup_lat_e7, pickup_lng_e7, dropoff_lat_e7, dropoff_lng_e7, payment_is_cash, rider_id, excluded_driver_ids,
		requested_at, deadline_at, est_earnings_sen, trip_distance_m, trip_duration_s, surge_x10, created_at, updated_at,
		pickup_area_name, dropoff_area_name)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15::uuid[],$16,$17,$18,$19,$20,$21,$22,$22,$23,$24)`,
		j.ID, j.Type, j.RegionID, j.Round, j.State, j.Priority, j.Tier, j.City,
		j.Pickup.LatE7, j.Pickup.LngE7, j.Dropoff.LatE7, j.Dropoff.LngE7, j.PaymentIsCash, j.RiderID, excluded(j.Excluded),
		j.RequestedAt, j.DeadlineAt, j.EstEarningsSen, j.DistanceM, j.DurationS, max(j.SurgeX10, 10), j.CreatedAt,
		j.PickupAreaName, j.DropoffAreaName)
	return err
}

func (x txn) UpdateJob(ctx context.Context, j domain.Job) error {
	tag, err := x.tx.Exec(ctx, `UPDATE jobs SET job_type = $2, region_id = $3, search_round = $4, state = $5, priority = $6,
		tier = $7, city = $8, pickup_lat_e7 = $9, pickup_lng_e7 = $10, dropoff_lat_e7 = $11, dropoff_lng_e7 = $12,
		payment_is_cash = $13, rider_id = $14, excluded_driver_ids = $15::uuid[], requested_at = $16, deadline_at = $17,
		est_earnings_sen = $18, trip_distance_m = $19, trip_duration_s = $20, surge_x10 = $21,
		pickup_area_name = $22, dropoff_area_name = $23, updated_at = now()
		WHERE job_id = $1`,
		j.ID, j.Type, j.RegionID, j.Round, j.State, j.Priority, j.Tier, j.City,
		j.Pickup.LatE7, j.Pickup.LngE7, j.Dropoff.LatE7, j.Dropoff.LngE7, j.PaymentIsCash, j.RiderID, excluded(j.Excluded),
		j.RequestedAt, j.DeadlineAt, j.EstEarningsSen, j.DistanceM, j.DurationS, max(j.SurgeX10, 10),
		j.PickupAreaName, j.DropoffAreaName)
	if err == nil && tag.RowsAffected() != 1 {
		err = errors.New("job vanished under its row lock")
	}
	return err
}

func (x txn) LockOffer(ctx context.Context, id string) (*domain.Offer, error) {
	return scanOffer(x.tx.QueryRow(ctx, selectOffer+" WHERE offer_id = $1 FOR UPDATE", id))
}

func (x txn) LockOpenOffer(ctx context.Context, jobID string) (*domain.Offer, error) {
	return scanOffer(x.tx.QueryRow(ctx, selectOffer+" WHERE job_id = $1 AND state IN ('OFFERED','ACCEPTING') FOR UPDATE", jobID))
}

func (x txn) LockDriverOffer(ctx context.Context, driverID string) (*domain.Offer, error) {
	return scanOffer(x.tx.QueryRow(ctx, selectOffer+" WHERE driver_id = $1 AND state IN ('OFFERED','ACCEPTING') FOR UPDATE", driverID))
}

func (x txn) InsertOffer(ctx context.Context, o domain.Offer) error {
	_, err := x.tx.Exec(ctx, `INSERT INTO offers (offer_id, job_id, search_round, region_id, driver_id, state, attempt,
		created_at, delivered_at, hard_cap_at, expires_at, pickup_eta_s, score, params_version, lock_ver, payload)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`,
		o.ID, o.JobID, o.Round, o.RegionID, o.DriverID, o.State, o.Attempt,
		o.CreatedAt, null(o.DeliveredAt), o.HardCapAt, o.ExpiresAt, o.PickupETAS, o.Score, o.ParamsVersion, o.LockVer, o.Payload)
	switch {
	case pgdb.UniqueViolation(err, "one_open_offer_per_driver"):
		return apperr.New(apperr.AlreadyExists, app.ReasonDriverHasOffer, "driver already has an open offer")
	case pgdb.UniqueViolation(err, "one_open_offer_per_job"):
		return apperr.New(apperr.AlreadyExists, app.ReasonJobHasOffer, "job already has an open offer")
	}
	return err
}

func (x txn) UpdateOffer(ctx context.Context, o domain.Offer) error {
	tag, err := x.tx.Exec(ctx, `UPDATE offers SET state = $2, delivered_at = $3, expires_at = $4, accepting_at = $5,
		closed_at = $6, reason = $7 WHERE offer_id = $1`,
		o.ID, o.State, null(o.DeliveredAt), o.ExpiresAt, null(o.AcceptingAt), null(o.ClosedAt), null(o.Reason))
	if err == nil && tag.RowsAffected() != 1 {
		err = errors.New("offer vanished under its row lock")
	}
	return err
}

func (x txn) Publish(ctx context.Context, events ...app.Event) error {
	msgs := make([]outbox.Message, len(events))
	for i, e := range events {
		msgs[i] = outbox.Message{Topic: e.Topic, Key: e.Key, Partition: e.Partition, Payload: e.Payload}
	}
	return outbox.Write(ctx, x.tx, msgs...)
}
