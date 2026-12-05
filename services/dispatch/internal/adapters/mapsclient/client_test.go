package mapsclient

import (
	"context"
	"testing"

	"google.golang.org/grpc"

	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	"github.com/h2a26/go/services/dispatch/internal/geo"
)

type stub struct {
	mapsv1.MapsServiceClient
	calls []int
}

// Matrix answers 100 s per source, -1 for a source at latitude 0.
func (s *stub) Matrix(_ context.Context, r *mapsv1.MatrixRequest, _ ...grpc.CallOption) (*mapsv1.MatrixResponse, error) {
	s.calls = append(s.calls, len(r.GetSources()))
	out := &mapsv1.MatrixResponse{}
	for _, p := range r.GetSources() {
		if p.GetLatE7() == 0 {
			out.DurationsS = append(out.DurationsS, -1)
		} else {
			out.DurationsS = append(out.DurationsS, 100)
		}
	}
	return out, nil
}

func TestETAsChunkAndMarkNoRoad(t *testing.T) {
	from := make([]geo.Point, 120)
	for i := range from {
		from[i] = geo.Point{LatE7: 31000000, LngE7: 1016000000}
	}
	from[70] = geo.Point{}
	s := &stub{}
	etas, err := Client{s}.ETAs(context.Background(), from, geo.Point{LatE7: 31500000, LngE7: 1017000000})
	if err != nil || len(etas) != 120 || etas[0] != 100 || etas[70] != NoRoad || etas[119] != 100 {
		t.Fatalf("%v %v", etas, err)
	}
	if len(s.calls) != 3 || s.calls[0] != 50 || s.calls[2] != 20 {
		t.Fatalf("calls %v", s.calls)
	}
}
