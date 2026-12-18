package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/pricing/internal/domain"
)

// Refund vouchers (PAY-BR-18, TSD §5.1, §5.3, §5.5 step 11). A voucher is the rider's
// refund, not marketing: it stacks with promos, has no budget, and the shown price always
// stands.

// VoucherRefund is a payments Refunded with destination VOUCHER, as pricing reads it.
type VoucherRefund struct {
	EventID, RefundID, RiderID string
	Amount                     int64
	ExpiresAt                  time.Time
}

// IssueVoucher issues the voucher a refund pays (consumer prc-voucher), once per refund.
func (s *Service) IssueVoucher(ctx context.Context, r VoucherRefund) error {
	if r.Amount <= 0 || r.ExpiresAt.IsZero() {
		slog.WarnContext(ctx, "voucher refund without an amount or expiry; skipped", "refund_id", r.RefundID)
		return nil
	}
	id, err := uuid.NewV7()
	if err != nil {
		return err
	}
	issued, err := s.Vouchers.Issue(ctx, r.EventID, domain.Voucher{ID: id.String(), RefundID: r.RefundID, RiderID: r.RiderID,
		Amount: r.Amount, ExpiresAt: r.ExpiresAt, CreatedAt: s.now()})
	if err != nil || !issued {
		return err
	}
	slog.InfoContext(ctx, "voucher issued", "refund_id", r.RefundID, "voucher_id", id.String(), "amount_minor", r.Amount)
	s.refreshVouchers(ctx, r.RiderID)
	return nil
}

// refreshVouchers rewrites vch:{rider} from Postgres. A failure leaves the cache as it was:
// at worst a quote misses a voucher, which stays usable.
func (s *Service) refreshVouchers(ctx context.Context, riderID string) {
	if riderID == "" || s.VoucherCache == nil {
		return
	}
	vs, err := s.Vouchers.Open(ctx, riderID, s.now())
	if err == nil {
		err = s.VoucherCache.PutVouchers(ctx, riderID, vs)
	}
	if err != nil {
		slog.WarnContext(ctx, "voucher cache not refreshed", obs.Err(err))
	}
}

// voucherFor is the voucher a quote applies: the usable one that expires first, or none.
func (s *Service) voucherFor(ctx context.Context, riderID string, now time.Time) *domain.Voucher {
	if s.VoucherCache == nil || riderID == "" {
		return nil
	}
	vs, err := s.VoucherCache.Vouchers(ctx, riderID)
	if err != nil {
		slog.WarnContext(ctx, "voucher cache unavailable; quoting without a voucher", obs.Err(err))
		return nil
	}
	for _, v := range vs { // stored first to expire first
		if v.Usable(now) {
			return &v
		}
	}
	return nil
}

// voucherBooked follows a booking's voucher (consumer prc-voucher, TripRequested): name the
// trip on the quote's reservation or, for a booking verified locally while ClaimQuote was
// down, reserve it now. If it was meanwhile used elsewhere the shown price still stands
// (RID-BR-04); see TSD §5.3.
func (s *Service) voucherBooked(ctx context.Context, e TripRequested) error {
	found, err := s.Vouchers.AttachTrip(ctx, e.EventID, e.QuoteID, e.TripID)
	if err != nil || found {
		return err
	}
	signed, ok, err := s.Quotes.Quote(ctx, e.QuoteID)
	if err != nil || !ok {
		return err
	}
	q, err := s.verify(ctx, signed)
	if apperr.KindOf(err) == apperr.FailedPrecondition {
		return nil // a quote that does not verify books no voucher; prc-promo logs it
	}
	if err != nil || q.GetVoucherId() == "" {
		return err
	}
	ok, err = s.Vouchers.ReserveForTrip(ctx, q.GetVoucherId(), q.GetQuoteId(), e.TripID, s.now())
	if err != nil {
		return err
	}
	if !ok {
		slog.WarnContext(ctx, "booked voucher no longer usable; the shown price stands", obs.TripID(e.TripID),
			"voucher_id", q.GetVoucherId())
	}
	s.refreshVouchers(ctx, e.RiderID)
	return nil
}

// VoucherTrip handles the trip events vouchers follow (consumer prc-voucher): a booking
// names or reserves the voucher; a final fare consumes what it used; a cancellation gives
// it back.
func (s *Service) VoucherTrip(ctx context.Context, eventID, tripID string, consume bool, used int64) error {
	rider, err := s.Vouchers.Settle(ctx, eventID, tripID, consume, used, s.now())
	if err == nil && rider != "" {
		s.refreshVouchers(ctx, rider)
	}
	return err
}

// VoucherBooked is voucherBooked for the consumer.
func (s *Service) VoucherBooked(ctx context.Context, e TripRequested) error {
	return s.voucherBooked(ctx, e)
}

// ExpireVouchers expires due vouchers (a periodic job on one pod). It catches up on its
// own: it takes whatever is due.
func (s *Service) ExpireVouchers(ctx context.Context) (int, error) {
	n := 0
	for {
		riders, err := s.Vouchers.Expire(ctx, s.now(), 200)
		if err != nil {
			return n, err
		}
		for _, r := range riders {
			s.refreshVouchers(ctx, r)
		}
		n += len(riders)
		if len(riders) < 200 {
			if n > 0 {
				slog.InfoContext(ctx, "vouchers expired", "count", n)
			}
			return n, nil
		}
	}
}

// ListVouchers is a rider's vouchers (rider-bff).
func (s *Service) ListVouchers(ctx context.Context, riderID string) ([]domain.Voucher, error) {
	return s.Vouchers.List(ctx, riderID)
}

// ReasonVoucherNotConvertible: the refund has no voucher that is issued, unused and
// unexpired, so it cannot become a bank transfer (PAY-BR-31).
const ReasonVoucherNotConvertible = "VOUCHER_NOT_CONVERTIBLE"

// CancelVoucher cancels a refund's voucher for payments, which then sends the refund by
// bank transfer.
func (s *Service) CancelVoucher(ctx context.Context, refundID, riderID string) (domain.Voucher, error) {
	if uuid.Validate(refundID) != nil || uuid.Validate(riderID) != nil {
		return domain.Voucher{}, apperr.New(apperr.Invalid, "", "refund_id and rider_id are UUIDs")
	}
	v, ok, err := s.Vouchers.Cancel(ctx, refundID, riderID, s.now())
	if err != nil {
		return v, err
	}
	if !ok {
		return v, apperr.New(apperr.FailedPrecondition, ReasonVoucherNotConvertible,
			"only an issued, unused and unexpired voucher can become a bank transfer")
	}
	slog.InfoContext(ctx, "voucher cancelled for a bank transfer", "refund_id", refundID, "voucher_id", v.ID)
	s.refreshVouchers(ctx, riderID)
	return v, nil
}
