// Package evidencesrc copies a case's evidence from its owners (trust-safety TSD §5.7):
// the trip from trip and its trace from location, each as JSON. Chat and call metadata
// come with notification.
package evidencesrc

import (
	"context"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/services/trust-safety/internal/app"
)

// Sources is app.Sources over gRPC.
type Sources struct {
	Trip     tripv1.TripServiceClient
	Location locationv1.LocationServiceClient
}

var _ app.Sources = (*sourcesImpl)(nil)

type sourcesImpl struct{ s Sources }

// New returns app.Sources.
func New(s Sources) app.Sources { return &sourcesImpl{s} }

var asJSON = protojson.MarshalOptions{UseProtoNames: true}

// Trip implements app.Sources; trip's NotFound passes through.
func (x *sourcesImpl) Trip(ctx context.Context, tripID string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	r, err := x.s.Trip.GetTrip(ctx, &tripv1.GetTripRequest{TripId: tripID})
	if err != nil {
		return nil, grpcx.FromStatus(err)
	}
	return asJSON.Marshal(r.GetTrip())
}

// Trace implements app.Sources: at trip end it waits up to 5 s for the final point.
func (x *sourcesImpl) Trace(ctx context.Context, tripID string, finalSeq uint64) ([]byte, error) {
	req := &locationv1.GetTraceRequest{TripId: tripID, UntilSeq: finalSeq}
	if finalSeq > 0 {
		req.WaitMs = 5000
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	r, err := x.s.Location.GetTrace(ctx, req)
	if err != nil {
		return nil, grpcx.FromStatus(err)
	}
	return asJSON.Marshal(r)
}
