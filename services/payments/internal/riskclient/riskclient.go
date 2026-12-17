// Package riskclient is trust-safety's CheckRisk for card setups and refund requests
// (trust-safety TSD §13.12).
package riskclient

import (
	"context"
	"time"

	"google.golang.org/grpc"

	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/payments/internal/app"
)

// Deadline bounds a check; CheckRisk reads local tables (p99 < 30 ms).
const Deadline = 300 * time.Millisecond

// Client is app.Risk over gRPC.
type Client struct {
	C safetyv1.SafetyServiceClient
}

var _ app.Risk = Client{}

// New wraps a connection from grpcx.Dial.
func New(conn grpc.ClientConnInterface) Client { return Client{safetyv1.NewSafetyServiceClient(conn)} }

// Check implements app.Risk.
func (c Client) Check(ctx context.Context, riderID, deviceID, riskContext string) (string, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, Deadline)
	defer cancel()
	res, err := c.C.CheckRisk(ctx, &safetyv1.CheckRiskRequest{SubjectType: "RIDER", SubjectId: riderID, DeviceId: deviceID,
		Context: riskContext})
	if err != nil {
		return "", nil, grpcx.FromStatus(err)
	}
	return res.GetDecision(), res.GetReasons(), nil
}
