// Package safetyclient is trust-safety's GetBlocks for dispatch (DSP-BR-06).
package safetyclient

import (
	"context"

	"google.golang.org/grpc"

	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/dispatch/internal/app"
)

// Client is app.Blocks over gRPC.
type Client struct{ C safetyv1.SafetyServiceClient }

var _ app.Blocks = Client{}

// New wraps a connection from grpcx.Dial.
func New(conn grpc.ClientConnInterface) Client { return Client{safetyv1.NewSafetyServiceClient(conn)} }

// Blocked implements app.Blocks.
func (c Client) Blocked(ctx context.Context, riderID string) ([]string, error) {
	r, err := c.C.GetBlocks(ctx, &safetyv1.GetBlocksRequest{RiderId: riderID})
	if err != nil {
		return nil, grpcx.FromStatus(err)
	}
	return r.GetDriverIds(), nil
}
