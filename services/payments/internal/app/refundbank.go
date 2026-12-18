package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/store"
)

// Bank-transfer refunds (slice E3c, TSD §5.14, PAY-BR-31).

// Transfers is the payout rail's side of a refund: payouts.Service.
type Transfers interface {
	HasActiveAccount(ctx context.Context, q store.Q, ownerType, ownerID string) (bool, error)
	TransferExists(ctx context.Context, q store.Q, refundID string) (bool, error)
	CreateRefundTransfer(ctx context.Context, tx pgx.Tx, refundID, riderID string, amount int64, origin string, now time.Time) error
}

// Vouchers is pricing's CancelVoucher.
type Vouchers interface {
	CancelVoucher(ctx context.Context, refundID, riderID string) error
}

// bankReady refuses a bank transfer to a rider without an active bank account.
func (s *Service) bankReady(ctx context.Context, riderID string) error {
	if s.Transfers == nil {
		return apperr.New(apperr.FailedPrecondition, domain.ReasonRefundDestination, "bank transfers are not available")
	}
	ok, err := s.Transfers.HasActiveAccount(ctx, s.Store.Pool, "RIDER", riderID)
	if err != nil {
		return err
	}
	if !ok {
		return apperr.New(apperr.FailedPrecondition, domain.ReasonNoBankAccount, "the rider has no active bank account")
	}
	return nil
}

// ConvertRefundToBank turns a rider's unused refund voucher into a bank transfer: pricing
// cancels the voucher (the ledger moves it back to refund_payable) and the refund is sent
// as an agent's bank transfer is. Once only: a transfer that failed stays a voucher. A
// replay after the conversion returns the refund as it is.
func (s *Service) ConvertRefundToBank(ctx context.Context, refundID, riderID string) (*store.Refund, error) {
	if uuid.Validate(refundID) != nil {
		return nil, notFound()
	}
	if s.Transfers == nil || s.Vouchers == nil {
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonVoucherNotConvertible, "bank transfers are not available")
	}
	f, err := store.GetRefund(ctx, s.Store.Pool, refundID)
	if apperr.KindOf(err) == apperr.NotFound || (err == nil && (f.RiderID != riderID || !authn.Owns(ctx, f.RiderID))) {
		return nil, notFound()
	}
	if err != nil {
		return nil, err
	}
	sent, err := s.Transfers.TransferExists(ctx, s.Store.Pool, f.ID)
	if err != nil {
		return nil, err
	}
	switch {
	case sent && f.Destination == domain.DestBank:
		return f, nil
	case sent || f.Destination != domain.DestVoucher || f.State != domain.RefundPaid:
		return nil, apperr.New(apperr.FailedPrecondition, domain.ReasonVoucherNotConvertible,
			"only a refund paid as a voucher, never sent to a bank, can become a bank transfer")
	}
	if err := s.bankReady(ctx, f.RiderID); err != nil {
		return nil, err
	}
	if err := s.Vouchers.CancelVoucher(ctx, f.ID, f.RiderID); err != nil {
		return nil, err
	}
	now := s.now()
	f.Destination, f.State = domain.DestBank, domain.RefundApproved
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if err := store.SaveRefund(ctx, tx, f, now); err != nil {
			return err
		}
		return s.Transfers.CreateRefundTransfer(ctx, tx, f.ID, f.RiderID, f.Amount, "CONVERTED", now)
	})
	if err != nil {
		return nil, err
	}
	slog.InfoContext(ctx, "refund voucher turned into a bank transfer", obs.TripID(f.TripID), "refund_id", f.ID,
		"amount_minor", f.Amount)
	return f, nil
}
