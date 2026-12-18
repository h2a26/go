// Package events turns trip and payment events into journals (payments-ledger TSD §4):
// group led-trip posts completions and cancellation fees, led-pay posts captures and
// refunds, led-voucher posts refund vouchers issued and expired, led-settle posts
// settlement batches and bank lines (§5.13), led-payout posts payouts reserved, paid,
// failed and returned (§5.14). Posting
// is idempotent by external_ref, so redelivery is harmless; an event no template can post
// (unbalanced, malformed) is an apperr.Invalid and goes straight to the DLQ.
package events

import (
	"context"
	"log/slog"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/protobuf/proto"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/ledger/internal/postings"
	"github.com/h2a26/go/services/ledger/internal/store"
)

// Topics the ledger consumes.
const (
	TopicTripLifecycle   = "trip.trip.lifecycle.v1"
	TopicChargeLifecycle = "payment.charge.lifecycle.v1"
	TopicPromoLifecycle  = "pricing.promo.lifecycle.v1"
	TopicSettlement      = "payment.settlement.v1"
	TopicPayout          = "payment.payout.lifecycle.v1"
)

var (
	fareFinalized  = name(&tripv1.FareFinalized{})
	tripCancelled  = name(&tripv1.TripCancelled{})
	chargeCaptured = name(&paymentsv1.ChargeCaptured{})
	refunded       = name(&paymentsv1.Refunded{})
	writtenOff     = name(&paymentsv1.ItemWrittenOff{})
	debtPaid       = name(&paymentsv1.DriverDebtPaid{})
	cbOpened       = name(&paymentsv1.ChargebackOpened{})
	cbClosed       = name(&paymentsv1.ChargebackClosed{})
	voucherIssued  = name(&pricingv1.VoucherIssued{})
	voucherExpired = name(&pricingv1.VoucherExpired{})
	batchSettled   = name(&paymentsv1.SettlementBatchReconciled{})
	bankLine       = name(&paymentsv1.BankLineReconciled{})
	payoutReq      = name(&paymentsv1.PayoutRequested{})
	payoutPaid     = name(&paymentsv1.PayoutSettled{})
	payoutFailed   = name(&paymentsv1.PayoutFailed{})
	payoutReturned = name(&paymentsv1.PayoutReturned{})
	refundSent     = name(&paymentsv1.RefundSent{})
	refundPaid     = name(&paymentsv1.RefundTransferSettled{})
	refundRedirect = name(&paymentsv1.RefundRedirected{})
	voucherCancel  = name(&pricingv1.VoucherCancelled{})
)

func name(m proto.Message) string { return string(m.ProtoReflect().Descriptor().FullName()) }

// Poster is the posting engine.
type Poster interface {
	Post(ctx context.Context, j postings.Journal) (store.Posted, error)
}

func decode(r *kgo.Record, m proto.Message) error {
	if err := proto.Unmarshal(r.Value, m); err != nil {
		return apperr.Wrap(apperr.Invalid, "", err)
	}
	return nil
}

var lag, _ = otel.Meter("github.com/h2a26/go/services/ledger").Float64Histogram("rh_ledger_posting_lag_seconds",
	metric.WithUnit("s"), metric.WithDescription("From the event's time to its journal posted"),
	metric.WithExplicitBucketBoundaries(0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 300))

func post(ctx context.Context, p Poster, j postings.Journal, attrs ...any) error {
	res, err := p.Post(ctx, j)
	if err != nil {
		return err
	}
	if !res.Replay {
		lag.Record(ctx, time.Since(j.OccurredAt).Seconds(), metric.WithAttributes(attribute.String("type", j.Type)))
	}
	slog.InfoContext(ctx, "journal posted", append(attrs, "external_ref", j.Ref, "type", j.Type, "txn_id", res.TxnID,
		"replay", res.Replay, "lines", len(j.Lines))...)
	return nil
}

// Trip handles trip.trip.lifecycle.v1 for group led-trip.
func Trip(p Poster) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		switch kafkax.Header(r, kafkax.HeaderType) {
		case fareFinalized:
			var e tripv1.FareFinalized
			if err := decode(r, &e); err != nil {
				return err
			}
			j, err := postings.Completion(&e)
			if err != nil {
				return err
			}
			if err := post(ctx, p, j, obs.TripID(e.GetTripId()), obs.DriverID(e.GetDriverId())); err != nil {
				return err
			}
			// Each journal is idempotent by its ref, so a redelivery after the first posts nothing twice.
			c, ok, err := postings.CarriedCollected(&e)
			if err != nil || !ok {
				return err
			}
			return post(ctx, p, c, obs.TripID(e.GetTripId()), obs.DriverID(e.GetDriverId()))
		case tripCancelled:
			var e tripv1.TripCancelled
			if err := decode(r, &e); err != nil {
				return err
			}
			j, ok, err := postings.Cancellation(&e)
			if err != nil || !ok {
				return err
			}
			return post(ctx, p, j, obs.TripID(e.GetTripId()), obs.DriverID(e.GetDriverId()))
		}
		return nil
	}
}

// Payments handles payment.charge.lifecycle.v1 for group led-pay.
func Payments(p Poster) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		if kafkax.Header(r, kafkax.HeaderType) == refunded {
			var e paymentsv1.Refunded
			if err := decode(r, &e); err != nil {
				return err
			}
			j, err := postings.Refund(&e)
			if err != nil {
				return err
			}
			return post(ctx, p, j, obs.TripID(e.GetTripId()), "refund_id", e.GetRefundId())
		}
		if kafkax.Header(r, kafkax.HeaderType) == writtenOff {
			var e paymentsv1.ItemWrittenOff
			if err := decode(r, &e); err != nil {
				return err
			}
			j, err := postings.WriteOff(&e)
			if err != nil {
				return err
			}
			return post(ctx, p, j, obs.TripID(e.GetTripId()))
		}
		switch kafkax.Header(r, kafkax.HeaderType) {
		case cbOpened:
			var e paymentsv1.ChargebackOpened
			if err := decode(r, &e); err != nil {
				return err
			}
			j, err := postings.ChargebackOpened(&e)
			if err != nil {
				return err
			}
			return post(ctx, p, j, "chargeback_id", e.GetChargebackId())
		case cbClosed:
			var e paymentsv1.ChargebackClosed
			if err := decode(r, &e); err != nil {
				return err
			}
			j, err := postings.ChargebackClosed(&e)
			if err != nil {
				return err
			}
			return post(ctx, p, j, "chargeback_id", e.GetChargebackId())
		}
		if kafkax.Header(r, kafkax.HeaderType) == debtPaid {
			var e paymentsv1.DriverDebtPaid
			if err := decode(r, &e); err != nil {
				return err
			}
			j, err := postings.DebtPaid(&e)
			if err != nil {
				return err
			}
			return post(ctx, p, j, obs.DriverID(e.GetDriverId()), "checkout_id", e.GetCheckoutId())
		}
		if kafkax.Header(r, kafkax.HeaderType) != chargeCaptured {
			return nil
		}
		var e paymentsv1.ChargeCaptured
		if err := decode(r, &e); err != nil {
			return err
		}
		j, err := postings.Capture(&e)
		if err != nil {
			return err
		}
		return post(ctx, p, j, obs.TripID(e.GetTripId()), obs.PaymentID(e.GetChargeId()))
	}
}

// Vouchers handles pricing.promo.lifecycle.v1 for group led-voucher; promo events and
// VoucherConsumed (the completion posts the use) are skipped.
func Vouchers(p Poster) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		switch kafkax.Header(r, kafkax.HeaderType) {
		case voucherIssued:
			var e pricingv1.VoucherIssued
			if err := decode(r, &e); err != nil {
				return err
			}
			j, ok, err := postings.VoucherIssue(&e)
			if err != nil || !ok {
				return err
			}
			return post(ctx, p, j, "refund_id", e.GetRefundId(), "voucher_id", e.GetVoucherId())
		case voucherExpired:
			var e pricingv1.VoucherExpired
			if err := decode(r, &e); err != nil {
				return err
			}
			j, err := postings.VoucherExpiry(&e)
			if err != nil {
				return err
			}
			return post(ctx, p, j, "refund_id", e.GetRefundId(), "voucher_id", e.GetVoucherId())
		case voucherCancel:
			var e pricingv1.VoucherCancelled
			if err := decode(r, &e); err != nil {
				return err
			}
			j, err := postings.VoucherCancel(&e)
			if err != nil {
				return err
			}
			return post(ctx, p, j, "refund_id", e.GetRefundId(), "voucher_id", e.GetVoucherId())
		}
		return nil
	}
}

// Settlement handles payment.settlement.v1 for group led-settle.
func Settlement(p Poster) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		switch kafkax.Header(r, kafkax.HeaderType) {
		case batchSettled:
			var e paymentsv1.SettlementBatchReconciled
			if err := decode(r, &e); err != nil {
				return err
			}
			j, err := postings.Settlement(&e)
			if err != nil {
				return err
			}
			return post(ctx, p, j, "rail", e.GetRail(), "batch_id", e.GetBatchId())
		case bankLine:
			var e paymentsv1.BankLineReconciled
			if err := decode(r, &e); err != nil {
				return err
			}
			j, err := postings.BankLine(&e)
			if err != nil {
				return err
			}
			return post(ctx, p, j, "bank_account", e.GetAccount(), "bank_ref", e.GetBankRef())
		}
		return nil
	}
}

// Payouts handles payment.payout.lifecycle.v1 for group led-payout: payouts and
// bank-transfer refunds; BankAccountChanged is skipped.
func Payouts(p Poster) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		var j postings.Journal
		var err error
		var driver string
		switch kafkax.Header(r, kafkax.HeaderType) {
		case payoutReq:
			var e paymentsv1.PayoutRequested
			if err := decode(r, &e); err != nil {
				return err
			}
			j, err = postings.PayoutReserved(&e)
			driver = e.GetDriverId()
		case payoutPaid:
			var e paymentsv1.PayoutSettled
			if err := decode(r, &e); err != nil {
				return err
			}
			j, err = postings.PayoutPaid(&e)
			driver = e.GetDriverId()
		case payoutFailed:
			var e paymentsv1.PayoutFailed
			if err := decode(r, &e); err != nil {
				return err
			}
			j, err = postings.PayoutReversed(&e)
			driver = e.GetDriverId()
		case payoutReturned:
			var e paymentsv1.PayoutReturned
			if err := decode(r, &e); err != nil {
				return err
			}
			j, err = postings.PayoutReturned(&e)
			driver = e.GetDriverId()
		case refundSent:
			var e paymentsv1.RefundSent
			if err := decode(r, &e); err != nil {
				return err
			}
			j, err = postings.RefundSent(&e)
		case refundPaid:
			var e paymentsv1.RefundTransferSettled
			if err := decode(r, &e); err != nil {
				return err
			}
			j, err = postings.RefundTransferPaid(&e)
		case refundRedirect:
			var e paymentsv1.RefundRedirected
			if err := decode(r, &e); err != nil {
				return err
			}
			j, err = postings.RefundRedirect(&e)
		default:
			return nil
		}
		if err != nil {
			return err
		}
		if driver == "" {
			return post(ctx, p, j)
		}
		return post(ctx, p, j, obs.DriverID(driver))
	}
}
