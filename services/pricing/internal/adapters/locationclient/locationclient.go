// Package locationclient reads location.NearbySupply for pickup ETAs (pricing TSD §5.1).
package locationclient

import (
	"context"

	"google.golang.org/grpc"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/pricing/internal/app"
	"github.com/h2a26/go/services/pricing/internal/geo"
)

// Client is app.Supply over gRPC.
type Client struct {
	C locationv1.LocationServiceClient
}

var _ app.Supply = Client{}

// New wraps a connection from grpcx.Dial.
func New(conn grpc.ClientConnInterface) Client {
	return Client{locationv1.NewLocationServiceClient(conn)}
}

// NearbySupply implements app.Supply.
func (c Client) NearbySupply(ctx context.Context, pt geo.Point, tiers []string, perTier int) (map[string][]geo.Point, error) {
	r, err := c.C.NearbySupply(ctx, &locationv1.NearbySupplyRequest{Point: &commonv1.LatLng{LatE7: pt.LatE7, LngE7: pt.LngE7},
		Tiers: tiers, PerTier: int32(perTier)})
	if err != nil {
		return nil, grpcx.FromStatus(err)
	}
	out := map[string][]geo.Point{}
	for _, t := range r.GetTiers() {
		for _, cand := range t.GetCandidates() {
			out[t.GetTier()] = append(out[t.GetTier()], geo.Point{LatE7: cand.GetPosition().GetLatE7(), LngE7: cand.GetPosition().GetLngE7()})
		}
	}
	return out, nil
}
