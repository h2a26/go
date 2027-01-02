// Package mapsclient is app.Maps over the maps service's gRPC API (maps TSD §2): zones,
// routes, pickup ETA matrices and the cells of a city for the surge grid.
package mapsclient

import (
	"context"

	"google.golang.org/grpc"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/pricing/internal/app"
	"github.com/h2a26/go/services/pricing/internal/geo"
)

// Client implements app.Maps.
type Client struct {
	C mapsv1.MapsServiceClient
}

var _ app.Maps = Client{}

// New wraps a connection from grpcx.Dial.
func New(conn grpc.ClientConnInterface) Client {
	return Client{mapsv1.NewMapsServiceClient(conn)}
}

func ll(p geo.Point) *commonv1.LatLng { return &commonv1.LatLng{LatE7: p.LatE7, LngE7: p.LngE7} }

// LookupZones implements app.Maps: both points must be in the same city's service area;
// the dispatch region is the pickup's and the zones are those of either point.
func (c Client) LookupZones(ctx context.Context, pickup, dropoff geo.Point) (app.Zones, error) {
	r, err := c.C.LookupZones(ctx, &mapsv1.LookupZonesRequest{Points: []*commonv1.LatLng{ll(pickup), ll(dropoff)}})
	if err != nil {
		return app.Zones{}, grpcx.FromStatus(err)
	}
	res := r.GetResults()
	if len(res) != 2 {
		return app.Zones{}, apperr.New(apperr.Internal, "", "maps answered for the wrong number of points")
	}
	p, d := res[0], res[1]
	if !p.GetInServiceArea() || !d.GetInServiceArea() || p.GetCity() != d.GetCity() {
		return app.Zones{}, nil
	}
	z := app.Zones{City: p.GetCity(), InServiceArea: true, RegionID: p.GetDispatchRegion()}
	seen := map[string]bool{}
	for i, pz := range res {
		for _, zone := range pz.GetZones() {
			if i == 0 {
				z.PickupZoneIDs = append(z.PickupZoneIDs, zone.GetId())
			}
			if !seen[zone.GetId()] {
				seen[zone.GetId()] = true
				z.ZoneIDs = append(z.ZoneIDs, zone.GetId())
			}
		}
	}
	return z, nil
}

// Route implements app.Maps. No road between the points is NotFound, as the port says.
func (c Client) Route(ctx context.Context, from, to geo.Point) (app.Route, error) {
	r, err := c.C.Route(ctx, &mapsv1.RouteRequest{Origin: ll(from), Destination: ll(to)})
	if err != nil {
		err = grpcx.FromStatus(err)
		if apperr.ReasonOf(err) == "NO_ROUTE" {
			return app.Route{}, apperr.Wrap(apperr.NotFound, "", err)
		}
		return app.Route{}, err
	}
	out := app.Route{DistanceM: int(r.GetDistanceM()), DurationS: int(r.GetEtaP50S()), DurationP90S: int(r.GetEtaP90S()),
		Confidence: r.GetConfidence(), Degraded: r.GetDegraded(), Polyline: r.GetPolyline(),
		TileVersion: r.GetVersions().GetTileVersion(), SpeedVersion: r.GetVersions().GetSpeedVersion(),
		ETAModelVersion: r.GetVersions().GetEtaModelVersion()}
	for _, t := range r.GetTolls() {
		out.Tolls = append(out.Tolls, app.TollPlaza{Entry: t.GetEntryPlazaId(), Exit: t.GetExitPlazaId()})
	}
	return out, nil
}

// Matrix implements app.Maps; -1 marks an origin with no road to the target.
func (c Client) Matrix(ctx context.Context, from []geo.Point, to geo.Point) ([]int, error) {
	src := make([]*commonv1.LatLng, len(from))
	for i, p := range from {
		src[i] = ll(p)
	}
	r, err := c.C.Matrix(ctx, &mapsv1.MatrixRequest{Sources: src, Targets: []*commonv1.LatLng{ll(to)}})
	if err != nil {
		return nil, grpcx.FromStatus(err)
	}
	if len(r.GetDurationsS()) != len(from) {
		return nil, apperr.New(apperr.Internal, "", "maps answered for the wrong number of origins")
	}
	out := make([]int, len(from))
	for i, s := range r.GetDurationsS() {
		out[i] = int(s)
	}
	return out, nil
}

// CityCells implements app.Maps.
func (c Client) CityCells(ctx context.Context, city string) ([]string, error) {
	r, err := c.C.ListCityCells(ctx, &mapsv1.ListCityCellsRequest{City: city, Resolution: geo.ResSurge})
	if err != nil {
		err = grpcx.FromStatus(err)
		if apperr.KindOf(err) == apperr.NotFound {
			return nil, nil
		}
		return nil, err
	}
	return r.GetCells(), nil
}
