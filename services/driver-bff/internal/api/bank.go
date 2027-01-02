package api

import (
	"context"

	"github.com/h2a26/go/gen/openapi/driverapi"
	identityv1 "github.com/h2a26/go/gen/rh/identity/v1"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/bffkit"
)

// --- step-up and the payout account (identity TSD §5.5, payments TSD §5.14) ----------------

func (a *API) StartStepUp(ctx context.Context, r driverapi.StartStepUpRequestObject) (driverapi.StartStepUpResponseObject, error) {
	res, err := a.Identity.StartStepUp(ctx, &identityv1.StartStepUpRequest{Purpose: string(r.Body.Purpose),
		Lang: bffkit.Val((*string)(r.Body.Lang))})
	if err != nil {
		return nil, err
	}
	return driverapi.StartStepUp200JSONResponse{ChallengeId: res.GetChallengeId(), Channel: res.GetChannel(),
		ExpiresAtMs: res.GetExpiresAtMs(), ResendAfterMs: res.GetResendAfterMs()}, nil
}

func (a *API) VerifyStepUp(ctx context.Context, r driverapi.VerifyStepUpRequestObject) (driverapi.VerifyStepUpResponseObject, error) {
	res, err := a.Identity.CompleteStepUp(ctx, &identityv1.CompleteStepUpRequest{ChallengeId: r.Body.ChallengeId, Code: r.Body.Code})
	if err != nil {
		return nil, err
	}
	return driverapi.VerifyStepUp200JSONResponse{AccessToken: res.GetAccessToken(), ExpiresAtMs: res.GetExpiresAtMs(),
		Purpose: res.GetPurpose()}, nil
}

func bankView(b *paymentsv1.BankAccount) driverapi.BankAccountView {
	if b == nil {
		return driverapi.BankAccountView{HasAccount: false}
	}
	v := driverapi.BankAccountView{HasAccount: true, BankCode: new(b.GetBankCode()), BankName: new(b.GetBankName()),
		Last4: new(b.GetLast4()), State: new(b.GetState()), CoolOffUntilMs: new(b.GetCoolOffUntilMs())}
	if b.GetHolderName() != "" {
		v.HolderName = new(b.GetHolderName())
	}
	return v
}

func (a *API) GetBankAccount(ctx context.Context, _ driverapi.GetBankAccountRequestObject) (driverapi.GetBankAccountResponseObject, error) {
	res, err := a.Payments.GetBankAccount(ctx, &paymentsv1.GetBankAccountRequest{})
	if err != nil {
		return nil, err
	}
	return driverapi.GetBankAccount200JSONResponse(bankView(res.GetAccount())), nil
}

func (a *API) PutBankAccount(ctx context.Context, r driverapi.PutBankAccountRequestObject) (driverapi.PutBankAccountResponseObject, error) {
	res, err := a.Payments.SetBankAccount(ctx, &paymentsv1.SetBankAccountRequest{BankCode: r.Body.BankCode,
		AccountNumber: r.Body.AccountNumber})
	if err != nil {
		return nil, err
	}
	v := bankView(res.GetAccount())
	changed := res.GetChanged()
	v.Changed = &changed
	return driverapi.PutBankAccount200JSONResponse(v), nil
}

// driverStatus is what the driver sees of a payout's state; a hold shows only as on hold.
func driverStatus(p *paymentsv1.Payout) (string, *string) {
	switch p.GetState() {
	case "PAID":
		return "PAID", nil
	case "CREATED", "SUBMITTED":
		return "ON_THE_WAY", nil
	case "NETTED":
		return "NETTED", nil
	case "FAILED", "CANCELLED":
		return "FAILED", nil
	case "RETURNED":
		return "RETURNED", nil
	}
	why := p.GetSkipReason()
	if why == "HOLD" {
		why = "ON_HOLD"
	}
	return "NOT_PAID", new(why)
}

func (a *API) ListPayouts(ctx context.Context, r driverapi.ListPayoutsRequestObject) (driverapi.ListPayoutsResponseObject, error) {
	req := &paymentsv1.ListPayoutsRequest{DriverId: me(ctx).UserID}
	if r.Params.Limit != nil {
		req.Limit = int32(*r.Params.Limit) //nolint:gosec // the spec caps it at 100
	}
	res, err := a.Payments.ListPayouts(ctx, req)
	if err != nil {
		return nil, err
	}
	out := driverapi.PayoutList{Payouts: []driverapi.Payout{}}
	for _, p := range res.GetPayouts() {
		status, why := driverStatus(p)
		v := driverapi.Payout{PayoutId: p.GetPayoutId(), Day: p.GetDay(), AvailableMinor: p.GetAvailableMinor(),
			NettingMinor: p.GetNettingMinor(), AmountMinor: p.GetAmountMinor(), Status: status, WhyNot: why}
		if p.GetLast4() != "" {
			v.Last4 = new(p.GetLast4())
		}
		if p.GetValueDate() != "" {
			v.ValueDate = new(p.GetValueDate())
		}
		out.Payouts = append(out.Payouts, v)
	}
	return driverapi.ListPayouts200JSONResponse(out), nil
}
