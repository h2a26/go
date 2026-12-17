package api

import (
	"context"

	"github.com/h2a26/go/gen/openapi/riderapi"
	identityv1 "github.com/h2a26/go/gen/rh/identity/v1"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
)

// --- step-up and the payout account (identity TSD §5.5, payments TSD §5.14) ----------------

func (a *API) StartStepUp(ctx context.Context, r riderapi.StartStepUpRequestObject) (riderapi.StartStepUpResponseObject, error) {
	res, err := a.Identity.StartStepUp(ctx, &identityv1.StartStepUpRequest{Purpose: string(r.Body.Purpose),
		Lang: str((*string)(r.Body.Lang))})
	if err != nil {
		return nil, err
	}
	return riderapi.StartStepUp200JSONResponse{ChallengeId: res.GetChallengeId(), Channel: res.GetChannel(),
		ExpiresAtMs: res.GetExpiresAtMs(), ResendAfterMs: res.GetResendAfterMs()}, nil
}

func (a *API) VerifyStepUp(ctx context.Context, r riderapi.VerifyStepUpRequestObject) (riderapi.VerifyStepUpResponseObject, error) {
	res, err := a.Identity.CompleteStepUp(ctx, &identityv1.CompleteStepUpRequest{ChallengeId: r.Body.ChallengeId, Code: r.Body.Code})
	if err != nil {
		return nil, err
	}
	return riderapi.VerifyStepUp200JSONResponse{AccessToken: res.GetAccessToken(), ExpiresAtMs: res.GetExpiresAtMs(),
		Purpose: res.GetPurpose()}, nil
}

func bankView(b *paymentsv1.BankAccount) riderapi.BankAccountView {
	if b == nil {
		return riderapi.BankAccountView{HasAccount: false}
	}
	v := riderapi.BankAccountView{HasAccount: true, BankCode: ptr(b.GetBankCode()), BankName: ptr(b.GetBankName()),
		Last4: ptr(b.GetLast4()), State: ptr(b.GetState()), CoolOffUntilMs: ptr(b.GetCoolOffUntilMs())}
	if b.GetHolderName() != "" {
		v.HolderName = ptr(b.GetHolderName())
	}
	return v
}

func (a *API) GetBankAccount(ctx context.Context, _ riderapi.GetBankAccountRequestObject) (riderapi.GetBankAccountResponseObject, error) {
	res, err := a.Payments.GetBankAccount(ctx, &paymentsv1.GetBankAccountRequest{})
	if err != nil {
		return nil, err
	}
	return riderapi.GetBankAccount200JSONResponse(bankView(res.GetAccount())), nil
}

func (a *API) PutBankAccount(ctx context.Context, r riderapi.PutBankAccountRequestObject) (riderapi.PutBankAccountResponseObject, error) {
	res, err := a.Payments.SetBankAccount(ctx, &paymentsv1.SetBankAccountRequest{BankCode: r.Body.BankCode,
		AccountNumber: r.Body.AccountNumber})
	if err != nil {
		return nil, err
	}
	v := bankView(res.GetAccount())
	changed := res.GetChanged()
	v.Changed = &changed
	return riderapi.PutBankAccount200JSONResponse(v), nil
}

func ptr[T any](v T) *T { return &v }
