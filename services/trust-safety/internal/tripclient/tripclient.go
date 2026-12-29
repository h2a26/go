// Package tripclient reads a trip for an SOS or a share link: who rides, who drives and
// whether it has ended (trust-safety TSD §13.2). trip is called with a short deadline and
// its absence never stops an SOS.
package tripclient

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/grpc"

	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/trust-safety/internal/app"
)

// Client is app.Trips over gRPC.
type Client struct{ C tripv1.TripServiceClient }

var _ app.Trips = Client{}

// New wraps a connection from grpcx.Dial.
func New(conn grpc.ClientConnInterface) Client { return Client{tripv1.NewTripServiceClient(conn)} }

// Get implements app.Trips.
func (c Client) Get(ctx context.Context, id string) (app.Trip, error) {
	r, err := c.C.GetTrip(ctx, &tripv1.GetTripRequest{TripId: id})
	if err != nil {
		err = grpcx.FromStatus(err)
		if apperr.KindOf(err) == apperr.NotFound {
			return app.Trip{}, err
		}
		return app.Trip{}, fmt.Errorf("%w: %w", app.ErrTripUnavailable, err)
	}
	t := r.GetTrip()
	out := app.Trip{RiderID: t.GetRiderId(), DriverID: t.GetDriverId(), State: t.GetState()}
	if d := t.GetDropoff(); d != nil {
		p := geo.FromE7(d.GetLatE7(), d.GetLngE7())
		out.Dropoff = &p
	}
	switch t.GetState() {
	case "SEARCHING", "DRIVER_ASSIGNED", "DRIVER_ARRIVED", "ON_TRIP":
		// live
	case "COMPLETED":
		out.Ended = time.UnixMilli(t.GetCompletedAtMs())
	default: // the ride is over (fare pending) or the trip was cancelled
		out.Ended = time.UnixMilli(t.GetUpdatedAtMs())
	}
	return out, nil
}

// Arrival implements app.Trips: the end of the live route from the driver's last position.
func (c Client) Arrival(ctx context.Context, id, riderID string) (time.Time, error) {
	r, err := c.C.GetLiveRoute(ctx, &tripv1.GetLiveRouteRequest{TripId: id, UserId: riderID})
	if err != nil {
		return time.Time{}, grpcx.FromStatus(err)
	}
	l := r.GetRoute()
	if l == nil {
		return time.Time{}, nil
	}
	return time.UnixMilli(l.GetPositionAtMs()).Add(time.Duration(l.GetDurationS()) * time.Second), nil
}

// Planned implements app.Routes: the planned route trip keeps from the quote.
func (c Client) Planned(ctx context.Context, id string) (string, error) {
	r, err := c.C.GetTrip(ctx, &tripv1.GetTripRequest{TripId: id, IncludeRoute: true})
	if err != nil {
		return "", grpcx.FromStatus(err)
	}
	return r.GetTrip().GetPlannedPolyline(), nil
}
