package api

import (
	"context"

	"github.com/h2a26/go/gen/openapi/driverapi"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/bffkit"
)

func checkoutView(c *paymentsv1.Checkout) driverapi.Checkout {
	out := driverapi.Checkout{CheckoutId: c.GetCheckoutId(), Purpose: c.GetPurpose(), Method: c.GetMethod(), AmountMinor: c.GetAmountMinor(),
		State: c.GetState(), ExpiresAtMs: c.GetExpiresAtMs()}
	if u := c.GetUrl(); u != "" {
		out.Url = &u
	}
	if f := c.GetFailureCode(); f != "" {
		out.FailureCode = &f
	}
	return out
}

// CreateDebtCheckout opens an FPX or DuitNow payment of commission debt (PAY-BR-32): all of
// it, or any part of at least PAY-P-22.
func (a *API) CreateDebtCheckout(ctx context.Context, r driverapi.CreateDebtCheckoutRequestObject) (driverapi.CreateDebtCheckoutResponseObject, error) {
	var amount int64
	if r.Body.AmountMinor != nil {
		amount = *r.Body.AmountMinor
	}
	res, err := a.Payments.CreateCheckout(ctx, &paymentsv1.CreateCheckoutRequest{OwnerType: "DRIVER", OwnerId: me(ctx).UserID,
		Method: string(r.Body.Method), AmountMinor: amount, RequestId: bffkit.RequestID(ctx)})
	if err != nil {
		return nil, err
	}
	return driverapi.CreateDebtCheckout201JSONResponse(checkoutView(res.GetCheckout())), nil
}

// GetCheckout is a checkout's state once the driver is back from the provider's page.
func (a *API) GetCheckout(ctx context.Context, r driverapi.GetCheckoutRequestObject) (driverapi.GetCheckoutResponseObject, error) {
	res, err := a.Payments.GetCheckout(ctx, &paymentsv1.GetCheckoutRequest{CheckoutId: r.CheckoutId.String()})
	if err != nil {
		return nil, err
	}
	return driverapi.GetCheckout200JSONResponse(checkoutView(res.GetCheckout())), nil
}
