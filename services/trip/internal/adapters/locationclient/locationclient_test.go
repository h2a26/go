package locationclient

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
)

type fake struct {
	locationv1.LocationServiceClient
	heading uint32
}

func (f fake) GetPosition(context.Context, *locationv1.GetPositionRequest, ...grpc.CallOption) (*locationv1.GetPositionResponse, error) {
	return &locationv1.GetPositionResponse{Position: &commonv1.LatLng{LatE7: 1, LngE7: 2}, HeadingDeg: f.heading, SpeedDmps: 80, AccuracyM: 7, AtMs: 9}, nil
}

// A ping without a direction says 0: that must not send the route north.
func TestPosition(t *testing.T) {
	car, at, err := Client{C: fake{heading: 270}}.Position(context.Background(), "d1")
	if err != nil || car.At.LatE7 != 1 || car.At.LngE7 != 2 || *car.HeadingDeg != 270 || car.SpeedDmps != 80 || car.AccuracyM != 7 || at.UnixMilli() != 9 {
		t.Fatalf("%+v %v %v", car, at, err)
	}
	if car, _, _ = (Client{C: fake{}}).Position(context.Background(), "d1"); car.HeadingDeg != nil {
		t.Fatalf("direction %d of a phone that knows none", *car.HeadingDeg)
	}
}

func (fake) GetTrace(_ context.Context, r *locationv1.GetTraceRequest, _ ...grpc.CallOption) (*locationv1.GetTraceResponse, error) {
	if r.GetTripId() != "t1" || r.GetWaitMs() != 0 || r.GetUntilSeq() != 0 {
		return nil, errors.New("a cancel must not wait for the trace")
	}
	return &locationv1.GetTraceResponse{Points: []*locationv1.TracePoint{
		{Seq: 1, Position: &commonv1.LatLng{LatE7: 1, LngE7: 2}, AtMs: 10},
		{Seq: 2, Position: &commonv1.LatLng{LatE7: 3, LngE7: 4}, AtMs: 20}}}, nil
}

func TestPath(t *testing.T) {
	p, err := Client{C: fake{}}.Path(context.Background(), "t1")
	if err != nil || len(p) != 2 || p[1].At.LatE7 != 3 || p[1].At.LngE7 != 4 || p[1].When.UnixMilli() != 20 {
		t.Fatalf("%+v %v", p, err)
	}
}
