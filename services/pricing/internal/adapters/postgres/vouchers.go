package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/idem"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/pricing/internal/app"
	"github.com/h2a26/go/services/pricing/internal/domain"
)

// ConsumerVoucher is the processed_events name of the prc-voucher consumer.
const ConsumerVoucher = "prc-voucher"

// Vouchers is app.Vouchers. Voucher events go to pricing.promo.lifecycle.v1 keyed by rider.
type Vouchers struct{ Pool *pgxpool.Pool }

var _ app.Vouchers = Vouchers{}

const voucherCols = `id::text, refund_id::text, coalesce(parent_id::text, ''), rider_id::text, amount_minor, state, expires_at,
	coalesce(quote_id, ''), coalesce(trip_id::text, ''), coalesce(used_minor, 0), created_at`

func scanVoucher(row pgx.Row) (domain.Voucher, error) {
	var v domain.Voucher
	err := row.Scan(&v.ID, &v.RefundID, &v.ParentID, &v.RiderID, &v.Amount, &v.State, &v.ExpiresAt, &v.QuoteID, &v.TripID,
		&v.Used, &v.CreatedAt)
	v.ExpiresAt, v.CreatedAt = v.ExpiresAt.UTC(), v.CreatedAt.UTC()
	return v, err
}

func vouchers(rows pgx.Rows, err error) ([]domain.Voucher, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Voucher, error) { return scanVoucher(r) })
}

// issue inserts v and writes VoucherIssued.
func issue(ctx context.Context, tx pgx.Tx, v domain.Voucher, at time.Time) error {
	var parent any
	if v.ParentID != "" {
		parent = v.ParentID
	}
	if _, err := tx.Exec(ctx, `INSERT INTO vouchers (id, refund_id, parent_id, rider_id, amount_minor, expires_at, state, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, 'ISSUED', $7)`, v.ID, v.RefundID, parent, v.RiderID, v.Amount, v.ExpiresAt, at); err != nil {
		return err
	}
	return outbox.Write(ctx, tx, outbox.Message{Topic: TopicPromo, Key: v.RiderID, Payload: &pricingv1.VoucherIssued{
		VoucherId: v.ID, RefundId: v.RefundID, RiderId: v.RiderID, AmountMinor: v.Amount, ExpiresAtMs: v.ExpiresAt.UnixMilli(),
		ParentId: v.ParentID, AtMs: at.UnixMilli()}})
}

// Issue implements app.Vouchers.
func (s Vouchers) Issue(ctx context.Context, eventID string, v domain.Voucher) (bool, error) {
	issued := false
	err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		issued = false
		first, err := idem.FirstDelivery(ctx, tx, ConsumerVoucher, eventID)
		if err != nil || !first {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM vouchers WHERE refund_id = $1 AND parent_id IS NULL
			AND state <> 'CANCELLED'`, v.RefundID).Scan(&n); err != nil || n > 0 {
			return err // a refund has one live voucher, whatever event carried it
		}
		issued = true
		return issue(ctx, tx, v, v.CreatedAt)
	})
	return issued, err
}

// Reserve implements app.Vouchers.
func (s Vouchers) Reserve(ctx context.Context, voucherID, quoteID, riderID string, at time.Time) error {
	if uuid.Validate(voucherID) != nil {
		return apperr.New(apperr.FailedPrecondition, domain.ReasonVoucherNoLongerValid, "voucher no longer valid")
	}
	return pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		v, err := scanVoucher(tx.QueryRow(ctx, "SELECT "+voucherCols+" FROM vouchers WHERE id = $1 FOR UPDATE", voucherID))
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return apperr.New(apperr.FailedPrecondition, domain.ReasonVoucherNoLongerValid, "voucher no longer valid")
		case err != nil:
			return err
		case v.RiderID != riderID:
			return apperr.New(apperr.FailedPrecondition, domain.ReasonVoucherNoLongerValid, "voucher no longer valid")
		case v.State == domain.VoucherReserved && v.QuoteID == quoteID:
			return nil
		case !v.Usable(at):
			return apperr.New(apperr.FailedPrecondition, domain.ReasonVoucherNoLongerValid, "voucher no longer valid")
		}
		_, err = tx.Exec(ctx, `UPDATE vouchers SET state = 'RESERVED', quote_id = $2, reserved_at = $3 WHERE id = $1`,
			voucherID, quoteID, at)
		return err
	})
}

// AttachTrip implements app.Vouchers.
func (s Vouchers) AttachTrip(ctx context.Context, eventID, quoteID, tripID string) (bool, error) {
	err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		first, err := idem.FirstDelivery(ctx, tx, ConsumerVoucher, eventID)
		if err != nil || !first {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE vouchers SET trip_id = $2 WHERE quote_id = $1 AND state = 'RESERVED'`, quoteID, tripID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errNoReservation
		}
		return nil
	})
	if errors.Is(err, errNoReservation) {
		return false, nil
	}
	return err == nil, err
}

// ReserveForTrip implements app.Vouchers.
func (s Vouchers) ReserveForTrip(ctx context.Context, voucherID, quoteID, tripID string, at time.Time) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE vouchers SET state = 'RESERVED', quote_id = $2, trip_id = $3, reserved_at = $4
		WHERE id = $1 AND (state = 'ISSUED' AND expires_at > $4 OR state = 'RESERVED' AND trip_id = $3)`,
		voucherID, quoteID, tripID, at)
	return err == nil && tag.RowsAffected() == 1, err
}

// Settle implements app.Vouchers.
func (s Vouchers) Settle(ctx context.Context, eventID, tripID string, consume bool, used int64, at time.Time) (string, error) {
	rider := ""
	err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rider = ""
		first, err := idem.FirstDelivery(ctx, tx, ConsumerVoucher, eventID)
		if err != nil || !first {
			return err
		}
		v, err := scanVoucher(tx.QueryRow(ctx, "SELECT "+voucherCols+
			" FROM vouchers WHERE trip_id = $1 AND state = 'RESERVED' FOR UPDATE", tripID))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // no voucher on this trip
		}
		if err != nil {
			return err
		}
		rider = v.RiderID
		used = max(0, min(used, v.Amount))
		if !consume || used == 0 {
			// Cancelled, or the final fare used none of it: the rider keeps it as it was.
			_, err := tx.Exec(ctx, `UPDATE vouchers SET state = 'ISSUED', quote_id = NULL, trip_id = NULL, reserved_at = NULL
				WHERE id = $1`, v.ID)
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE vouchers SET state = 'CONSUMED', used_minor = $2, settled_at = $3 WHERE id = $1`,
			v.ID, used, at); err != nil {
			return err
		}
		if err := outbox.Write(ctx, tx, outbox.Message{Topic: TopicPromo, Key: v.RiderID, Payload: &pricingv1.VoucherConsumed{
			VoucherId: v.ID, RefundId: v.RefundID, RiderId: v.RiderID, TripId: tripID, UsedMinor: used, AtMs: at.UnixMilli()}}); err != nil {
			return err
		}
		if left := v.Amount - used; left > 0 {
			id, err := uuid.NewV7()
			if err != nil {
				return err
			}
			return issue(ctx, tx, domain.Voucher{ID: id.String(), RefundID: v.RefundID, ParentID: v.ID, RiderID: v.RiderID,
				Amount: left, ExpiresAt: v.ExpiresAt}, at)
		}
		return nil
	})
	return rider, err
}

// ReleaseOrphans implements app.Vouchers.
func (s Vouchers) ReleaseOrphans(ctx context.Context, cutoff, at time.Time) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `UPDATE vouchers SET state = 'ISSUED', quote_id = NULL, reserved_at = NULL
		WHERE state = 'RESERVED' AND trip_id IS NULL AND reserved_at < $1 RETURNING rider_id::text`, cutoff)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Expire implements app.Vouchers, limit at a time; SKIP LOCKED leaves a voucher a claim
// holds to that transaction.
func (s Vouchers) Expire(ctx context.Context, at time.Time, limit int) ([]string, error) {
	var riders []string
	err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		riders = nil
		vs, err := vouchers(tx.Query(ctx, "SELECT "+voucherCols+` FROM vouchers WHERE state = 'ISSUED' AND expires_at <= $1
			ORDER BY expires_at LIMIT $2 FOR UPDATE SKIP LOCKED`, at, limit))
		if err != nil {
			return err
		}
		for _, v := range vs {
			if _, err := tx.Exec(ctx, "UPDATE vouchers SET state = 'EXPIRED', settled_at = $2 WHERE id = $1", v.ID, at); err != nil {
				return err
			}
			if err := outbox.Write(ctx, tx, outbox.Message{Topic: TopicPromo, Key: v.RiderID, Payload: &pricingv1.VoucherExpired{
				VoucherId: v.ID, RefundId: v.RefundID, RiderId: v.RiderID, AmountMinor: v.Amount, AtMs: at.UnixMilli()}}); err != nil {
				return err
			}
			riders = append(riders, v.RiderID)
		}
		return nil
	})
	return riders, err
}

// Cancel implements app.Vouchers. Only the refund's own voucher qualifies (not a remainder
// of one part used).
func (s Vouchers) Cancel(ctx context.Context, refundID, riderID string, at time.Time) (domain.Voucher, bool, error) {
	var out domain.Voucher
	ok := false
	err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		// The live voucher if there is one, else the one cancelled before.
		vs, err := vouchers(tx.Query(ctx, "SELECT "+voucherCols+` FROM vouchers
			WHERE refund_id = $1 AND rider_id = $2 AND parent_id IS NULL ORDER BY state = 'CANCELLED', created_at DESC
			LIMIT 1 FOR UPDATE`, refundID, riderID))
		if err != nil || len(vs) == 0 {
			return err
		}
		v := vs[0]
		var used bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM vouchers WHERE parent_id = $1)`, v.ID).Scan(&used); err != nil {
			return err
		}
		switch {
		case v.State == "CANCELLED":
			out, ok = v, true
			return nil
		case v.State != "ISSUED" || used || !v.ExpiresAt.After(at):
			return nil
		}
		if _, err := tx.Exec(ctx, "UPDATE vouchers SET state = 'CANCELLED', settled_at = $2 WHERE id = $1", v.ID, at); err != nil {
			return err
		}
		v.State = "CANCELLED"
		out, ok = v, true
		return outbox.Write(ctx, tx, outbox.Message{Topic: TopicPromo, Key: v.RiderID, Payload: &pricingv1.VoucherCancelled{
			VoucherId: v.ID, RefundId: v.RefundID, RiderId: v.RiderID, AmountMinor: v.Amount, AtMs: at.UnixMilli()}})
	})
	return out, ok, err
}

// Open implements app.Vouchers.
func (s Vouchers) Open(ctx context.Context, riderID string, at time.Time) ([]domain.Voucher, error) {
	return vouchers(s.Pool.Query(ctx, "SELECT "+voucherCols+` FROM vouchers
		WHERE rider_id = $1 AND state = 'ISSUED' AND expires_at > $2 ORDER BY expires_at, id`, riderID, at))
}

// List implements app.Vouchers.
func (s Vouchers) List(ctx context.Context, riderID string) ([]domain.Voucher, error) {
	return vouchers(s.Pool.Query(ctx, "SELECT "+voucherCols+` FROM vouchers WHERE rider_id = $1
		ORDER BY state NOT IN ('ISSUED', 'RESERVED'), CASE WHEN state IN ('ISSUED', 'RESERVED') THEN expires_at END,
		created_at DESC, id DESC LIMIT 100`, riderID))
}
