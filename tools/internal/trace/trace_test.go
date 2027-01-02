package trace

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/internal/mapmatch"
)

var start = geo.Point{Lat: 3.1579, Lng: 101.7123}

func line(m float64) []geo.Point {
	return geo.Densify([]geo.Point{start, geo.Offset(start, 90, m)}, 100)
}

func TestSynthesize(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 1))
	pts := Synthesize(line(6000), time.Unix(0, 0), 10*time.Minute, 2*time.Second, 0, r)
	if m := mapmatch.RawLength(pts); len(pts) != 301 || math.Abs(m-6000) > 1 {
		t.Fatalf("n=%d len=%.1f", len(pts), m)
	}
	if pts[300].T.Sub(pts[0].T) != 10*time.Minute {
		t.Fatal("timestamps")
	}
}

func TestDegradations(t *testing.T) {
	r := rand.New(rand.NewPCG(2, 2))
	pts := Synthesize(line(6000), time.Unix(0, 0), 10*time.Minute, 2*time.Second, 0, r)
	if d := Drop(pts, 0.5, r); len(d) < 120 || len(d) > 180 || d[0] != pts[0] || d[len(d)-1] != pts[len(pts)-1] {
		t.Fatalf("drop kept %d", len(d))
	}
	if g := Gap(pts, 2000); len(g) > len(pts)-95 || len(g) < len(pts)-110 {
		t.Fatalf("gap kept %d of %d", len(g), len(pts))
	}
	tunnel := RemoveWithin(pts, []geo.Point{geo.Offset(start, 90, 3000)}, 500)
	if removed := len(pts) - len(tunnel); removed < 49 || removed > 51 {
		t.Fatalf("tunnel kept %d", len(tunnel))
	}
	j := SpoofJump(pts, 5000, 10)
	if geo.Distance(j[150].Point, pts[150].Point) < 4999 || j[160] != pts[160] {
		t.Fatal("spoof jump")
	}
	n := Noise(pts, 20, r)
	if mapmatch.RawLength(n) < mapmatch.RawLength(pts)*1.5 {
		t.Fatal("noise should lengthen a dense raw trace")
	}
}
