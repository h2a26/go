package roadgraph

import (
	"math"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/h2a26/go/tools/internal/geo"
)

var kl = geo.Point{Lat: 3.1390, Lng: 101.6869}

func TestGridPathAndNearest(t *testing.T) {
	g := Grid(kl, 21, 200)
	if len(g.Nodes) != 441 {
		t.Fatal(len(g.Nodes))
	}
	a, ok := g.Nearest(geo.Offset(g.Nodes[0], 45, 30), 300)
	if !ok || a != 0 {
		t.Fatal(a, ok)
	}
	b := int32(440)
	path, secs, ok := g.Path(a, b, 1)
	if !ok || path[0] != a || path[len(path)-1] != b {
		t.Fatal(path, ok)
	}
	// 40 blocks of 200 m; the edge rows and columns are 45 km/h arterials, so the
	// fastest path follows them all the way (640 s).
	if len(path) != 41 || secs < 0.999*8000/(45/3.6) || secs > 8000/(25/3.6) {
		t.Fatalf("len %d secs %.0f", len(path), secs)
	}
	_, slow, _ := g.Path(a, b, 0.5)
	if math.Abs(slow-2*secs) > 1e-6 {
		t.Fatalf("speed factor: %.1f vs %.1f", slow, secs)
	}
	if _, ok := g.Nearest(geo.Offset(kl, 0, 50000), 1000); ok {
		t.Fatal("nothing within 1 km of a point 50 km away")
	}
}

func TestWanderAvoidsUTurn(t *testing.T) {
	g := Grid(kl, 5, 100)
	r := rand.New(rand.NewPCG(1, 1))
	for range 100 {
		e, ok := g.Wander(12, 7, r)
		if !ok || e.To == 7 {
			t.Fatal(e)
		}
	}
}

func TestLoadGeoJSON(t *testing.T) {
	src := `{"type":"FeatureCollection","features":[
	 {"type":"Feature","properties":{"highway":"primary"},"geometry":{"type":"LineString","coordinates":[[101.70,3.15],[101.71,3.15],[101.72,3.15]]}},
	 {"type":"Feature","properties":{"highway":"motorway"},"geometry":{"type":"LineString","coordinates":[[101.72,3.15],[101.72,3.16]]}},
	 {"type":"Feature","properties":{"highway":"footway"},"geometry":{"type":"LineString","coordinates":[[101.70,3.15],[101.70,3.16]]}},
	 {"type":"Feature","properties":{"highway":"residential","maxspeed":"20"},"geometry":{"type":"LineString","coordinates":[[101.72,3.16],[101.73,3.16]]}}]}`
	g, err := LoadGeoJSON(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Nodes) != 5 {
		t.Fatalf("nodes %d", len(g.Nodes))
	}
	// Motorway is one-way north: no path back south.
	n0, _ := g.Nearest(geo.Point{Lat: 3.15, Lng: 101.70}, 10)
	n4, _ := g.Nearest(geo.Point{Lat: 3.16, Lng: 101.73}, 10)
	if _, _, ok := g.Path(n0, n4, 1); !ok {
		t.Fatal("forward path missing")
	}
	if _, _, ok := g.Path(n4, n0, 1); ok {
		t.Fatal("one-way motorway driven backwards")
	}
	e, _ := g.EdgeBetween(n4-1, n4)
	if math.Abs(float64(e.SpeedMps)-16/3.6) > 1e-3 {
		t.Fatalf("maxspeed not applied: %v", e.SpeedMps)
	}
}

func TestSatelliteIsReachable(t *testing.T) {
	g := Grid(kl, 21, 200)
	hub := geo.Offset(kl, 180, 40000)
	g.AddSatellite(hub, 11, 250, 25)
	a, ok1 := g.Nearest(kl, 300)
	b, ok2 := g.Nearest(hub, 300)
	if !ok1 || !ok2 {
		t.Fatal("nodes not found")
	}
	_, secs, ok := g.Path(a, b, 1)
	if !ok {
		t.Fatal("hub unreachable from the city")
	}
	if _, _, ok := g.Path(b, a, 1); !ok {
		t.Fatal("city unreachable from the hub")
	}
	// ~38 km of expressway at 25 m/s plus some grid driving.
	if secs < 1400 || secs > 2200 {
		t.Fatalf("hub trip %.0f s", secs)
	}
}
