package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/payments/internal/domain"
)

// Refund is one row of refunds.
type Refund struct {
	ID, TripID, RiderID, DriverID, City  string
	PaymentMethod, MethodKind, ChargeID  string
	Amount, Commission                   int64
	Reason, Liable, Destination, State   string
	Review                               json.RawMessage
	RequestedBy, RequesterID, ReviewerID string
	Note, ReviewNote, PSP, PSPRef        string
	RequestID, ParamsVersion             string
	Version                              int
	CreatedAt, UpdatedAt                 time.Time
}

const refundCols = `id::text, trip_id::text, rider_id::text, coalesce(driver_id::text, ''), city, payment_method, method_kind,
	coalesce(charge_id::text, ''), amount_minor, commission_minor, reason_code, liable_party, coalesce(destination, ''), state,
	review, requested_by, requester_id, coalesce(reviewer_id, ''), coalesce(note, ''), coalesce(review_note, ''),
	coalesce(psp, ''), coalesce(psp_ref, ''), request_id, params_version, version, created_at, updated_at`

func scanRefund(r pgx.Row) (*Refund, error) {
	var f Refund
	err := r.Scan(&f.ID, &f.TripID, &f.RiderID, &f.DriverID, &f.City, &f.PaymentMethod, &f.MethodKind, &f.ChargeID,
		&f.Amount, &f.Commission, &f.Reason, &f.Liable, &f.Destination, &f.State, &f.Review, &f.RequestedBy, &f.RequesterID,
		&f.ReviewerID, &f.Note, &f.ReviewNote, &f.PSP, &f.PSPRef, &f.RequestID, &f.ParamsVersion, &f.Version,
		&f.CreatedAt, &f.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(apperr.NotFound, domain.ReasonRefundNotFound, "refund not found")
	}
	return &f, err
}

func scanRefunds(rows pgx.Rows, err error) ([]*Refund, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Refund
	for rows.Next() {
		f, err := scanRefund(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// InsertRefund stores a new refund. A second open refund on the trip is
// REFUND_ALREADY_OPEN; a request_id already used returns the stored refund.
func InsertRefund(ctx context.Context, q Q, f *Refund, now time.Time) (*Refund, error) {
	_, err := q.Exec(ctx, `INSERT INTO refunds (id, trip_id, rider_id, driver_id, city, payment_method, method_kind, charge_id,
		amount_minor, commission_minor, reason_code, liable_party, state, review, requested_by, requester_id, note,
		request_id, params_version, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $20)
		ON CONFLICT (request_id) DO NOTHING`,
		f.ID, f.TripID, f.RiderID, null(f.DriverID), f.City, f.PaymentMethod, f.MethodKind, null(f.ChargeID), f.Amount,
		f.Commission, f.Reason, f.Liable, f.State, f.Review, f.RequestedBy, f.RequesterID, null(f.Note), f.RequestID,
		f.ParamsVersion, now)
	if pgdb.UniqueViolation(err, "one_open_refund_per_trip") {
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonRefundAlreadyOpen, "this trip already has an open refund")
	}
	if err != nil {
		return nil, err
	}
	return scanRefund(q.QueryRow(ctx, "SELECT "+refundCols+" FROM refunds WHERE request_id = $1", f.RequestID))
}

// RefundByRequest returns the refund a request_id created, if any.
func RefundByRequest(ctx context.Context, q Q, requestID string) (*Refund, error) {
	return scanRefund(q.QueryRow(ctx, "SELECT "+refundCols+" FROM refunds WHERE request_id = $1", requestID))
}

// GetRefund returns one refund.
func GetRefund(ctx context.Context, q Q, id string) (*Refund, error) {
	return scanRefund(q.QueryRow(ctx, "SELECT "+refundCols+" FROM refunds WHERE id = $1", id))
}

// TripRefunds returns a trip's refunds, oldest first.
func TripRefunds(ctx context.Context, q Q, tripID string) ([]*Refund, error) {
	return scanRefunds(q.Query(ctx, "SELECT "+refundCols+" FROM refunds WHERE trip_id = $1 ORDER BY created_at, id", tripID))
}

// RefundQueue returns refunds waiting for an agent, oldest first.
func RefundQueue(ctx context.Context, q Q, limit int) ([]*Refund, error) {
	return scanRefunds(q.Query(ctx, "SELECT "+refundCols+` FROM refunds WHERE state IN ('REQUESTED','IN_REVIEW')
		ORDER BY created_at, id LIMIT $1`, limit))
}

// RefundedOnTrip is what the trip's approved and paid refunds already give back.
func RefundedOnTrip(ctx context.Context, q Q, tripID string) (int64, error) {
	var n int64
	err := q.QueryRow(ctx, `SELECT coalesce(sum(amount_minor), 0) FROM refunds
		WHERE trip_id = $1 AND state IN ('APPROVED','PAID')`, tripID).Scan(&n)
	return n, err
}

// DeclinedRefunds counts the tries of a refund a PSP has declined.
func DeclinedRefunds(ctx context.Context, q Q, id string) (int, error) {
	var n int
	err := q.QueryRow(ctx, `SELECT count(*) FROM payment_instructions
		WHERE source_type = 'REFUND' AND source_id = $1 AND kind = 'REFUND' AND state = 'FAILED'`, id).Scan(&n)
	return n, err
}

// UnpaidRefunds lists refunds to the original method approved before t and not paid yet.
func UnpaidRefunds(ctx context.Context, q Q, t time.Time, limit int) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT id::text FROM refunds WHERE state = 'APPROVED' AND destination = 'ORIGINAL_METHOD'
		AND updated_at < $1 ORDER BY updated_at LIMIT $2`, t, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// SaveRefund writes a refund's decision fields if nobody changed it meanwhile.
func SaveRefund(ctx context.Context, q Q, f *Refund, now time.Time) error {
	tag, err := q.Exec(ctx, `UPDATE refunds SET state = $3, amount_minor = $4, commission_minor = $5, liable_party = $6,
		destination = $7, reviewer_id = $8, review_note = $9, charge_id = $10, psp = $11, psp_ref = $12, version = version + 1,
		updated_at = $13, params_version = $14, payment_method = $15
		WHERE id = $1 AND version = $2`, f.ID, f.Version, f.State, f.Amount, f.Commission, f.Liable, null(f.Destination),
		null(f.ReviewerID), null(f.ReviewNote), null(f.ChargeID), null(f.PSP), null(f.PSPRef), now, f.ParamsVersion, f.PaymentMethod)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return apperr.New(apperr.FailedPrecondition, "", fmt.Sprintf("refund %s changed concurrently", f.ID))
	}
	f.Version++
	f.UpdatedAt = now
	return nil
}

// Settled is what a rider paid later, from their balance, for one trip.
type Settled struct {
	Charge *Charge // the settlement charge; it may cover other trips too
	Amount int64   // this trip's part of it
	Left   int64   // of that part, what is not refunded yet
	Method string  // the card's method id, or FPX or DUITNOW
}

// SettledLater returns how a trip's failed charge was paid from the balance (PAY-BR-05,
// PAY-BR-32), or nil when it was not.
func SettledLater(ctx context.Context, q Q, tripID string) (*Settled, error) {
	var s Settled
	var charge string
	err := q.QueryRow(ctx, `SELECT o.amount_minor, c.id::text, coalesce(c.method_id::text, k.method, ''),
		o.amount_minor - (SELECT coalesce(sum(r.amount_minor), 0) FROM refunds r
			WHERE r.trip_id = o.trip_id AND r.charge_id = c.id AND r.state IN ('APPROVED','PAID'))
		FROM rider_outstanding o JOIN charges c ON c.id = o.collecting_charge_id LEFT JOIN checkouts k ON k.charge_id = c.id
		WHERE o.trip_id = $1 AND o.kind = 'FAILED_CHARGE' AND o.state = 'SETTLED' AND c.state = 'CAPTURED'`, tripID).
		Scan(&s.Amount, &charge, &s.Method, &s.Left)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil //nolint:nilnil // most trips are paid by their own charge
	}
	if err != nil {
		return nil, err
	}
	if s.Charge, err = ChargeByID(ctx, q, charge); err != nil {
		return nil, err
	}
	s.Left = min(s.Left, s.Charge.Captured-s.Charge.Refunded)
	return &s, nil
}

// AddRefunded records money refunded on a charge.
func AddRefunded(ctx context.Context, q Q, chargeID string, amount int64, now time.Time) error {
	_, err := q.Exec(ctx, `UPDATE charges SET refunded_minor = refunded_minor + $2, version = version + 1, updated_at = $3
		WHERE id = $1`, chargeID, amount, now)
	return err
}
