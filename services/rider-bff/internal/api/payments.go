package api

import (
	"context"
	"net/http"

	"github.com/h2a26/go/gen/openapi/riderapi"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/bffkit"
)

// paymentsDomain is payments' error domain, so the app sees one type per refusal.
const paymentsDomain = "payments.rh"

// cash is the payment method of a cash trip.
const cash = "CASH"

// checkMethod refuses a booking on a card that is not one of the rider's active cards,
// before trip holds a quote for it.
func (a *API) checkMethod(ctx context.Context, method string) error {
	if method == cash {
		return nil
	}
	res, err := a.Payments.ListMethods(ctx, &paymentsv1.ListMethodsRequest{OwnerId: who(ctx).UserID})
	if err != nil {
		return err
	}
	for _, m := range res.GetMethods() {
		if m.GetMethodId() == method {
			return nil
		}
	}
	return bffkit.NewProblem(paymentsDomain, http.StatusUnprocessableEntity, "PAYMENT_METHOD_NOT_FOUND",
		"payment_method_id is neither CASH nor one of your saved cards")
}

func method(m *paymentsv1.PaymentMethod) riderapi.PaymentMethod {
	return riderapi.PaymentMethod{MethodId: m.GetMethodId(), Kind: m.GetKind(), Brand: m.GetBrand(), Last4: m.GetLast4(),
		ExpMonth: int(m.GetExpMonth()), ExpYear: int(m.GetExpYear()), IsDefault: m.GetIsDefault()}
}

func (a *API) ListPaymentMethods(ctx context.Context, _ riderapi.ListPaymentMethodsRequestObject) (riderapi.ListPaymentMethodsResponseObject, error) {
	res, err := a.Payments.ListMethods(ctx, &paymentsv1.ListMethodsRequest{OwnerId: who(ctx).UserID})
	if err != nil {
		return nil, err
	}
	out := riderapi.ListPaymentMethods200JSONResponse{Methods: []riderapi.PaymentMethod{}}
	for _, m := range res.GetMethods() {
		out.Methods = append(out.Methods, method(m))
	}
	return out, nil
}

func (a *API) StartCardSetup(ctx context.Context, _ riderapi.StartCardSetupRequestObject) (riderapi.StartCardSetupResponseObject, error) {
	res, err := a.Payments.CreateSetupSession(ctx, &paymentsv1.CreateSetupSessionRequest{OwnerId: who(ctx).UserID,
		OwnerType: "RIDER", Kind: "CARD", DeviceId: who(ctx).DeviceID})
	if err != nil {
		return nil, err
	}
	return riderapi.StartCardSetup201JSONResponse{SessionId: res.GetSessionId(), RedirectUrl: res.GetRedirectUrl(),
		ExpiresAtMs: res.GetExpiresAtMs()}, nil
}

func (a *API) ConfirmCard(ctx context.Context, r riderapi.ConfirmCardRequestObject) (riderapi.ConfirmCardResponseObject, error) {
	res, err := a.Payments.ConfirmMethod(ctx, &paymentsv1.ConfirmMethodRequest{SessionId: r.Body.SessionId.String(),
		OwnerId: who(ctx).UserID})
	if err != nil {
		return nil, err
	}
	return riderapi.ConfirmCard201JSONResponse(method(res.GetMethod())), nil
}

func (a *API) RemovePaymentMethod(ctx context.Context, r riderapi.RemovePaymentMethodRequestObject) (riderapi.RemovePaymentMethodResponseObject, error) {
	if _, err := a.Payments.RemoveMethod(ctx, &paymentsv1.RemoveMethodRequest{OwnerId: who(ctx).UserID,
		MethodId: r.MethodId.String()}); err != nil {
		return nil, err
	}
	return riderapi.RemovePaymentMethod204Response{}, nil
}

func (a *API) SetDefaultPaymentMethod(ctx context.Context, r riderapi.SetDefaultPaymentMethodRequestObject) (riderapi.SetDefaultPaymentMethodResponseObject, error) {
	if _, err := a.Payments.SetDefault(ctx, &paymentsv1.SetDefaultRequest{OwnerId: who(ctx).UserID, MethodId: r.MethodId.String()}); err != nil {
		return nil, err
	}
	return riderapi.SetDefaultPaymentMethod204Response{}, nil
}

func (a *API) GetTripPayment(ctx context.Context, r riderapi.GetTripPaymentRequestObject) (riderapi.GetTripPaymentResponseObject, error) {
	if _, err := a.ownTrip(ctx, r.TripId.String()); err != nil {
		return nil, err
	}
	res, err := a.Payments.GetTripPayment(ctx, &paymentsv1.GetTripPaymentRequest{TripId: r.TripId.String()})
	if err != nil {
		return nil, err
	}
	out := riderapi.GetTripPayment200JSONResponse{TripId: r.TripId.String(), Status: res.GetStatus(), Charges: []riderapi.Charge{}}
	for _, c := range res.GetCharges() {
		out.Charges = append(out.Charges, riderapi.Charge{ChargeId: c.GetChargeId(), Purpose: c.GetPurpose(), State: c.GetState(),
			AuthorisedMinor: c.GetAuthorisedMinor(), CapturedMinor: c.GetCapturedMinor(), FinalMinor: c.GetFinalMinor(),
			Attempts: int(c.GetAttempts())})
	}
	return out, nil
}

func (a *API) GetOutstanding(ctx context.Context, _ riderapi.GetOutstandingRequestObject) (riderapi.GetOutstandingResponseObject, error) {
	res, err := a.Payments.GetOutstanding(ctx, &paymentsv1.GetOutstandingRequest{RiderId: who(ctx).UserID})
	if err != nil {
		return nil, err
	}
	out := riderapi.GetOutstanding200JSONResponse{Blocked: res.GetBlocked(), BlockingMinor: res.GetBlockingMinor(),
		Items: []riderapi.OutstandingItem{}}
	for _, it := range res.GetItems() {
		out.Items = append(out.Items, riderapi.OutstandingItem{TripId: it.GetTripId(), Kind: it.GetKind(),
			AmountMinor: it.GetAmountMinor(), State: it.GetState(), OpenedAtMs: it.GetOpenedAtMs()})
	}
	return out, nil
}

func (a *API) PayOutstanding(ctx context.Context, r riderapi.PayOutstandingRequestObject) (riderapi.PayOutstandingResponseObject, error) {
	res, err := a.Payments.PayOutstanding(ctx, &paymentsv1.PayOutstandingRequest{RequestId: bffkit.RequestID(ctx),
		RiderId: who(ctx).UserID, MethodId: r.Body.MethodId.String()})
	if err != nil {
		return nil, err
	}
	return riderapi.PayOutstanding200JSONResponse{ChargeId: res.GetChargeId(), State: res.GetState(), PaidMinor: res.GetPaidMinor(),
		FailureCode: bffkit.Opt(res.GetFailureCode())}, nil
}

func checkoutView(c *paymentsv1.Checkout) riderapi.Checkout {
	return riderapi.Checkout{CheckoutId: c.GetCheckoutId(), Purpose: c.GetPurpose(), Method: c.GetMethod(), AmountMinor: c.GetAmountMinor(),
		State: c.GetState(), Url: bffkit.Opt(c.GetUrl()), ExpiresAtMs: c.GetExpiresAtMs(), FailureCode: bffkit.Opt(c.GetFailureCode())}
}

// CreateOutstandingCheckout opens an FPX or DuitNow payment of the whole balance (PAY-BR-32).
func (a *API) CreateOutstandingCheckout(ctx context.Context, r riderapi.CreateOutstandingCheckoutRequestObject) (riderapi.CreateOutstandingCheckoutResponseObject, error) {
	res, err := a.Payments.CreateCheckout(ctx, &paymentsv1.CreateCheckoutRequest{OwnerType: "RIDER", OwnerId: who(ctx).UserID,
		Method: string(r.Body.Method), RequestId: bffkit.RequestID(ctx)})
	if err != nil {
		return nil, err
	}
	return riderapi.CreateOutstandingCheckout201JSONResponse(checkoutView(res.GetCheckout())), nil
}

// GetCheckout is a checkout's state once the rider is back from the provider's page.
func (a *API) GetCheckout(ctx context.Context, r riderapi.GetCheckoutRequestObject) (riderapi.GetCheckoutResponseObject, error) {
	res, err := a.Payments.GetCheckout(ctx, &paymentsv1.GetCheckoutRequest{CheckoutId: r.CheckoutId.String()})
	if err != nil {
		return nil, err
	}
	return riderapi.GetCheckout200JSONResponse(checkoutView(res.GetCheckout())), nil
}
