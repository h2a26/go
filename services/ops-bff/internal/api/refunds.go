package api

import (
	"context"

	"github.com/h2a26/go/gen/openapi/opsapi"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/bffkit"
)

// Refunds (OPS-FR-04, payments-ledger TSD §5.9). Limits by role and "not your own
// request" are enforced by payments; the console only routes and audits.

func refundView(f *paymentsv1.Refund) opsapi.Refund {
	upd := f.GetUpdatedAtMs()
	return opsapi.Refund{RefundId: f.GetRefundId(), TripId: f.GetTripId(), RiderId: bffkit.Opt(f.GetRiderId()),
		DriverId: bffkit.Opt(f.GetDriverId()), Reason: f.GetReason(), LiableParty: bffkit.Opt(f.GetLiableParty()),
		Destination: bffkit.Opt(f.GetDestination()), AmountMinor: f.GetAmountMinor(), State: f.GetState(),
		PaymentMethod: bffkit.Opt(f.GetPaymentMethod()), RequestedBy: bffkit.Opt(f.GetRequestedBy()), Note: bffkit.Opt(f.GetNote()),
		CreatedAtMs: f.GetCreatedAtMs(), UpdatedAtMs: &upd, ParamsVersion: bffkit.Opt(f.GetParamsVersion())}
}

func refundList(fs []*paymentsv1.Refund) opsapi.RefundList {
	out := opsapi.RefundList{Refunds: []opsapi.Refund{}}
	for _, f := range fs {
		out.Refunds = append(out.Refunds, refundView(f))
	}
	return out
}

func (a *API) ListTripRefunds(ctx context.Context, r opsapi.ListTripRefundsRequestObject) (opsapi.ListTripRefundsResponseObject, error) {
	res, err := a.Payments.ListRefunds(ctx, &paymentsv1.ListRefundsRequest{TripId: r.TripId.String()})
	if err != nil {
		return nil, err
	}
	return opsapi.ListTripRefunds200JSONResponse(refundList(res.GetRefunds())), nil
}

func (a *API) GetRefundQueue(ctx context.Context, r opsapi.GetRefundQueueRequestObject) (opsapi.GetRefundQueueResponseObject, error) {
	var limit int32
	if r.Params.Limit != nil {
		limit = int32(*r.Params.Limit) //nolint:gosec // the spec caps it at 200
	}
	res, err := a.Payments.ListRefunds(ctx, &paymentsv1.ListRefundsRequest{Limit: limit})
	if err != nil {
		return nil, err
	}
	return opsapi.GetRefundQueue200JSONResponse(refundList(res.GetRefunds())), nil
}

func (a *API) GetRefund(ctx context.Context, r opsapi.GetRefundRequestObject) (opsapi.GetRefundResponseObject, error) {
	res, err := a.Payments.GetRefund(ctx, &paymentsv1.GetRefundRequest{RefundId: r.RefundId.String()})
	if err != nil {
		return nil, err
	}
	return opsapi.GetRefund200JSONResponse(refundView(res.GetRefund())), nil
}

func (a *API) CreateRefund(ctx context.Context, r opsapi.CreateRefundRequestObject) (opsapi.CreateRefundResponseObject, error) {
	id, b := r.TripId.String(), r.Body
	var out *paymentsv1.Refund
	_, err := a.act(ctx, action{Name: "refund.request", SubjectType: "TRIP", SubjectID: id, Reason: b.Reason,
		Note: bffkit.Val(b.Note)}, func(ctx context.Context) (map[string]string, error) {
		res, err := a.Payments.RequestRefund(ctx, &paymentsv1.RequestRefundRequest{RequestId: bffkit.RequestID(ctx), TripId: id,
			Reason: b.Reason, AmountMinor: bffkit.Val(b.AmountMinor), Note: bffkit.Val(b.Note)})
		if err != nil {
			return nil, err
		}
		out = res.GetRefund()
		return map[string]string{"refund_id": out.GetRefundId(), "state": out.GetState()}, nil
	})
	if err != nil {
		return nil, err
	}
	return opsapi.CreateRefund200JSONResponse(refundView(out)), nil
}

func (a *API) ReviewRefund(ctx context.Context, r opsapi.ReviewRefundRequestObject) (opsapi.ReviewRefundResponseObject, error) {
	id, b := r.RefundId.String(), r.Body
	req := &paymentsv1.ReviewRefundRequest{RefundId: id, Decision: string(b.Decision), AmountMinor: bffkit.Val(b.AmountMinor),
		Note: bffkit.Val(b.Note)}
	if b.Destination != nil {
		req.Destination = string(*b.Destination)
	}
	if b.LiableParty != nil {
		req.LiableParty = string(*b.LiableParty)
	}
	var out *paymentsv1.Refund
	_, err := a.act(ctx, action{Name: "refund.review", SubjectType: "REFUND", SubjectID: id, Reason: string(b.Decision),
		Note: bffkit.Val(b.Note)}, func(ctx context.Context) (map[string]string, error) {
		res, err := a.Payments.ReviewRefund(ctx, req)
		if err != nil {
			return nil, err
		}
		out = res.GetRefund()
		return map[string]string{"state": out.GetState(), "destination": out.GetDestination()}, nil
	})
	if err != nil {
		return nil, err
	}
	return opsapi.ReviewRefund200JSONResponse(refundView(out)), nil
}
