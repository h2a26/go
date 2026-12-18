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

func limit(n int32, def, maxN int) int {
	if n <= 0 {
		return def
	}
	return min(int(n), maxN)
}

func (s *Server) ListPayouts(ctx context.Context, r *paymentsv1.ListPayoutsRequest) (*paymentsv1.ListPayoutsResponse, error) {
	ps, b, err := s.Payouts.ListPayouts(ctx, r.GetDay(), r.GetDriverId(), limit(r.GetLimit(), 100, 500))
	if err != nil {
		return nil, err
	}
	out := &paymentsv1.ListPayoutsResponse{}
	for _, p := range ps {
		out.Payouts = append(out.Payouts, &paymentsv1.Payout{PayoutId: p.ID, DriverId: p.DriverID, Day: p.Day,
			AvailableMinor: p.Available, NettingMinor: p.Netting, AmountMinor: p.Amount, State: p.State, SkipReason: p.SkipReason,
			FailureReason: p.FailureReason, BankCode: p.BankCode, Last4: p.Last4, FeeMinor: p.Fee, ValueDate: p.ValueDate,
			CreatedAtMs: ms(p.CreatedAt), PaidAtMs: ms(p.PaidAt)})
	}
	if b != nil {
		out.Batch = &paymentsv1.PayoutBatch{Day: b.Day, CreatedAtMs: ms(b.CreatedAt), Drivers: int32(b.Drivers),
			Created: int32(b.Created), Skipped: int32(b.Skipped), AmountMinor: b.Amount, NettingMinor: b.Netting}
	}
	return out, nil
}

func holdProto(h payouts.Hold) *paymentsv1.PayoutHold {
	return &paymentsv1.PayoutHold{HoldId: h.ID, DriverId: h.DriverID, Source: h.Source, Reason: h.Reason, Note: h.Note,
		PlacedBy: h.PlacedBy, PlacedAtMs: ms(h.PlacedAt), State: h.State, ReleaseRequestedBy: h.ReleaseRequestedBy,
		ReleaseNote: h.ReleaseNote, ReleasedBy: h.ReleasedBy, ReleasedAtMs: ms(h.ReleasedAt), ExternalRef: h.ExternalRef}
}

func (s *Server) PlaceHold(ctx context.Context, r *paymentsv1.PlaceHoldRequest) (*paymentsv1.PlaceHoldResponse, error) {
	h, err := s.Payouts.PlaceHold(ctx, r.GetDriverId(), r.GetReason(), r.GetNote())
	if err != nil {
		return nil, err
	}
	return &paymentsv1.PlaceHoldResponse{Hold: holdProto(h)}, nil
}

func (s *Server) RequestHoldRelease(ctx context.Context, r *paymentsv1.RequestHoldReleaseRequest) (*paymentsv1.RequestHoldReleaseResponse, error) {
	h, err := s.Payouts.RequestHoldRelease(ctx, r.GetHoldId(), r.GetNote())
	if err != nil {
		return nil, err
	}
	return &paymentsv1.RequestHoldReleaseResponse{Hold: holdProto(h)}, nil
}

func (s *Server) ApproveHoldRelease(ctx context.Context, r *paymentsv1.ApproveHoldReleaseRequest) (*paymentsv1.ApproveHoldReleaseResponse, error) {
	h, err := s.Payouts.ApproveHoldRelease(ctx, r.GetHoldId())
	if err != nil {
		return nil, err
	}
	return &paymentsv1.ApproveHoldReleaseResponse{Hold: holdProto(h)}, nil
}

func (s *Server) ListHolds(ctx context.Context, r *paymentsv1.ListHoldsRequest) (*paymentsv1.ListHoldsResponse, error) {
	hs, err := s.Payouts.ListHolds(ctx, r.GetDriverId(), r.GetState(), limit(r.GetLimit(), 50, 200))
	if err != nil {
		return nil, err
	}
	out := &paymentsv1.ListHoldsResponse{}
	for _, h := range hs {
		out.Holds = append(out.Holds, holdProto(h))
	}
	return out, nil
}
