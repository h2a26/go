// Package store keeps payments' state on PostgreSQL with hand-written SQL (conventions §2).
// Charges change only by conditional updates on (id, version) (TSD §5.1), so two writers
// can never both move one charge; the events a change causes go to the outbox in the same
// transaction.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/psp"
)

// Q is a pool or a transaction.
type Q interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Store is payments on a pool.
type Store struct{ Pool *pgxpool.Pool }

// InTx runs fn in one transaction.
func (s Store) InTx(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgdb.InTx(ctx, s.Pool, fn)
}

// Charge is one row of charges.
type Charge struct {
	ID, TripID, RiderID, MethodID, Purpose string
	State                                  domain.State
	Requested, Authorised, Captured, Final int64
	// Refunded is what refunds have given back of Captured.
	Refunded                      int64
	Key, PSP, PSPRef, FailureCode string
	AuthExpires                   time.Time
	Attempts, Version             int
	CreatedAt, UpdatedAt          time.Time
	// ParamsVersion is the parameter set version (payments@/v3) behind the charge's own
	// decision: the hold of a TRIP charge, the retry schedule of a TRIP_DIFF or CANCEL_FEE.
	ParamsVersion string
}

const chargeCols = `id::text, coalesce(trip_id::text, ''), rider_id::text, coalesce(method_id::text, ''), purpose, state,
	requested_minor, authorised_minor, captured_minor, coalesce(final_minor, 0), idempotency_key, coalesce(psp, ''),
	coalesce(psp_ref, ''), coalesce(failure_code, ''), auth_expires_at, attempts, version, created_at, updated_at, coalesce(params_version, ''),
	refunded_minor`

func scanCharge(r pgx.Row) (*Charge, error) {
	var c Charge
	var state string
	var exp *time.Time
	err := r.Scan(&c.ID, &c.TripID, &c.RiderID, &c.MethodID, &c.Purpose, &state, &c.Requested, &c.Authorised, &c.Captured,
		&c.Final, &c.Key, &c.PSP, &c.PSPRef, &c.FailureCode, &exp, &c.Attempts, &c.Version, &c.CreatedAt, &c.UpdatedAt,
		&c.ParamsVersion, &c.Refunded)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(apperr.NotFound, domain.ReasonChargeNotFound, "charge not found")
	}
	if err != nil {
		return nil, err
	}
	c.State = domain.State(state)
	if exp != nil {
		c.AuthExpires = exp.UTC()
	}
	return &c, nil
}

func null(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

// Ensure inserts c unless a charge with its key, or its trip and purpose, exists, and
// returns the stored charge.
func Ensure(ctx context.Context, q Q, c Charge, now time.Time) (*Charge, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	if _, err := q.Exec(ctx, `INSERT INTO charges (id, trip_id, rider_id, method_id, purpose, state, requested_minor, final_minor,
		idempotency_key, psp, created_at, updated_at, params_version) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $11, $12)
		ON CONFLICT DO NOTHING`, id, null(c.TripID), c.RiderID, null(c.MethodID), c.Purpose, string(c.State), c.Requested,
		c.Final, c.Key, null(c.PSP), now, null(c.ParamsVersion)); err != nil {
		return nil, err
	}
	return scanCharge(q.QueryRow(ctx, "SELECT "+chargeCols+" FROM charges WHERE idempotency_key = $1", c.Key))
}

// TripCharge returns the trip's charge for a purpose (CHARGE_NOT_FOUND when none).
func TripCharge(ctx context.Context, q Q, tripID, purpose string) (*Charge, error) {
	return scanCharge(q.QueryRow(ctx, "SELECT "+chargeCols+" FROM charges WHERE trip_id = $1 AND purpose = $2", tripID, purpose))
}

// ChargeByID returns one charge.
func ChargeByID(ctx context.Context, q Q, id string) (*Charge, error) {
	return scanCharge(q.QueryRow(ctx, "SELECT "+chargeCols+" FROM charges WHERE id = $1", id))
}

// TripCharges returns every charge of a trip, oldest first.
func TripCharges(ctx context.Context, q Q, tripID string) ([]*Charge, error) {
	rows, err := q.Query(ctx, "SELECT "+chargeCols+" FROM charges WHERE trip_id = $1 ORDER BY created_at, id", tripID)
	if err != nil {
		return nil, err
	}
	return collectCharges(rows)
}

func collectCharges(rows pgx.Rows) ([]*Charge, error) {
	defer rows.Close()
	var out []*Charge
	for rows.Next() {
		c, err := scanCharge(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Attempt is one PSP call recorded against a charge.
type Attempt struct{ Op, Result, Code string }

// Save writes c if nobody changed it since it was read (its Version), and bumps Version.
// A lost race is FailedPrecondition: re-read and decide again.
func Save(ctx context.Context, q Q, c *Charge, now time.Time, attempt *Attempt) error {
	if attempt != nil {
		c.Attempts++
	}
	tag, err := q.Exec(ctx, `UPDATE charges SET state = $3, authorised_minor = $4, captured_minor = $5, final_minor = $6,
		psp = $7, psp_ref = $8, auth_expires_at = $9, attempts = $10, failure_code = $11, version = version + 1, updated_at = $12,
		params_version = $13
		WHERE id = $1 AND version = $2`, c.ID, c.Version, string(c.State), c.Authorised, c.Captured, c.Final, null(c.PSP),
		null(c.PSPRef), nullTime(c.AuthExpires), c.Attempts, null(c.FailureCode), now, null(c.ParamsVersion))
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return apperr.New(apperr.FailedPrecondition, "", fmt.Sprintf("charge %s changed concurrently", c.ID))
	}
	c.Version++
	c.UpdatedAt = now
	if attempt != nil {
		_, err = q.Exec(ctx, `INSERT INTO charge_attempts (charge_id, n, op, result, psp_code, at) VALUES ($1, $2, $3, $4, $5, $6)`,
			c.ID, c.Attempts, attempt.Op, attempt.Result, null(attempt.Code), now)
	}
	return err
}

// Method is a saved payment method.
type Method struct {
	ID, OwnerID, OwnerType, PSP, Token, Kind, Brand, Last4 string
	ExpMonth, ExpYear                                      int
	Caps                                                   psp.Caps
	State                                                  string
	Default                                                bool
}

const methodCols = `id::text, owner_id::text, owner_type, psp, psp_token, kind, coalesce(brand, ''), coalesce(last4, ''),
	coalesce(exp_month, 0), coalesce(exp_year, 0), caps, state, is_default`

func scanMethod(r pgx.Row) (*Method, error) {
	var m Method
	var token, caps []byte
	err := r.Scan(&m.ID, &m.OwnerID, &m.OwnerType, &m.PSP, &token, &m.Kind, &m.Brand, &m.Last4, &m.ExpMonth, &m.ExpYear,
		&caps, &m.State, &m.Default)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(apperr.NotFound, domain.ReasonMethodNotFound, "payment method not found")
	}
	if err != nil {
		return nil, err
	}
	m.Token = string(token)
	return &m, json.Unmarshal(caps, &m.Caps)
}

// GetMethod reads a method by id, whatever its state.
func GetMethod(ctx context.Context, q Q, id string) (*Method, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, apperr.New(apperr.NotFound, domain.ReasonMethodNotFound, "payment method not found")
	}
	return scanMethod(q.QueryRow(ctx, "SELECT "+methodCols+" FROM payment_methods WHERE id = $1", id))
}

// Methods lists an owner's active methods, the default first.
func Methods(ctx context.Context, q Q, ownerID string) ([]*Method, error) {
	rows, err := q.Query(ctx, "SELECT "+methodCols+` FROM payment_methods WHERE owner_id = $1 AND state = 'ACTIVE'
		ORDER BY is_default DESC, created_at`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Method
	for rows.Next() {
		m, err := scanMethod(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// InsertMethod saves a method; the owner's first active method becomes the default.
func InsertMethod(ctx context.Context, q Q, m *Method, now time.Time) error {
	caps, _ := json.Marshal(m.Caps)
	return q.QueryRow(ctx, `INSERT INTO payment_methods (id, owner_id, owner_type, psp, psp_token, kind, brand, last4, exp_month,
		exp_year, caps, state, is_default, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'ACTIVE',
		  NOT EXISTS (SELECT 1 FROM payment_methods WHERE owner_id = $2 AND state = 'ACTIVE' AND is_default), $12)
		RETURNING is_default`, m.ID, m.OwnerID, m.OwnerType, m.PSP, []byte(m.Token), m.Kind, null(m.Brand), null(m.Last4),
		m.ExpMonth, m.ExpYear, caps, now).Scan(&m.Default)
}

// RemoveMethod marks the owner's method REMOVED; false when it is not theirs or not active. reason is empty when the
// owner removed it. The method added last follows a removed default (PAY-BR-35).
func RemoveMethod(ctx context.Context, tx pgx.Tx, ownerID, id, reason string) (bool, error) {
	if err := lockMethods(ctx, tx, ownerID); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `UPDATE payment_methods SET state = 'REMOVED', is_default = false, removed_reason = $3
		WHERE id = $1 AND owner_id = $2 AND state = 'ACTIVE'`, id, ownerID, null(reason))
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	_, err = tx.Exec(ctx, `UPDATE payment_methods SET is_default = true
		WHERE id = (SELECT id FROM payment_methods WHERE owner_id = $1 AND state = 'ACTIVE' ORDER BY created_at DESC, id DESC LIMIT 1)
		  AND NOT EXISTS (SELECT 1 FROM payment_methods WHERE owner_id = $1 AND state = 'ACTIVE' AND is_default)`, ownerID)
	return true, err
}

// SetDefault makes the owner's method the default (PAY-BR-35); false when it is not theirs or not active.
func SetDefault(ctx context.Context, tx pgx.Tx, ownerID, id string) (bool, error) {
	if err := lockMethods(ctx, tx, ownerID); err != nil {
		return false, err
	}
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM payment_methods WHERE id = $1 AND owner_id = $2 AND state = 'ACTIVE')`,
		id, ownerID).Scan(&ok); err != nil || !ok {
		return false, err
	}
	// Two statements: one_default_method is checked row by row, so the old default goes first.
	if _, err := tx.Exec(ctx, `UPDATE payment_methods SET is_default = false
		WHERE owner_id = $1 AND state = 'ACTIVE' AND is_default AND id <> $2`, ownerID, id); err != nil {
		return false, err
	}
	_, err := tx.Exec(ctx, `UPDATE payment_methods SET is_default = true WHERE id = $1`, id)
	return err == nil, err
}

// lockMethods lets one change to an owner's methods through at a time.
func lockMethods(ctx context.Context, tx pgx.Tx, ownerID string) error {
	_, err := tx.Exec(ctx, `SELECT 1 FROM payment_methods WHERE owner_id = $1 AND state = 'ACTIVE' ORDER BY id FOR UPDATE`, ownerID)
	return err
}

// Session is a card setup session.
type Session struct {
	ID, OwnerID, OwnerType, Kind, PSP, PSPSession, State, MethodID string
	ExpiresAt                                                      time.Time
	// StepUp is trust-safety's STEP_UP: the card must pass 3-D Secure (SAF-BR-06).
	StepUp bool
}

// InsertSession records a setup session.
func InsertSession(ctx context.Context, q Q, s Session, now time.Time) error {
	_, err := q.Exec(ctx, `INSERT INTO setup_sessions (id, owner_id, owner_type, kind, psp, psp_session, state, expires_at, created_at, step_up)
		VALUES ($1, $2, $3, $4, $5, $6, 'OPEN', $7, $8, $9)`, s.ID, s.OwnerID, s.OwnerType, s.Kind, s.PSP, s.PSPSession, s.ExpiresAt, now, s.StepUp)
	return err
}

// LockSession reads the owner's session for update (SETUP_SESSION_NOT_FOUND otherwise).
func LockSession(ctx context.Context, q Q, id, ownerID string) (*Session, error) {
	var s Session
	err := q.QueryRow(ctx, `SELECT id::text, owner_id::text, owner_type, kind, psp, psp_session, state,
		coalesce(method_id::text, ''), expires_at, step_up FROM setup_sessions WHERE id = $1 AND owner_id = $2 FOR UPDATE`, id, ownerID).
		Scan(&s.ID, &s.OwnerID, &s.OwnerType, &s.Kind, &s.PSP, &s.PSPSession, &s.State, &s.MethodID, &s.ExpiresAt, &s.StepUp)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(apperr.NotFound, domain.ReasonSetupNotFound, "setup session not found")
	}
	return &s, err
}

// ConfirmSession links a session to the method it saved.
func ConfirmSession(ctx context.Context, q Q, id, methodID string) error {
	_, err := q.Exec(ctx, "UPDATE setup_sessions SET state = 'CONFIRMED', method_id = $2 WHERE id = $1", id, methodID)
	return err
}

// OpenItems lists what a rider owes (OPEN and COLLECTING), oldest first.
func OpenItems(ctx context.Context, q Q, riderID string) ([]domain.Item, error) {
	rows, err := q.Query(ctx, `SELECT trip_id::text, kind, amount_minor, state, opened_at, written_off_at IS NOT NULL FROM rider_outstanding
		WHERE rider_id = $1 AND state IN ('OPEN','COLLECTING','WRITTEN_OFF') ORDER BY opened_at, trip_id`, riderID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Item, error) {
		var it domain.Item
		err := r.Scan(&it.TripID, &it.Kind, &it.Amount, &it.State, &it.Opened, &it.WrittenOff)
		return it, err
	})
}

// AddItem opens an outstanding item for a trip; a second one for the same trip adds to it.
func AddItem(ctx context.Context, q Q, riderID string, it domain.Item, now time.Time) error {
	_, err := q.Exec(ctx, `INSERT INTO rider_outstanding AS o (trip_id, rider_id, kind, amount_minor, state, opened_at)
		VALUES ($1, $2, $3, $4, 'OPEN', $5)
		ON CONFLICT (trip_id) DO UPDATE SET amount_minor = o.amount_minor + excluded.amount_minor, state = 'OPEN', closed_at = NULL`,
		it.TripID, riderID, it.Kind, it.Amount, now)
	return err
}

// ClaimItems marks the rider's OPEN and WRITTEN_OFF items COLLECTING by a settlement charge and returns them.
func ClaimItems(ctx context.Context, q Q, riderID, chargeID string) ([]domain.Item, error) {
	rows, err := q.Query(ctx, `UPDATE rider_outstanding SET state = 'COLLECTING', collecting_charge_id = $2
		WHERE rider_id = $1 AND state IN ('OPEN','WRITTEN_OFF') RETURNING trip_id::text, kind, amount_minor, state, opened_at, written_off_at IS NOT NULL`, riderID, chargeID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Item, error) {
		var it domain.Item
		err := r.Scan(&it.TripID, &it.Kind, &it.Amount, &it.State, &it.Opened, &it.WrittenOff)
		return it, err
	})
}

// ClaimedItems lists the items a settlement charge claimed, oldest first.
func ClaimedItems(ctx context.Context, q Q, chargeID string) ([]domain.Item, error) {
	rows, err := q.Query(ctx, `SELECT trip_id::text, kind, amount_minor, state, opened_at, written_off_at IS NOT NULL
		FROM rider_outstanding WHERE collecting_charge_id = $1 ORDER BY opened_at, trip_id`, chargeID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[domain.Item])
}

// StuckSettlements lists balance payments by card still CAPTURING since before t. Hosted
// checkouts also use a settlement charge; their own sweep finishes those.
func StuckSettlements(ctx context.Context, q Q, t time.Time, limit int) ([]*Charge, error) {
	rows, err := q.Query(ctx, "SELECT "+chargeCols+` FROM charges c WHERE purpose = 'RIDER_SETTLEMENT' AND state = 'CAPTURING'
		AND updated_at < $1 AND NOT EXISTS (SELECT 1 FROM checkouts k WHERE k.charge_id = c.id) ORDER BY created_at LIMIT $2`, t, limit)
	if err != nil {
		return nil, err
	}
	return collectCharges(rows)
}

// FinishItems settles (paid) or reopens (declined) the items a settlement charge claimed.
func FinishItems(ctx context.Context, q Q, chargeID string, paid bool, now time.Time) error {
	sql := `UPDATE rider_outstanding SET state = CASE WHEN written_off_at IS NULL THEN 'OPEN' ELSE 'WRITTEN_OFF' END,
		collecting_charge_id = NULL WHERE collecting_charge_id = $1 AND state = 'COLLECTING'`
	args := []any{chargeID}
	if paid {
		sql = "UPDATE rider_outstanding SET state = 'SETTLED', closed_at = $2 WHERE collecting_charge_id = $1 AND state = 'COLLECTING'"
		args = append(args, now)
	}
	_, err := q.Exec(ctx, sql, args...)
	return err
}

// SettleUnpaid moves the UNPAID charges of the given trips to SETTLED.
func SettleUnpaid(ctx context.Context, q Q, tripIDs []string, now time.Time) error {
	_, err := q.Exec(ctx, `UPDATE charges SET state = 'SETTLED', version = version + 1, updated_at = $2
		WHERE trip_id = ANY($1::uuid[]) AND state = 'UNPAID'`, tripIDs, now)
	return err
}

// Debt reads a driver's debt status and the last ledger transaction applied to it.
func Debt(ctx context.Context, q Q, driverID string) (domain.Debt, string, error) {
	d := domain.NoDebt
	var since *time.Time
	var seen string
	err := q.QueryRow(ctx, `SELECT net_debt_minor, over_limit_since, cash_allowed, online_blocked, ledger_txn_seen::text
		FROM driver_debt_status WHERE driver_id = $1 FOR UPDATE`, driverID).Scan(&d.NetDebt, &since, &d.CashAllowed, &d.OnlineBlocked, &seen)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.NoDebt, "", nil
	}
	if since != nil {
		d.OverLimitSince = since.UTC()
	}
	return d, seen, err
}

// SaveDebt writes a driver's debt status.
func SaveDebt(ctx context.Context, q Q, driverID string, d domain.Debt, txn string, now time.Time) error {
	_, err := q.Exec(ctx, `INSERT INTO driver_debt_status (driver_id, net_debt_minor, over_limit_since, cash_allowed, online_blocked,
		ledger_txn_seen, updated_at, params_version) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (driver_id) DO UPDATE SET net_debt_minor = $2, over_limit_since = $3, cash_allowed = $4, online_blocked = $5,
		ledger_txn_seen = $6, updated_at = $7, params_version = $8`, driverID, d.NetDebt, nullTime(d.OverLimitSince), d.CashAllowed,
		d.OnlineBlocked, txn, now, null(d.ParamsVersion))
	return err
}

// OverLimit lists drivers above the debt limit who can still go online: time alone may
// block them (TSD §5.5's timer job).
func OverLimit(ctx context.Context, q Q, limit int) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT driver_id::text FROM driver_debt_status
		WHERE over_limit_since IS NOT NULL AND NOT online_blocked ORDER BY over_limit_since LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Carried fees (TSD §5.4, PAY-BR-13).

// CollectCarried marks the rider's OPEN carried items from the given trips COLLECTING on
// tripID and returns how many it marked.
func CollectCarried(ctx context.Context, q Q, riderID, tripID string, from []string) (int64, error) {
	tag, err := q.Exec(ctx, `UPDATE rider_outstanding SET state = 'COLLECTING', collecting_trip_id = $2
		WHERE rider_id = $1 AND trip_id = ANY($3::uuid[]) AND kind = 'CARRIED_FEE' AND state = 'OPEN'`, riderID, tripID, from)
	return tag.RowsAffected(), err
}

// CarriedOn is what tripID is still collecting, oldest first.
func CarriedOn(ctx context.Context, q Q, tripID string) ([]domain.Item, error) {
	rows, err := q.Query(ctx, `SELECT trip_id::text, kind, amount_minor, state, opened_at, written_off_at IS NOT NULL FROM rider_outstanding
		WHERE collecting_trip_id = $1 AND state = 'COLLECTING' ORDER BY opened_at, trip_id`, tripID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Item, error) {
		var it domain.Item
		err := r.Scan(&it.TripID, &it.Kind, &it.Amount, &it.State, &it.Opened, &it.WrittenOff)
		return it, err
	})
}

// SettleCarried settles items tripID collected: those from the given trips, or all.
func SettleCarried(ctx context.Context, q Q, tripID string, from []string, now time.Time) (int64, error) {
	sql := `UPDATE rider_outstanding SET state = 'SETTLED', closed_at = $2
		WHERE collecting_trip_id = $1 AND state = 'COLLECTING'`
	args := []any{tripID, now}
	if from != nil {
		sql += " AND trip_id = ANY($3::uuid[])"
		args = append(args, from)
	}
	tag, err := q.Exec(ctx, sql, args...)
	return tag.RowsAffected(), err
}

// ReleaseCarried returns the items tripID was collecting to OPEN and their sum.
func ReleaseCarried(ctx context.Context, q Q, tripID string) (n int, sum int64, err error) {
	err = q.QueryRow(ctx, `WITH r AS (UPDATE rider_outstanding SET state = 'OPEN', collecting_trip_id = NULL
		WHERE collecting_trip_id = $1 AND state = 'COLLECTING' RETURNING amount_minor)
		SELECT count(*), coalesce(sum(amount_minor), 0) FROM r`, tripID).Scan(&n, &sum)
	return n, sum, err
}

// AddCarried opens a carried-fee item for a trip, once: a redelivered cancellation does
// not add to it.
func AddCarried(ctx context.Context, q Q, riderID string, it domain.Item, now time.Time) error {
	_, err := q.Exec(ctx, `INSERT INTO rider_outstanding (trip_id, rider_id, kind, amount_minor, state, opened_at)
		VALUES ($1, $2, $3, $4, 'OPEN', $5) ON CONFLICT (trip_id) DO NOTHING`, it.TripID, riderID, it.Kind, it.Amount, now)
	return err
}

// WriteOffDue writes off FAILED_CHARGE items opened before cutoff (PAY-BR-17), limit at a
// time, and returns them with their riders. SKIP LOCKED leaves an item a settlement holds.
func WriteOffDue(ctx context.Context, q Q, cutoff, now time.Time, limit int) ([]WrittenOff, error) {
	rows, err := q.Query(ctx, `UPDATE rider_outstanding SET state = 'WRITTEN_OFF', written_off_at = $2
		WHERE trip_id IN (SELECT trip_id FROM rider_outstanding WHERE state = 'OPEN' AND kind = 'FAILED_CHARGE'
		  AND opened_at < $1 ORDER BY opened_at LIMIT $3 FOR UPDATE SKIP LOCKED)
		RETURNING rider_id::text, trip_id::text, kind, amount_minor`, cutoff, now, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[WrittenOff])
}

// WrittenOff is one item the write-off job wrote off.
type WrittenOff struct {
	RiderID, TripID, Kind string
	Amount                int64
}
