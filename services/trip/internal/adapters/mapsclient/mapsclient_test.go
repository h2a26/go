package mapsclient

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/grpc"

	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/trip/internal/app"
	"github.com/h2a26/go/services/trip/internal/domain"
)

type fake struct {
	mapsv1.MapsServiceClient
	res *mapsv1.RouteResponse
	err error
	got *mapsv1.RouteRequest

	at    *mapsv1.ReverseGeocodeRequest
	place *mapsv1.Place
}

func (f *fake) Route(_ context.Context, r *mapsv1.RouteRequest, _ ...grpc.CallOption) (*mapsv1.RouteResponse, error) {
	f.got = r
	return f.res, f.err
}

func (f *fake) ReverseGeocode(_ context.Context, r *mapsv1.ReverseGeocodeRequest, _ ...grpc.CallOption) (*mapsv1.ReverseGeocodeResponse, error) {
	f.at = r
	return &mapsv1.ReverseGeocodeResponse{Place: f.place}, f.err
}

func TestPlaceAt(t *testing.T) {
	f := &fake{place: &mapsv1.Place{Name: " The Sphere ", Street: "Jalan Kerinchi", Area: strings.Repeat("长", 200), Address: "x", DistanceM: 80}}
	p, err := Client{C: f}.PlaceAt(context.Background(), domain.LatLng{LatE7: 3, LngE7: 4})
	if err != nil || p.Name != "The Sphere" || p.Street != "Jalan Kerinchi" || p.Area != strings.Repeat("长", 120) || p.DistanceM != 80 || f.at.GetPoint().GetLngE7() != 4 || f.at.GetLang() != "en" {
		t.Fatalf("%+v %v, asked %v", p, err, f.at)
	}
	sign := &fake{place: &mapsv1.Place{Name: "To Cititel", Street: "x", Area: "Seputeh", DistanceM: 9}}
	if p, err := (Client{C: sign}).PlaceAt(context.Background(), domain.LatLng{}); err != nil || p != (domain.Place{Area: "Seputeh"}) {
		t.Fatalf("a slip road: %+v %v", p, err)
	}
	sign.place = &mapsv1.Place{Name: "Cititel", Street: "To Cititel"}
	if p, err := (Client{C: sign}).PlaceAt(context.Background(), domain.LatLng{}); err != nil || p != (domain.Place{Name: "Cititel"}) {
		t.Fatalf("on a slip road: %+v %v", p, err)
	}
	if p, err := (Client{C: &fake{}}).PlaceAt(context.Background(), domain.LatLng{}); err != nil || p != (domain.Place{}) {
		t.Fatalf("nothing near: %+v %v", p, err)
	}
	if _, err := (Client{C: &fake{err: grpcx.ToStatus("maps.rh", apperr.New(apperr.Unavailable, "", "down"))}}).PlaceAt(context.Background(), domain.LatLng{}); apperr.KindOf(err) != apperr.Unavailable {
		t.Fatal(err)
	}
}

func TestRoute(t *testing.T) {
	h := uint32(270)
	from, to := app.Car{At: domain.LatLng{LatE7: 1, LngE7: 2}, HeadingDeg: &h, SpeedDmps: 80, AccuracyM: 7}, domain.LatLng{LatE7: 3, LngE7: 4}
	for _, c := range []struct {
		name string
		f    fake
		ok   bool
		down bool
	}{
		{name: "road", f: fake{res: &mapsv1.RouteResponse{Polyline: "abc", DistanceM: 900, DurationS: 100, EtaP50S: 135,
			Turns: []*mapsv1.Turn{{AtIndex: 4, EndIndex: 9, Kind: "ROUNDABOUT", Road: "Jalan Syed Putra", RouteNumbers: []string{"2"}, ExitNumber: "7",
				Toward: []string{"Klang"}, RoundaboutExit: 3, Lanes: []*mapsv1.Lane{{Arrows: []string{"LEFT"}, Use: true}, {}}}}}}, ok: true},
		{name: "straight line", f: fake{res: &mapsv1.RouteResponse{Polyline: "abc", Degraded: true}}},
		{name: "no road", f: fake{err: grpcx.ToStatus("maps.rh", apperr.New(apperr.FailedPrecondition, "NO_ROUTE", "none"))}},
		{name: "maps down", f: fake{err: grpcx.ToStatus("maps.rh", apperr.New(apperr.Unavailable, "", "down"))}, down: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, ok, err := Client{C: &c.f}.Route(context.Background(), from, to, true)
			if ok != c.ok || (err != nil) != c.down || (c.down && apperr.KindOf(err) != apperr.Unavailable) {
				t.Fatalf("%+v %v %v", r, ok, err)
			}
			if ok && (r.DurationS != 135 || r.DistanceM != 900 || r.Polyline != "abc" ||
				!reflect.DeepEqual(r.Turns, []app.Turn{{AtIndex: 4, EndIndex: 9, Kind: "ROUNDABOUT", Road: "Jalan Syed Putra", RouteNumbers: []string{"2"},
					ExitNumber: "7", Toward: []string{"Klang"}, RoundaboutExit: 3, Lanes: []app.Lane{{Arrows: []string{"LEFT"}, Use: true}, {}}}})) {
				t.Fatalf("%+v", r)
			}
			if c.f.got.GetOrigin().GetLngE7() != 2 || c.f.got.GetDestination().GetLatE7() != 3 ||
				c.f.got.GetHeadingDeg() != 270 || c.f.got.GetSpeedDmps() != 80 || c.f.got.GetAccuracyM() != 7 || !c.f.got.GetTurns() {
				t.Fatalf("asked %v", c.f.got)
			}
		})
	}
}
