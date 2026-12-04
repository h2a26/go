// Package ledgerclient is payments' ledger adapter: a driver's position for the debt
// status (TSD §5.5).
package ledgerclient

import (
	"context"
	"time"

	"google.golang.org/grpc"

	ledgerv1 "github.com/h2a26/go/gen/rh/ledger/v1"
	"github.com/h2a26/go/internal/grpcx"
)

// Timeout bounds one GetDriverPosition; the consumer retries.
const Timeout = 2 * time.Second

// Client implements app.Ledger.
type Client struct{ C ledgerv1.LedgerServiceClient }

// New wraps a connection from grpcx.Dial.
func New(conn grpc.ClientConnInterface) Client {
	return Client{C: ledgerv1.NewLedgerServiceClient(conn)}
}

// Position implements app.Ledger.
func (c Client) Position(ctx context.Context, driverID string) (int64, int64, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	r, err := c.C.GetDriverPosition(ctx, &ledgerv1.GetDriverPositionRequest{DriverId: driverID})
	if err != nil {
		return 0, 0, grpcx.FromStatus(err)
	}
	return r.GetPayableMinor(), r.GetCommissionReceivableMinor(), nil
}
