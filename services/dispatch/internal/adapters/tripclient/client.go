// Package tripclient is trip's assignment API: AssignDriver is the authoritative check
// that one trip gets one driver (ADR-0009 L2).
package tripclient

import (
	"context"

	"google.golang.org/grpc"

	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/dispatch/internal/app"
)

// Client is app.Trips over gRPC.
type Client struct{ C tripv1.TripServiceClient }

var _ app.Trips = Client{}

// New wraps a connection from grpcx.Dial.
func New(conn grpc.ClientConnInterface) Client { return Client{tripv1.NewTripServiceClient(conn)} }

// Assign implements app.Trips.
func (c Client) Assign(ctx context.Context, jobID string, round int32, offerID, driverID, vehicleID string, pickupETAS int) error {
	_, err := c.C.AssignDriver(ctx, &tripv1.AssignDriverRequest{TripId: jobID, SearchRound: round, OfferId: offerID,
		DriverId: driverID, VehicleId: vehicleID, PickupEtaS: int32(pickupETAS)})
	return grpcx.FromStatus(err)
}

// Status implements app.Trips.
func (c Client) Status(ctx context.Context, jobID string) (app.TripStatus, error) {
	r, err := c.C.GetTrip(ctx, &tripv1.GetTripRequest{TripId: jobID})
	if err != nil {
		return app.TripStatus{}, grpcx.FromStatus(err)
	}
	t := r.GetTrip()
	return app.TripStatus{State: t.GetState(), Round: t.GetSearchRound(), DriverID: t.GetDriverId()}, nil
}
