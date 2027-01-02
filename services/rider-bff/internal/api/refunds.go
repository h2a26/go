package api

import (
	"context"

	"github.com/h2a26/go/gen/openapi/riderapi"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/bffkit"
)

// Refunds (PAY-BR-14..19). Payments checks the trip is the rider's, completed and within
// the window; an unknown or other rider's refund is 404.

func refundView(f *paymentsv1.Refund) riderapi.Refund {
	upd := f.GetUpdatedAtMs()
	return riderapi.Refund{RefundId: f.GetRefundId(), TripId: f.GetTripId(), Reason: f.GetReason(),
		LiableParty: bffkit.Opt(f.GetLiableParty()), Destination: bffkit.Opt(f.GetDestination()), AmountMinor: f.GetAmountMinor(),
		State: f.GetState(), PaymentMethod: bffkit.Opt(f.GetPaymentMethod()), Note: bffkit.Opt(f.GetNote()), CreatedAtMs: f.GetCreatedAtMs(),
		UpdatedAtMs: &upd}
}

func (a *API) GetRefundReasons(ctx context.Context, _ riderapi.GetRefundReasonsRequestObject) (riderapi.GetRefundReasonsResponseObject, error) {
	res, err := a.Payments.ListRefundReasons(ctx, &paymentsv1.ListRefundReasonsRequest{Audience: "RIDER"})
	if err != nil {
		return nil, err
	}
	out := riderapi.GetRefundReasons200JSONResponse{}
	out.Reasons = make([]struct {
		Code       string  `json:"code"`
		FareReview *string `json:"fare_review,omitempty"`
	}, 0, len(res.GetReasons()))
	for _, r := range res.GetReasons() {
		out.Reasons = append(out.Reasons, struct {
			Code       string  `json:"code"`
			FareReview *string `json:"fare_review,omitempty"`
		}{Code: r.GetCode(), FareReview: bffkit.Opt(r.GetFareReview())})
	}
	return out, nil
}

func (a *API) RequestRefund(ctx context.Context, r riderapi.RequestRefundRequestObject) (riderapi.RequestRefundResponseObject, error) {
	note := ""
	if r.Body.Note != nil {
		note = *r.Body.Note
	}
	res, err := a.Payments.RequestRefund(ctx, &paymentsv1.RequestRefundRequest{RequestId: bffkit.RequestID(ctx),
		TripId: r.TripId.String(), RiderId: who(ctx).UserID, Reason: r.Body.Reason, Note: note})
	if err != nil {
		return nil, err
	}
	return riderapi.RequestRefund200JSONResponse(refundView(res.GetRefund())), nil
}

func (a *API) GetRefund(ctx context.Context, r riderapi.GetRefundRequestObject) (riderapi.GetRefundResponseObject, error) {
	res, err := a.Payments.GetRefund(ctx, &paymentsv1.GetRefundRequest{RefundId: r.RefundId.String()})
	if err != nil {
		return nil, err
	}
	return riderapi.GetRefund200JSONResponse(refundView(res.GetRefund())), nil
}

// ConvertRefundToBank turns an unused refund voucher into a bank transfer (PAY-BR-31).
func (a *API) ConvertRefundToBank(ctx context.Context, r riderapi.ConvertRefundToBankRequestObject) (riderapi.ConvertRefundToBankResponseObject, error) {
	res, err := a.Payments.ConvertRefundToBank(ctx, &paymentsv1.ConvertRefundToBankRequest{RefundId: r.RefundId.String(),
		RiderId: who(ctx).UserID})
	if err != nil {
		return nil, err
	}
	return riderapi.ConvertRefundToBank200JSONResponse(refundView(res.GetRefund())), nil
}

func (a *API) ListVouchers(ctx context.Context, _ riderapi.ListVouchersRequestObject) (riderapi.ListVouchersResponseObject, error) {
	res, err := a.Pricing.ListVouchers(ctx, &pricingv1.ListVouchersRequest{RiderId: who(ctx).UserID})
	if err != nil {
		return nil, err
	}
	out := riderapi.ListVouchers200JSONResponse{Vouchers: []riderapi.Voucher{}}
	for _, v := range res.GetVouchers() {
		x := riderapi.Voucher{VoucherId: v.GetVoucherId(), AmountMinor: v.GetAmountMinor(), State: v.GetState(),
			ExpiresAtMs: v.GetExpiresAtMs(), TripId: bffkit.Opt(v.GetTripId())}
		if u := v.GetUsedMinor(); u > 0 {
			x.UsedMinor = &u
		}
		out.Vouchers = append(out.Vouchers, x)
	}
	return out, nil
}
