// Package grpcapi serves rh.payments.v1.PaymentsService (TSD §2.1). Callers are the BFFs,
// which check that the trip or method belongs to the signed-in user before asking.
package grpcapi

import (
	"context"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/services/payments/internal/app"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/payouts"
	"github.com/h2a26/go/services/payments/internal/recon"
)

// Server implements paymentsv1.PaymentsServiceServer.
type Server struct {
	paymentsv1.UnimplementedPaymentsServiceServer
	App *app.Service
	// Recon is reconciliation (§5.13).
	Recon *recon.Engine
	// Payouts are bank accounts and payouts (§5.14).
	Payouts *payouts.Service
}

func (s *Server) CreateSetupSession(ctx context.Context, r *paymentsv1.CreateSetupSessionRequest) (*paymentsv1.CreateSetupSessionResponse, error) {
	sess, err := s.App.CreateSetup(ctx, r.GetOwnerId(), r.GetOwnerType(), r.GetKind(), r.GetDeviceId())
	if err != nil {
		return nil, err
	}
	return &paymentsv1.CreateSetupSessionResponse{SessionId: sess.ID, RedirectUrl: sess.PSPSession,
		ExpiresAtMs: sess.ExpiresAt.UnixMilli()}, nil
}

func (s *Server) ConfirmMethod(ctx context.Context, r *paymentsv1.ConfirmMethodRequest) (*paymentsv1.ConfirmMethodResponse, error) {
	m, err := s.App.ConfirmMethod(ctx, r.GetSessionId(), r.GetOwnerId())
	if err != nil {
		return nil, err
	}
	return &paymentsv1.ConfirmMethodResponse{Method: app.MethodProto(m)}, nil
}

func (s *Server) ListMethods(ctx context.Context, r *paymentsv1.ListMethodsRequest) (*paymentsv1.ListMethodsResponse, error) {
	ms, err := s.App.ListMethods(ctx, r.GetOwnerId())
	if err != nil {
		return nil, err
	}
	out := &paymentsv1.ListMethodsResponse{}
	for _, m := range ms {
		out.Methods = append(out.Methods, app.MethodProto(m))
	}
	return out, nil
}

func (s *Server) RemoveMethod(ctx context.Context, r *paymentsv1.RemoveMethodRequest) (*paymentsv1.RemoveMethodResponse, error) {
	return &paymentsv1.RemoveMethodResponse{}, s.App.RemoveMethod(ctx, r.GetOwnerId(), r.GetMethodId())
}

func (s *Server) SetDefault(ctx context.Context, r *paymentsv1.SetDefaultRequest) (*paymentsv1.SetDefaultResponse, error) {
	return &paymentsv1.SetDefaultResponse{}, s.App.SetDefault(ctx, r.GetOwnerId(), r.GetMethodId())
}

func (s *Server) GetTripPayment(ctx context.Context, r *paymentsv1.GetTripPaymentRequest) (*paymentsv1.GetTripPaymentResponse, error) {
	status, cs, err := s.App.TripPayment(ctx, r.GetTripId())
	if err != nil {
		return nil, err
	}
	out := &paymentsv1.GetTripPaymentResponse{TripId: r.GetTripId(), Status: status, PaymentMethod: app.Cash}
	for _, c := range cs {
		// Another rider's trip is not found (conventions §5.1).
		if !authn.Owns(ctx, c.RiderID) {
			return nil, apperr.New(apperr.NotFound, domain.ReasonChargeNotFound, "trip not found")
		}
		out.Charges = append(out.Charges, app.ToProto(c))
		out.RiderId, out.PaymentMethod = c.RiderID, c.MethodID
	}
	return out, nil
}

func (s *Server) GetOutstanding(ctx context.Context, r *paymentsv1.GetOutstandingRequest) (*paymentsv1.GetOutstandingResponse, error) {
	items, blocked, blocking, err := s.App.Outstanding(ctx, r.GetRiderId())
	if err != nil {
		return nil, err
	}
	out := &paymentsv1.GetOutstandingResponse{Blocked: blocked, BlockingMinor: blocking}
	for _, it := range items {
		out.Items = append(out.Items, &paymentsv1.OutstandingItem{TripId: it.TripID, Kind: it.Kind, AmountMinor: it.Amount,
			State: it.State, OpenedAtMs: it.Opened.UnixMilli()})
	}
	return out, nil
}

func (s *Server) PayOutstanding(ctx context.Context, r *paymentsv1.PayOutstandingRequest) (*paymentsv1.PayOutstandingResponse, error) {
	return s.App.PayOutstanding(ctx, r)
}

func (s *Server) RequestRefund(ctx context.Context, r *paymentsv1.RequestRefundRequest) (*paymentsv1.RequestRefundResponse, error) {
	f, err := s.App.RequestRefund(ctx, r)
	if err != nil {
		return nil, err
	}
	return &paymentsv1.RequestRefundResponse{Refund: app.RefundProto(f)}, nil
}

func (s *Server) ReviewRefund(ctx context.Context, r *paymentsv1.ReviewRefundRequest) (*paymentsv1.ReviewRefundResponse, error) {
	f, err := s.App.ReviewRefund(ctx, r)
	if err != nil {
		return nil, err
	}
	return &paymentsv1.ReviewRefundResponse{Refund: app.RefundProto(f)}, nil
}

func (s *Server) GetRefund(ctx context.Context, r *paymentsv1.GetRefundRequest) (*paymentsv1.GetRefundResponse, error) {
	f, err := s.App.GetRefund(ctx, r.GetRefundId())
	if err != nil {
		return nil, err
	}
	return &paymentsv1.GetRefundResponse{Refund: app.RefundProto(f)}, nil
}

func (s *Server) ConvertRefundToBank(ctx context.Context, r *paymentsv1.ConvertRefundToBankRequest) (*paymentsv1.ConvertRefundToBankResponse, error) {
	f, err := s.App.ConvertRefundToBank(ctx, r.GetRefundId(), r.GetRiderId())
	if err != nil {
		return nil, err
	}
	return &paymentsv1.ConvertRefundToBankResponse{Refund: app.RefundProto(f)}, nil
}

func (s *Server) CreateCheckout(ctx context.Context, r *paymentsv1.CreateCheckoutRequest) (*paymentsv1.CreateCheckoutResponse, error) {
	c, err := s.App.CreateCheckout(ctx, r)
	if err != nil {
		return nil, err
	}
	return &paymentsv1.CreateCheckoutResponse{Checkout: app.CheckoutProto(c)}, nil
}

func (s *Server) GetCheckout(ctx context.Context, r *paymentsv1.GetCheckoutRequest) (*paymentsv1.GetCheckoutResponse, error) {
	c, err := s.App.GetCheckout(ctx, r.GetCheckoutId())
	if err != nil {
		return nil, err
	}
	return &paymentsv1.GetCheckoutResponse{Checkout: app.CheckoutProto(c)}, nil
}

func (s *Server) ListRefunds(ctx context.Context, r *paymentsv1.ListRefundsRequest) (*paymentsv1.ListRefundsResponse, error) {
	fs, err := s.App.ListRefunds(ctx, r.GetTripId(), int(r.GetLimit()))
	if err != nil {
		return nil, err
	}
	out := &paymentsv1.ListRefundsResponse{}
	for _, f := range fs {
		out.Refunds = append(out.Refunds, app.RefundProto(f))
	}
	return out, nil
}

func (s *Server) ListRefundReasons(_ context.Context, r *paymentsv1.ListRefundReasonsRequest) (*paymentsv1.ListRefundReasonsResponse, error) {
	reasons, ref := s.App.RefundReasons(r.GetAudience())
	out := &paymentsv1.ListRefundReasonsResponse{ParamsVersion: ref}
	for _, x := range reasons {
		out.Reasons = append(out.Reasons, &paymentsv1.RefundReason{Code: x.Code, LiableParty: x.Liable, FareReview: x.FareReview,
			Evidence: x.Evidence})
	}
	return out, nil
}

func (s *Server) ListChargebacks(ctx context.Context, r *paymentsv1.ListChargebacksRequest) (*paymentsv1.ListChargebacksResponse, error) {
	cs, err := s.App.ListChargebacks(ctx, r.GetState(), int(r.GetLimit()))
	if err != nil {
		return nil, err
	}
	out := &paymentsv1.ListChargebacksResponse{}
	for _, c := range cs {
		out.Chargebacks = append(out.Chargebacks, s.App.ChargebackProto(c, false))
	}
	return out, nil
}

func (s *Server) GetChargeback(ctx context.Context, r *paymentsv1.GetChargebackRequest) (*paymentsv1.GetChargebackResponse, error) {
	c, err := s.App.GetChargeback(ctx, r.GetChargebackId())
	if err != nil {
		return nil, err
	}
	return &paymentsv1.GetChargebackResponse{Chargeback: s.App.ChargebackProto(c, true)}, nil
}

func (s *Server) SubmitChargeback(ctx context.Context, r *paymentsv1.SubmitChargebackRequest) (*paymentsv1.SubmitChargebackResponse, error) {
	c, err := s.App.SubmitChargeback(ctx, r.GetChargebackId())
	if err != nil {
		return nil, err
	}
	return &paymentsv1.SubmitChargebackResponse{Chargeback: s.App.ChargebackProto(c, false)}, nil
}

func (s *Server) AcceptChargeback(ctx context.Context, r *paymentsv1.AcceptChargebackRequest) (*paymentsv1.AcceptChargebackResponse, error) {
	c, err := s.App.AcceptChargeback(ctx, r.GetChargebackId())
	if err != nil {
		return nil, err
	}
	return &paymentsv1.AcceptChargebackResponse{Chargeback: s.App.ChargebackProto(c, false)}, nil
}
