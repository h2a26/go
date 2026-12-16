// Package tripclient reads trips for refunds (payments-ledger TSD §5.9): who rode, who
// drove, how it was paid and the final fare's lines. It is called on payments' own
// request path, never on the booking path (context map rule 2).
package tripclient

import (
	"context"

	"google.golang.org/grpc"

	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/payments/internal/app"
)

// Client is app.Trips over gRPC.
type Client struct{ C tripv1.TripServiceClient }

var _ app.Trips = Client{}

// New wraps a connection from grpcx.Dial.
func New(conn grpc.ClientConnInterface) Client { return Client{tripv1.NewTripServiceClient(conn)} }

// Trip implements app.Trips.
func (c Client) Trip(ctx context.Context, id string) (*tripv1.Trip, error) {
	r, err := c.C.GetTrip(ctx, &tripv1.GetTripRequest{TripId: id})
	if err != nil {
		return nil, grpcx.FromStatus(err)
	}
	return r.GetTrip(), nil
}

// FareInputs implements app.Trips.
func (c Client) FareInputs(ctx context.Context, id string) (*tripv1.GetFareInputsResponse, error) {
	r, err := c.C.GetFareInputs(ctx, &tripv1.GetFareInputsRequest{TripId: id})
	return r, grpcx.FromStatus(err)
}
