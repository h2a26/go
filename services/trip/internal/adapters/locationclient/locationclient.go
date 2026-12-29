// Package locationclient reads driver positions from the location service for the
// arrival geofence (trip TSD §5.5).
package locationclient

import (
	"context"
	"time"

	"google.golang.org/grpc"

	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/trip/internal/app"
	"github.com/h2a26/go/services/trip/internal/domain"
)

// Timeout bounds the lookup: when location is slow, arrival is recorded unverified
// rather than making the driver wait.
const Timeout = 300 * time.Millisecond

// Client is app.Positions over gRPC.
type Client struct {
	C locationv1.LocationServiceClient
}

var _ app.Positions = Client{}

// New wraps a connection from grpcx.Dial.
func New(conn grpc.ClientConnInterface) Client {
	return Client{locationv1.NewLocationServiceClient(conn)}
}

// Position implements app.Positions.
func (c Client) Position(ctx context.Context, driverID string) (app.Car, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	r, err := c.C.GetPosition(ctx, &locationv1.GetPositionRequest{DriverId: driverID})
	if err != nil {
		return app.Car{}, time.Time{}, grpcx.FromStatus(err)
	}
	car := app.Car{At: domain.LatLng{LatE7: r.GetPosition().GetLatE7(), LngE7: r.GetPosition().GetLngE7()},
		SpeedDmps: r.GetSpeedDmps(), AccuracyM: r.GetAccuracyM()}
	// A ping has no "unknown": phones send 0. Exactly north is lost with it, for one answer.
	if h := r.GetHeadingDeg(); h != 0 {
		car.HeadingDeg = &h
	}
	return car, time.UnixMilli(r.GetAtMs()), nil
}
