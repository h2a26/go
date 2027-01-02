package app

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/store"
)

// DriverPositionChanged re-evaluates a driver's debt after a journal touched their
// accounts (TSD §5.5). The position is re-read from the ledger, so order only avoids
// work: a transaction older than the last one applied is skipped.
func (s *Service) DriverPositionChanged(ctx context.Context, driverID, txnID string) error {
	before := ""
	if txnID == "" { // the sweep: a journal applied while it read the ledger is the newer truth
		var err error
		if _, before, err = store.Debt(ctx, s.Store.Pool, driverID); err != nil {
			return err
		}
	}
	payable, receivable, err := s.Ledger.Position(ctx, driverID)
	if err != nil {
		return err
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		prev, seen, err := store.Debt(ctx, tx, driverID)
		if err != nil {
			return err
		}
		if (txnID == "" && seen != before) || (txnID != "" && txnID < seen) { // UUIDv7 sorts by time: a later journal was applied already
			return nil
		}
		return s.applyDebt(ctx, tx, driverID, prev, payable, receivable, max(seen, txnID))
	})
}

func (s *Service) applyDebt(ctx context.Context, tx pgx.Tx, driverID string, prev domain.Debt, payable, receivable int64, txnID string) error {
	now := s.now()
	next, changed := s.params().Evaluate(prev, payable, receivable, now)
	if txnID == "" {
		txnID = "00000000-0000-0000-0000-000000000000"
	}
	if err := store.SaveDebt(ctx, tx, driverID, next, txnID, now); err != nil {
		return err
	}
	if !changed {
		return nil
	}
	e := &paymentsv1.DriverDebtStatusChanged{DriverId: driverID, CashAllowed: next.CashAllowed, OnlineBlocked: next.OnlineBlocked,
		NetDebtMinor: next.NetDebt, AtMs: now.UnixMilli()}
	if !next.OverLimitSince.IsZero() {
		e.OverLimitSinceMs = next.OverLimitSince.UnixMilli()
	}
	slog.InfoContext(ctx, "driver debt status changed", obs.DriverID(driverID), "cash_allowed", next.CashAllowed,
		"online_blocked", next.OnlineBlocked, "net_debt_minor", next.NetDebt)
	return outbox.Write(ctx, tx, outbox.Message{Topic: TopicAccount, Key: driverID, Payload: e})
}

// SweepDebt re-evaluates drivers above the limit who are not yet blocked: time alone
// blocks them after PAY-P-06. It returns how many it looked at.
func (s *Service) SweepDebt(ctx context.Context) (int, error) {
	ids, err := store.OverLimit(ctx, s.Store.Pool, 500)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		if err := s.DriverPositionChanged(ctx, id, ""); err != nil {
			slog.ErrorContext(ctx, "driver debt not re-evaluated; tried again next time", "driver_id", id, "error", err)
			continue
		}
		n++
	}
	return n, nil
}
