// Package riskclient is trust-safety's CheckRisk for going online (driver-supply TSD §4,
// trust-safety TSD §13.2). An error is "unavailable": the caller falls back to its local
// copy of the flags (TSD §6).
package riskclient

import (
	"context"

	"google.golang.org/grpc"

	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/driver-supply/internal/app"
)

// Client is app.Risk over gRPC.
type Client struct{ C safetyv1.SafetyServiceClient }

var _ app.Risk = Client{}

// New wraps a connection from grpcx.Dial.
func New(conn grpc.ClientConnInterface) Client { return Client{safetyv1.NewSafetyServiceClient(conn)} }

// CheckGoOnline implements app.Risk: only DENY refuses (STEP_UP has no meaning here yet).
func (c Client) CheckGoOnline(ctx context.Context, driverID, deviceID string) (bool, error) {
	r, err := c.C.CheckRisk(ctx, &safetyv1.CheckRiskRequest{SubjectType: "DRIVER", SubjectId: driverID, DeviceId: deviceID,
		Context: "GO_ONLINE"})
	if err != nil {
		return false, grpcx.FromStatus(err)
	}
	return r.GetDecision() != "DENY", nil
}
