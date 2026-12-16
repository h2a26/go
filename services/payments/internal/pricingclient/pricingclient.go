// Package pricingclient is pricing's fare review (pricing TSD §5.7) for refunds. It is
// called on payments' own request path, never on the booking path.
package pricingclient

import (
	"context"

	"google.golang.org/grpc"

	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/payments/internal/app"
)

// Client is app.Fares over gRPC.
type Client struct {
	C pricingv1.PricingServiceClient
}

var _ app.Fares = Client{}

// New wraps a connection from grpcx.Dial.
func New(conn grpc.ClientConnInterface) Client {
	return Client{pricingv1.NewPricingServiceClient(conn)}
}

// Review implements app.Fares.
func (c Client) Review(ctx context.Context, r *pricingv1.ReviewFareRequest) (*pricingv1.ReviewFareResponse, error) {
	res, err := c.C.ReviewFare(ctx, r)
	return res, grpcx.FromStatus(err)
}
