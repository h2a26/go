// Package supplyclient is driver-supply: the vehicle a driver is online with, and taking
// a driver offline after consecutive timeouts (DSP-BR-05).
package supplyclient

import (
	"context"

	"google.golang.org/grpc"

	driversupplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/dispatch/internal/app"
)

// Client is app.Drivers over gRPC.
type Client struct {
	C driversupplyv1.DriverSupplyServiceClient
}

var _ app.Drivers = Client{}

// New wraps a connection from grpcx.Dial.
func New(conn grpc.ClientConnInterface) Client {
	return Client{driversupplyv1.NewDriverSupplyServiceClient(conn)}
}

// Vehicle implements app.Drivers.
func (c Client) Vehicle(ctx context.Context, driverID string) (string, error) {
	r, err := c.C.GetOnlineStatus(ctx, &driversupplyv1.GetOnlineStatusRequest{DriverId: driverID})
	if err != nil {
		return "", grpcx.FromStatus(err)
	}
	return r.GetVehicleId(), nil
}

// SetOffline implements app.Drivers.
func (c Client) SetOffline(ctx context.Context, driverID, reason string) error {
	_, err := c.C.SetOffline(ctx, &driversupplyv1.SetOfflineRequest{DriverId: driverID, Reason: reason})
	return grpcx.FromStatus(err)
}
