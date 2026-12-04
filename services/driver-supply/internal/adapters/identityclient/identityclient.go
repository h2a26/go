// Package identityclient calls the identity service.
package identityclient

import (
	"context"

	"google.golang.org/grpc"

	identityv1 "github.com/h2a26/go/gen/rh/identity/v1"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/driver-supply/internal/app"
)

// Client is the app.Identity over gRPC.
type Client struct {
	C identityv1.IdentityServiceClient
}

var _ app.Identity = Client{}

// New wraps a connection from grpcx.Dial.
func New(conn grpc.ClientConnInterface) Client {
	return Client{identityv1.NewIdentityServiceClient(conn)}
}

// ConfirmDevice implements app.Identity; it is idempotent on identity's side.
func (c Client) ConfirmDevice(ctx context.Context, driverID, deviceID string) error {
	_, err := c.C.ConfirmDevice(ctx, &identityv1.ConfirmDeviceRequest{DriverId: driverID, DeviceId: deviceID})
	return grpcx.FromStatus(err)
}
