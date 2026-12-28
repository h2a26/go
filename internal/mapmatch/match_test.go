package mapmatch

import (
	"context"
	"math/rand/v2"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/internal/valhalla"
	"github.com/h2a26/go/internal/valhallafake"
)

var origin = geo.Point{Lat: 3.1579, Lng: 101.7123}

func TestCleanDropsBadFixes(t *testing.T) {
	t0 := time.Unix(0, 0)
	pts := []Point{
		{Point: origin, T: t0, AccuracyM: 5},
		{Point: geo.Offset(origin, 0, 20), T: t0.Add(2 * time.Second), AccuracyM: 80}, // inaccurate
		{Point: geo.Offset(origin, 0, 30), T: t0.Add(2 * time.Second), AccuracyM: 5},  // kept
		{Point: geo.Offset(origin, 0, 31), T: t0.Add(2 * time.Second), AccuracyM: 5},  // duplicate time
		{Point: geo.Offset(origin, 0, 900), T: t0.Add(4 * time.Second), AccuracyM: 5}, // 435 m/s jump
		{Point: geo.Offset(origin, 0, 60), T: t0.Add(4 * time.Second), AccuracyM: 5},  // duplicate time of a dropped fix: kept
	}
	if got := clean(pts, DefaultParams()); len(got) != 3 {
		t.Fatalf("kept %d", len(got))
	}
}

// A 10 km road at 36 km/h with an open plaza on way 105 (km 5–6): the charge is timed
// when the trace reached it, about 500 s in, and the duration is the trace's. Points that
// Valhalla could place on no edge change nothing.
func TestChargesCarryTheCrossingTime(t *testing.T) {
	road := geo.Densify([]geo.Point{origin, geo.Offset(origin, 90, 10000)}, 50)
	ways := make([]int64, len(road)-1)
	for i := range ways {
		ways[i] = 100 + int64(i/20)
	}
	tolls, err := NewTolls([]Plaza{{ID: "P1", Network: "X", WayIDs: []int64{105}}})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Unix(1_800_000_000, 0)
	r := rand.New(rand.NewPCG(1, 2))
	var pts []Point
	for i := 0; i <= 500; i++ { // every 2 s for 1000 s
		p := geo.Lerp(road[0], road[len(road)-1], float64(i)/500)
		pts = append(pts, Point{Point: geo.Offset(p, r.Float64()*360, r.Float64()*3), T: t0.Add(time.Duration(2*i) * time.Second), AccuracyM: 5})
	}
	for _, noEdgeEvery := range []int{0, 7} {
		srv := httptest.NewServer(&valhallafake.Server{Road: road, RoadWays: ways, NoEdgeEvery: noEdgeEvery})
		defer srv.Close()
		o := Match(context.Background(), valhalla.NewClient(srv.URL, 2), pts, DefaultParams(), tolls)
		if o.Status != "ok" || len(o.Charges) != 1 || o.Charges[0].String() != "P1" || o.DurationS != 1000 {
			t.Fatalf("no edge every %d: %+v", noEdgeEvery, o)
		}
		if at := o.Charges[0].At.Sub(t0); at < 480*time.Second || at > 620*time.Second {
			t.Fatalf("no edge every %d: charged at %s", noEdgeEvery, at)
		}
	}
}
