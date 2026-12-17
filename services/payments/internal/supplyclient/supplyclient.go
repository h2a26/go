// Package supplyclient is driver-supply's legal-name check for payout accounts (PAY-BR-27).
package supplyclient

import (
	"context"
	"time"

	"google.golang.org/grpc"

	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/payments/internal/payouts"
)

// Deadline bounds a check (one row read and a decryption).
const Deadline = 2 * time.Second

// Client is payouts.Names over gRPC.
type Client struct {
	C supplyv1.DriverSupplyServiceClient
}

var _ payouts.Names = Client{}

// New wraps a connection from grpcx.Dial.
func New(conn grpc.ClientConnInterface) Client {
	return Client{supplyv1.NewDriverSupplyServiceClient(conn)}
}

// CheckLegalName implements payouts.Names.
func (c Client) CheckLegalName(ctx context.Context, driverID, holder string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, Deadline)
	defer cancel()
	res, err := c.C.CheckLegalName(ctx, &supplyv1.CheckLegalNameRequest{DriverId: driverID, HolderName: holder})
	if err != nil {
		return false, grpcx.FromStatus(err)
	}
	return res.GetMatch(), nil
}
