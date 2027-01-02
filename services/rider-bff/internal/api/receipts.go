package api

import (
	"context"

	riderapi "github.com/h2a26/go/gen/openapi/riderapi"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/bffkit"
)

// ReasonReceiptNotReady: the trip has no final fare yet.
const ReasonReceiptNotReady = "RECEIPT_NOT_READY"

// GetTripReceipt composes the in-app receipt (PAY-FR-09) from trip's final fare lines and
// payments' charge state and refunds (bffs TSD §3); nothing is stored.
func (a *API) GetTripReceipt(ctx context.Context, r riderapi.GetTripReceiptRequestObject) (riderapi.GetTripReceiptResponseObject, error) {
	t, err := a.ownTrip(ctx, r.TripId.String())
	if err != nil {
		return nil, err
	}
	b := t.GetFinalBreakdown()
	if t.GetState() != "COMPLETED" || b == nil {
		return nil, apperr.New(apperr.FailedPrecondition, ReasonReceiptNotReady, "the trip has no final fare yet")
	}
	pay, err := a.Payments.GetTripPayment(ctx, &paymentsv1.GetTripPaymentRequest{TripId: t.GetTripId()})
	if err != nil {
		return nil, err
	}
	refunds, err := a.Payments.ListRefunds(ctx, &paymentsv1.ListRefundsRequest{TripId: t.GetTripId()})
	if err != nil {
		return nil, err
	}
	l := b.GetRider()
	out := riderapi.GetTripReceipt200JSONResponse{TripId: t.GetTripId(), CompletedAtMs: t.GetCompletedAtMs(),
		PaymentMethod: "CARD", TotalMinor: b.GetRiderTotalMinor(), PaymentStatus: pay.GetStatus(),
		Lines: []riderapi.ReceiptLine{}, Refunds: []riderapi.ReceiptRefund{}}
	if t.GetPaymentMethod() == "CASH" || t.GetPaymentMethod() == "" {
		out.PaymentMethod = "CASH"
	}
	for _, x := range []struct {
		code   string
		amount int64
	}{
		{"FARE", l.GetBaseMinor() + l.GetDistanceMinor() + l.GetTimeMinor() + l.GetMinimumAdjustmentMinor()},
		{"SURGE", l.GetSurgeMinor()},
		{"BOOKING_FEE", l.GetBookingFeeMinor()},
		{"TOLLS", l.GetTollsMinor()},
		{"SURCHARGES", l.GetSurchargesMinor()},
		{"WAITING", l.GetWaitingMinor()},
		{"PROMO", -l.GetPromoMinor()},
		{"ROUNDING", l.GetRoundingMinor()},
		{"CARRIED_FEES", l.GetCarriedMinor()},
		{"VOUCHER", -l.GetVoucherMinor()},
	} {
		if x.amount != 0 {
			out.Lines = append(out.Lines, riderapi.ReceiptLine{Code: x.code, AmountMinor: x.amount})
		}
	}
	for _, f := range refunds.GetRefunds() {
		out.Refunds = append(out.Refunds, riderapi.ReceiptRefund{RefundId: f.GetRefundId(), State: f.GetState(),
			AmountMinor: f.GetAmountMinor(), Destination: bffkit.Opt(f.GetDestination())})
		if f.GetState() == "PAID" {
			out.RefundedMinor += f.GetAmountMinor()
		}
	}
	return out, nil
}
