package mapsclient

import (
	"context"
	"testing"

	"google.golang.org/grpc"

	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/pricing/internal/geo"
)

type stub struct {
	mapsv1.MapsServiceClient
	zones    []*mapsv1.PointZones
	routeErr error
}

func (s stub) LookupZones(context.Context, *mapsv1.LookupZonesRequest, ...grpc.CallOption) (*mapsv1.LookupZonesResponse, error) {
	return &mapsv1.LookupZonesResponse{Results: s.zones}, nil
}

func (s stub) Route(context.Context, *mapsv1.RouteRequest, ...grpc.CallOption) (*mapsv1.RouteResponse, error) {
	if s.routeErr != nil {
		return nil, s.routeErr
	}
	return &mapsv1.RouteResponse{DistanceM: 64000, DurationS: 2600, EtaP50S: 2700, EtaP90S: 3600, Confidence: 0.7,
		Tolls: []*mapsv1.TollCharge{{EntryPlazaId: "SGB", ExitPlazaId: "NIL"}}, Versions: &mapsv1.Versions{TileVersion: "t1"}}, nil
}

var a, b = geo.FromDeg(3.15, 101.71), geo.FromDeg(2.75, 101.70)

func TestLookupZonesNeedsBothPointsInOneCity(t *testing.T) {
	klia := []*mapsv1.Zone{{Id: "KUL-KLIA", Kind: "AIRPORT"}}
	c := Client{stub{zones: []*mapsv1.PointZones{{City: "KUL", InServiceArea: true, DispatchRegion: 3},
		{City: "KUL", InServiceArea: true, DispatchRegion: 1, Zones: klia}}}}
	z, err := c.LookupZones(context.Background(), a, b)
	if err != nil || !z.InServiceArea || z.City != "KUL" || z.RegionID != 3 || len(z.ZoneIDs) != 1 || z.ZoneIDs[0] != "KUL-KLIA" {
		t.Fatalf("%+v %v", z, err)
	}
	if len(z.PickupZoneIDs) != 0 {
		t.Fatalf("the zone of the drop-off is not the pickup's: %v", z.PickupZoneIDs)
	}
	c = Client{stub{zones: []*mapsv1.PointZones{{City: "KUL", InServiceArea: true, Zones: klia}, {City: "KUL", InServiceArea: true}}}}
	if z, err := c.LookupZones(context.Background(), b, a); err != nil || len(z.ZoneIDs) != 1 || len(z.PickupZoneIDs) != 1 {
		t.Fatalf("from the airport: %+v %v", z, err)
	}
	c = Client{stub{zones: []*mapsv1.PointZones{{City: "KUL", InServiceArea: true}, {DispatchRegion: -1}}}}
	if z, err := c.LookupZones(context.Background(), a, b); err != nil || z.InServiceArea {
		t.Fatalf("dropoff outside: %+v %v", z, err)
	}
}

func TestRoute(t *testing.T) {
	r, err := Client{stub{}}.Route(context.Background(), a, b)
	if err != nil || r.DurationS != 2700 || r.DurationP90S != 3600 || len(r.Tolls) != 1 || r.Tolls[0].Entry != "SGB" || r.TileVersion != "t1" {
		t.Fatalf("%+v %v", r, err)
	}
	noRoute := grpcx.ToStatus("maps.rh", apperr.New(apperr.FailedPrecondition, "NO_ROUTE", "no route"))
	if _, err := (Client{stub{routeErr: noRoute}}).Route(context.Background(), a, b); apperr.KindOf(err) != apperr.NotFound {
		t.Fatalf("no route is %v", err)
	}
}
