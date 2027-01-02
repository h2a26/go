package api

import (
	"context"
	"encoding/json"

	"github.com/h2a26/go/gen/openapi/opsapi"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/bffkit"
)

// Chargebacks are Finance's (PAY-BR-33, 34): the list, one case with its evidence pack, and
// the two audited answers.

func chargebackView(c *paymentsv1.Chargeback) opsapi.Chargeback {
	out := opsapi.Chargeback{ChargebackId: c.GetChargebackId(), CaseId: c.GetCaseId(), Psp: c.GetPsp(), PaymentRef: c.GetPaymentRef(),
		ChargeId: bffkit.Opt(c.GetChargeId()), TripId: bffkit.Opt(c.GetTripId()), RiderId: bffkit.Opt(c.GetRiderId()),
		MethodId: bffkit.Opt(c.GetMethodId()), AmountMinor: c.GetAmountMinor(), FeeMinor: c.GetFeeMinor(), Reason: c.GetReason(),
		State: c.GetState(), DueAtMs: c.GetDueAtMs(), SubmitAtMs: c.GetSubmitAtMs(), AnsweredBy: bffkit.Opt(c.GetAnsweredBy()),
		OpenedAtMs: c.GetOpenedAtMs()}
	if at := c.GetClosedAtMs(); at != 0 {
		out.ClosedAtMs = &at
	}
	if raw := c.GetEvidenceJson(); raw != "" {
		var pack map[string]any
		if json.Unmarshal([]byte(raw), &pack) == nil {
			out.Evidence = &pack
		}
	}
	return out
}

func (a *API) ListChargebacks(ctx context.Context, r opsapi.ListChargebacksRequestObject) (opsapi.ListChargebacksResponseObject, error) {
	res, err := a.Payments.ListChargebacks(ctx, &paymentsv1.ListChargebacksRequest{State: bffkit.Val(r.Params.State),
		Limit: limit32(r.Params.Limit)})
	if err != nil {
		return nil, err
	}
	out := opsapi.ChargebackList{Chargebacks: []opsapi.Chargeback{}}
	for _, c := range res.GetChargebacks() {
		out.Chargebacks = append(out.Chargebacks, chargebackView(c))
	}
	return opsapi.ListChargebacks200JSONResponse(out), nil
}

func (a *API) GetChargeback(ctx context.Context, r opsapi.GetChargebackRequestObject) (opsapi.GetChargebackResponseObject, error) {
	res, err := a.Payments.GetChargeback(ctx, &paymentsv1.GetChargebackRequest{ChargebackId: r.ChargebackId.String()})
	if err != nil {
		return nil, err
	}
	return opsapi.GetChargeback200JSONResponse(chargebackView(res.GetChargeback())), nil
}

func (a *API) SubmitChargeback(ctx context.Context, r opsapi.SubmitChargebackRequestObject) (opsapi.SubmitChargebackResponseObject, error) {
	id := r.ChargebackId.String()
	var out *paymentsv1.Chargeback
	_, err := a.act(ctx, action{Name: "chargeback.submit", SubjectType: "CHARGEBACK", SubjectID: id},
		func(ctx context.Context) (map[string]string, error) {
			res, err := a.Payments.SubmitChargeback(ctx, &paymentsv1.SubmitChargebackRequest{ChargebackId: id})
			if err != nil {
				return nil, err
			}
			out = res.GetChargeback()
			return map[string]string{"state": out.GetState(), "case": out.GetCaseId()}, nil
		})
	if err != nil {
		return nil, err
	}
	return opsapi.SubmitChargeback200JSONResponse(chargebackView(out)), nil
}

func (a *API) AcceptChargeback(ctx context.Context, r opsapi.AcceptChargebackRequestObject) (opsapi.AcceptChargebackResponseObject, error) {
	id := r.ChargebackId.String()
	var out *paymentsv1.Chargeback
	_, err := a.act(ctx, action{Name: "chargeback.accept", SubjectType: "CHARGEBACK", SubjectID: id},
		func(ctx context.Context) (map[string]string, error) {
			res, err := a.Payments.AcceptChargeback(ctx, &paymentsv1.AcceptChargebackRequest{ChargebackId: id})
			if err != nil {
				return nil, err
			}
			out = res.GetChargeback()
			return map[string]string{"state": out.GetState(), "case": out.GetCaseId()}, nil
		})
	if err != nil {
		return nil, err
	}
	return opsapi.AcceptChargeback200JSONResponse(chargebackView(out)), nil
}
