package api

import (
	"context"

	"github.com/h2a26/go/gen/openapi/opsapi"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/bffkit"
)

// Payouts for Finance and the safety lead (PAY-BR-28, 29; payments-ledger TSD §5.14):
// the daily batch with each driver's payout or why it was skipped, and holds. Payments
// enforces the two-person release; the console routes and audits.

func (a *API) ListPayouts(ctx context.Context, r opsapi.ListPayoutsRequestObject) (opsapi.ListPayoutsResponseObject, error) {
	req := &paymentsv1.ListPayoutsRequest{Limit: limit32(r.Params.Limit)}
	if r.Params.Day != nil {
		req.Day = r.Params.Day.String()
	}
	if r.Params.DriverId != nil {
		req.DriverId = r.Params.DriverId.String()
	}
	res, err := a.Payments.ListPayouts(ctx, req)
	if err != nil {
		return nil, err
	}
	out := opsapi.PayoutList{Payouts: []opsapi.Payout{}}
	for _, p := range res.GetPayouts() {
		out.Payouts = append(out.Payouts, opsapi.Payout{PayoutId: p.GetPayoutId(), DriverId: p.GetDriverId(), Day: p.GetDay(),
			AvailableMinor: p.GetAvailableMinor(), NettingMinor: p.GetNettingMinor(), AmountMinor: p.GetAmountMinor(),
			State: p.GetState(), SkipReason: bffkit.Opt(p.GetSkipReason()), FailureReason: bffkit.Opt(p.GetFailureReason()),
			BankCode: bffkit.Opt(p.GetBankCode()), Last4: bffkit.Opt(p.GetLast4()), FeeMinor: bffkit.Opt(p.GetFeeMinor()),
			ValueDate: bffkit.Opt(p.GetValueDate()), CreatedAtMs: p.GetCreatedAtMs(), PaidAtMs: bffkit.Opt(p.GetPaidAtMs())})
	}
	if b := res.GetBatch(); b != nil {
		out.Batch = &opsapi.PayoutBatch{Day: b.GetDay(), CreatedAtMs: b.GetCreatedAtMs(), Drivers: int(b.GetDrivers()),
			Created: int(b.GetCreated()), Skipped: int(b.GetSkipped()), AmountMinor: b.GetAmountMinor(), NettingMinor: b.GetNettingMinor()}
	}
	return opsapi.ListPayouts200JSONResponse(out), nil
}

func payoutHoldView(h *paymentsv1.PayoutHold) opsapi.PayoutHold {
	return opsapi.PayoutHold{HoldId: h.GetHoldId(), DriverId: h.GetDriverId(), Source: h.GetSource(), Reason: h.GetReason(),
		Note: bffkit.Opt(h.GetNote()), PlacedBy: h.GetPlacedBy(), PlacedAtMs: h.GetPlacedAtMs(), State: h.GetState(),
		ReleaseRequestedBy: bffkit.Opt(h.GetReleaseRequestedBy()), ReleaseNote: bffkit.Opt(h.GetReleaseNote()), ReleasedBy: bffkit.Opt(h.GetReleasedBy()),
		ReleasedAtMs: bffkit.Opt(h.GetReleasedAtMs()), ExternalRef: bffkit.Opt(h.GetExternalRef())}
}

func (a *API) ListPayoutHolds(ctx context.Context, r opsapi.ListPayoutHoldsRequestObject) (opsapi.ListPayoutHoldsResponseObject, error) {
	req := &paymentsv1.ListHoldsRequest{State: bffkit.Val(r.Params.State), Limit: limit32(r.Params.Limit)}
	if r.Params.DriverId != nil {
		req.DriverId = r.Params.DriverId.String()
	}
	res, err := a.Payments.ListHolds(ctx, req)
	if err != nil {
		return nil, err
	}
	out := opsapi.PayoutHoldList{Holds: []opsapi.PayoutHold{}}
	for _, h := range res.GetHolds() {
		out.Holds = append(out.Holds, payoutHoldView(h))
	}
	return opsapi.ListPayoutHolds200JSONResponse(out), nil
}

func (a *API) PlacePayoutHold(ctx context.Context, r opsapi.PlacePayoutHoldRequestObject) (opsapi.PlacePayoutHoldResponseObject, error) {
	b := r.Body
	driver := b.DriverId.String()
	var out *paymentsv1.PayoutHold
	_, err := a.act(ctx, action{Name: "payout.hold.place", SubjectType: "DRIVER", SubjectID: driver, Reason: b.Reason, Note: b.Note},
		func(ctx context.Context) (map[string]string, error) {
			res, err := a.Payments.PlaceHold(ctx, &paymentsv1.PlaceHoldRequest{DriverId: driver, Reason: b.Reason, Note: b.Note})
			if err != nil {
				return nil, err
			}
			out = res.GetHold()
			return map[string]string{"hold": out.GetHoldId(), "source": out.GetSource()}, nil
		})
	if err != nil {
		return nil, err
	}
	return opsapi.PlacePayoutHold200JSONResponse(payoutHoldView(out)), nil
}

func (a *API) RequestPayoutHoldRelease(ctx context.Context, r opsapi.RequestPayoutHoldReleaseRequestObject) (opsapi.RequestPayoutHoldReleaseResponseObject, error) {
	id := r.HoldId.String()
	var out *paymentsv1.PayoutHold
	_, err := a.act(ctx, action{Name: "payout.hold.release_request", SubjectType: "PAYOUT_HOLD", SubjectID: id, Note: r.Body.Note},
		func(ctx context.Context) (map[string]string, error) {
			res, err := a.Payments.RequestHoldRelease(ctx, &paymentsv1.RequestHoldReleaseRequest{HoldId: id, Note: r.Body.Note})
			if err != nil {
				return nil, err
			}
			out = res.GetHold()
			return map[string]string{"driver": out.GetDriverId(), "state": out.GetState()}, nil
		})
	if err != nil {
		return nil, err
	}
	return opsapi.RequestPayoutHoldRelease200JSONResponse(payoutHoldView(out)), nil
}

func (a *API) ApprovePayoutHoldRelease(ctx context.Context, r opsapi.ApprovePayoutHoldReleaseRequestObject) (opsapi.ApprovePayoutHoldReleaseResponseObject, error) {
	id := r.HoldId.String()
	var out *paymentsv1.PayoutHold
	_, err := a.act(ctx, action{Name: "payout.hold.release_approve", SubjectType: "PAYOUT_HOLD", SubjectID: id},
		func(ctx context.Context) (map[string]string, error) {
			res, err := a.Payments.ApproveHoldRelease(ctx, &paymentsv1.ApproveHoldReleaseRequest{HoldId: id})
			if err != nil {
				return nil, err
			}
			out = res.GetHold()
			return map[string]string{"driver": out.GetDriverId(), "state": out.GetState()}, nil
		})
	if err != nil {
		return nil, err
	}
	return opsapi.ApprovePayoutHoldRelease200JSONResponse(payoutHoldView(out)), nil
}
