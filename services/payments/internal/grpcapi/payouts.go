package grpcapi

import (
	"context"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/services/payments/internal/payouts"
)

func bankAccountProto(a payouts.Account) *paymentsv1.BankAccount {
	b := &paymentsv1.BankAccount{BankCode: a.BankCode, BankName: payouts.Banks[a.BankCode], Last4: a.Last4, State: a.State,
		CoolOffUntilMs: a.CoolOffUntil.UnixMilli(), AddedAtMs: a.AddedAt.UnixMilli()}
	if a.OwnerType == payouts.OwnerRider {
		b.HolderName = a.Holder
	}
	return b
}

func (s *Server) GetBankAccount(ctx context.Context, _ *paymentsv1.GetBankAccountRequest) (*paymentsv1.GetBankAccountResponse, error) {
	a, ok, err := s.Payouts.GetBankAccount(ctx)
	if err != nil || !ok {
		return &paymentsv1.GetBankAccountResponse{}, err
	}
	return &paymentsv1.GetBankAccountResponse{Account: bankAccountProto(a)}, nil
}

func (s *Server) SetBankAccount(ctx context.Context, r *paymentsv1.SetBankAccountRequest) (*paymentsv1.SetBankAccountResponse, error) {
	a, changed, err := s.Payouts.SetBankAccount(ctx, r.GetBankCode(), r.GetAccountNumber())
	if err != nil {
		return nil, err
	}
	return &paymentsv1.SetBankAccountResponse{Account: bankAccountProto(a), Changed: changed}, nil
}
