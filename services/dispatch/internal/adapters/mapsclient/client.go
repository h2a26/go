// Package mapsclient gives dispatch pickup ETAs from maps.Matrix (dispatch TSD §5.1).
package mapsclient

import (
	"context"
	"math"

	"google.golang.org/grpc"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/dispatch/internal/app"
	"github.com/h2a26/go/services/dispatch/internal/geo"
)

// maxSources is maps' largest matrix (n × 1 with n ≤ 50).
const maxSources = 50

// NoRoad is the ETA of a driver with no road to the pickup: beyond every tier's max ETA,
// so ranking filters them out.
const NoRoad = math.MaxInt32

// Client implements app.Maps.
type Client struct {
	C mapsv1.MapsServiceClient
}

var _ app.Maps = Client{}

// New wraps a connection from grpcx.Dial.
func New(conn grpc.ClientConnInterface) Client {
	return Client{mapsv1.NewMapsServiceClient(conn)}
}

// ETAs implements app.Maps. A degraded matrix (maps' straight-line fallback) is still an
// answer: maps' estimate uses the city's speed, which is no worse than dispatch's own.
func (c Client) ETAs(ctx context.Context, from []geo.Point, to geo.Point) ([]int, error) {
	out := make([]int, 0, len(from))
	target := []*commonv1.LatLng{{LatE7: to.LatE7, LngE7: to.LngE7}}
	for start := 0; start < len(from); start += maxSources {
		chunk := from[start:min(start+maxSources, len(from))]
		src := make([]*commonv1.LatLng, len(chunk))
		for i, p := range chunk {
			src[i] = &commonv1.LatLng{LatE7: p.LatE7, LngE7: p.LngE7}
		}
		r, err := c.C.Matrix(ctx, &mapsv1.MatrixRequest{Sources: src, Targets: target})
		if err != nil {
			return nil, grpcx.FromStatus(err)
		}
		if len(r.GetDurationsS()) != len(chunk) {
			return nil, apperr.New(apperr.Internal, "", "maps answered for the wrong number of drivers")
		}
		for _, s := range r.GetDurationsS() {
			if s < 0 {
				out = append(out, NoRoad)
			} else {
				out = append(out, int(s))
			}
		}
	}
	return out, nil
}
