// Package locationclient finds candidate drivers with location's Nearby (dispatch TSD
// §5.2 step 1).
package locationclient

import (
	"context"
	"time"

	"google.golang.org/grpc"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/dispatch/internal/app"
	"github.com/h2a26/go/services/dispatch/internal/domain"
	"github.com/h2a26/go/services/dispatch/internal/geo"
)

// Timeout bounds a search (Nearby's p99 is 20 ms); on timeout the round retries.
const Timeout = 500 * time.Millisecond

// Client is app.Supply over gRPC.
type Client struct {
	C locationv1.LocationServiceClient
}

var _ app.Supply = Client{}

// New wraps a connection from grpcx.Dial.
func New(conn grpc.ClientConnInterface) Client {
	return Client{locationv1.NewLocationServiceClient(conn)}
}

// Nearby implements app.Supply.
func (c Client) Nearby(ctx context.Context, q app.NearbyQuery) ([]domain.Candidate, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	r, err := c.C.Nearby(ctx, &locationv1.NearbyRequest{Point: &commonv1.LatLng{LatE7: q.Pickup.LatE7, LngE7: q.Pickup.LngE7},
		Tier: q.Tier, Limit: int32(q.Limit), MaxAgeMs: int32(q.MaxAge.Milliseconds()), MaxRadiusM: int32(q.RadiusM),
		CashOnly: q.CashOnly})
	if err != nil {
		return nil, grpcx.FromStatus(err)
	}
	out := make([]domain.Candidate, 0, len(r.GetDrivers()))
	for _, d := range r.GetDrivers() {
		c := domain.Candidate{DriverID: d.GetDriverId(), DistanceM: int(d.GetDistanceM()), HeadingDeg: d.GetHeadingDeg(),
			StateVer: d.GetStateVer(), Position: geo.Point{LatE7: d.GetPosition().GetLatE7(), LngE7: d.GetPosition().GetLngE7()}}
		if ms := d.GetStateSinceMs(); ms > 0 {
			c.AvailableSince = time.UnixMilli(ms).UTC()
		}
		out = append(out, c)
	}
	return out, nil
}
