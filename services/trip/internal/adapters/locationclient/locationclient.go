// Package locationclient reads driver positions from the location service: for the
// arrival geofence, the live route and a driver who drives away (trip TSD §5.4 to 5.6).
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

// Timeout bounds a lookup: when location is slow, arrival is recorded unverified and a
// cancel is decided by the clock, rather than making anyone wait.
const Timeout = 300 * time.Millisecond

// Client is app.Positions and app.Paths over gRPC.
type Client struct {
	C locationv1.LocationServiceClient
}

var (
	_ app.Positions = Client{}
	_ app.Paths     = Client{}
)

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

// Path implements app.Paths with the trace as it is now.
func (c Client) Path(ctx context.Context, tripID string) ([]app.Seen, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	r, err := c.C.GetTrace(ctx, &locationv1.GetTraceRequest{TripId: tripID})
	if err != nil {
		return nil, grpcx.FromStatus(err)
	}
	out := make([]app.Seen, 0, len(r.GetPoints()))
	for _, p := range r.GetPoints() {
		out = append(out, app.Seen{At: domain.LatLng{LatE7: p.GetPosition().GetLatE7(), LngE7: p.GetPosition().GetLngE7()},
			When: time.UnixMilli(p.GetAtMs())})
	}
	return out, nil
}
