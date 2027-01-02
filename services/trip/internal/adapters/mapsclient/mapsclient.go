// Package mapsclient asks maps for the road ahead of a driver (trip TSD §5.6, §5.7)
// and for the names of a trip's points (§5.9).
package mapsclient

import (
	"context"
	"strings"
	"time"

	"google.golang.org/grpc"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/trip/internal/app"
	"github.com/h2a26/go/services/trip/internal/domain"
)

// Timeout bounds the call; past it the apps keep the line they have.
const Timeout = time.Second

// Client is app.Routes over gRPC.
type Client struct {
	C mapsv1.MapsServiceClient
}

var (
	_ app.Routes = Client{}
	_ app.Places = Client{}
)

// New wraps a connection from grpcx.Dial.
func New(conn grpc.ClientConnInterface) Client {
	return Client{mapsv1.NewMapsServiceClient(conn)}
}

// maxName is how much of a name is kept, in characters: an app shows two lines at most.
const maxName = 120

// PlaceAt implements app.Places, in English where a place has an English name: the rider and the
// driver read the same words.
func (c Client) PlaceAt(ctx context.Context, p domain.LatLng) (domain.Place, error) {
	r, err := c.C.ReverseGeocode(ctx, &mapsv1.ReverseGeocodeRequest{Point: ll(p), Lang: "en"})
	if err != nil {
		return domain.Place{}, grpcx.FromStatus(err)
	}
	v := r.GetPlace()
	out := domain.Place{Name: clip(v.GetName()), Street: clip(v.GetStreet()), Area: clip(v.GetArea()), DistanceM: int(v.GetDistanceM())}
	if strings.HasPrefix(out.Name, "To ") {
		// A slip road by its sign, such as "To Cititel": nobody meets there. The area is still right.
		out.Name, out.Street, out.DistanceM = "", "", 0
	}
	if strings.HasPrefix(out.Street, "To ") {
		out.Street = ""
	}
	return out, nil
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > maxName {
		return string(r[:maxName])
	}
	return s
}

// Route implements app.Routes. A degraded route is a straight line: never drawn as a road.
func (c Client) Route(ctx context.Context, from app.Car, to domain.LatLng, turns bool) (app.Route, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	r, err := c.C.Route(ctx, &mapsv1.RouteRequest{Origin: ll(from.At), Destination: ll(to),
		HeadingDeg: from.HeadingDeg, SpeedDmps: from.SpeedDmps, AccuracyM: from.AccuracyM, Turns: turns})
	if err != nil {
		err = grpcx.FromStatus(err)
		if apperr.ReasonOf(err) == "NO_ROUTE" {
			return app.Route{}, false, nil
		}
		return app.Route{}, false, err
	}
	if r.GetDegraded() || r.GetPolyline() == "" {
		return app.Route{}, false, nil
	}
	out := app.Route{Polyline: r.GetPolyline(), DistanceM: r.GetDistanceM(), DurationS: r.GetEtaP50S()}
	for _, t := range r.GetTurns() {
		v := app.Turn{AtIndex: t.GetAtIndex(), EndIndex: t.GetEndIndex(), Kind: t.GetKind(), Road: t.GetRoad(),
			RouteNumbers: t.GetRouteNumbers(), ExitNumber: t.GetExitNumber(), Toward: t.GetToward(), RoundaboutExit: t.GetRoundaboutExit()}
		for _, l := range t.GetLanes() {
			v.Lanes = append(v.Lanes, app.Lane{Arrows: l.GetArrows(), Use: l.GetUse()})
		}
		out.Turns = append(out.Turns, v)
	}
	return out, true, nil
}

func ll(p domain.LatLng) *commonv1.LatLng { return &commonv1.LatLng{LatE7: p.LatE7, LngE7: p.LngE7} }
