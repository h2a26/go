package actuals

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/grpcx"
)

var t0 = time.Date(2026, 12, 8, 5, 0, 0, 0, time.UTC)

type loc struct {
	locationv1.LocationServiceClient
	incomplete bool
}

// GetTrace has seqs 1..20 a second apart from t0; the ride starts at seq 6.
func (l loc) GetTrace(_ context.Context, r *locationv1.GetTraceRequest, _ ...grpc.CallOption) (*locationv1.GetTraceResponse, error) {
	out := &locationv1.GetTraceResponse{HighSeq: 20, Complete: !l.incomplete}
	for i := range 20 {
		out.Points = append(out.Points, &locationv1.TracePoint{Seq: uint64(i + 1), Position: &commonv1.LatLng{LatE7: 31000000 + int32(i)*1000, LngE7: 1016000000},
			AtMs: t0.Add(time.Duration(i) * time.Second).UnixMilli(), AccuracyM: 5})
	}
	return out, nil
}

type mp struct {
	mapsv1.MapsServiceClient
	err error
	got *mapsv1.MatchTraceRequest
}

func (m *mp) MatchTrace(_ context.Context, r *mapsv1.MatchTraceRequest, _ ...grpc.CallOption) (*mapsv1.MatchTraceResponse, error) {
	m.got = r
	if m.err != nil {
		return nil, m.err
	}
	return &mapsv1.MatchTraceResponse{MatchedDistanceM: 1500, MatchedDurationS: 12, Confidence: 0.9,
		Tolls: []*mapsv1.TollCharge{{EntryPlazaId: "A", AtMs: 7}}, Versions: &mapsv1.Versions{TileVersion: "t1"}}, nil
}

func TestActualsBillTheRideOnly(t *testing.T) {
	m := &mp{}
	a, err := Client{Location: loc{}, Maps: m}.Actuals(context.Background(), "trip-1", 18, t0.Add(5*time.Second))
	if err != nil || a.GetMatchedDistanceM() != 1500 || a.GetTileVersion() != "t1" || len(a.GetTolls()) != 1 || a.GetTolls()[0].GetAtMs() != 7 {
		t.Fatalf("%+v %v", a, err)
	}
	pts := m.got.GetPoints() // seqs 6..18
	if len(pts) != 13 || pts[0].GetAtMs() != t0.Add(5*time.Second).UnixMilli() || m.got.GetTripId() != "trip-1" {
		t.Fatalf("%d points from %d", len(pts), pts[0].GetAtMs())
	}
}

func TestActualsUnmatchedOrDown(t *testing.T) {
	ctx := context.Background()
	if a, err := (Client{Location: loc{incomplete: true}, Maps: &mp{}}).Actuals(ctx, "t", 20, t0); a != nil || err != nil {
		t.Fatalf("incomplete trace: %v %v", a, err)
	}
	sparse := grpcx.ToStatus("maps.rh", apperr.New(apperr.FailedPrecondition, "TRACE_TOO_SPARSE", "sparse"))
	if a, err := (Client{Location: loc{}, Maps: &mp{err: sparse}}).Actuals(ctx, "t", 20, t0); a != nil || err != nil {
		t.Fatalf("sparse: %v %v", a, err)
	}
	down := grpcx.ToStatus("maps.rh", apperr.New(apperr.Unavailable, "PROVIDER_UNAVAILABLE", "down"))
	if _, err := (Client{Location: loc{}, Maps: &mp{err: down}}).Actuals(ctx, "t", 20, t0); apperr.KindOf(err) != apperr.Unavailable {
		t.Fatalf("down: %v", err)
	}
}
