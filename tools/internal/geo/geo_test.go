package geo

import (
	"math"
	"testing"
)

var (
	klcc      = Point{Lat: 3.1579, Lng: 101.7123}
	midValley = Point{Lat: 3.1177, Lng: 101.6773}
)

func TestDistance(t *testing.T) {
	// KLCC to Mid Valley is about 5.9 km in a straight line.
	if d := Distance(klcc, midValley); d < 5800 || d > 6000 {
		t.Fatalf("distance %.0f", d)
	}
	if Distance(klcc, klcc) != 0 {
		t.Fatal("zero distance expected")
	}
}

func TestOffsetAndBearing(t *testing.T) {
	p := Offset(klcc, 90, 1000)
	if d := Distance(klcc, p); math.Abs(d-1000) > 0.5 {
		t.Fatalf("offset distance %.2f", d)
	}
	if b := Bearing(klcc, p); math.Abs(b-90) > 0.1 {
		t.Fatalf("bearing %.2f", b)
	}
}

func TestDistanceToSegment(t *testing.T) {
	a := klcc
	b := Offset(klcc, 90, 1000)
	mid := Offset(Lerp(a, b, 0.5), 0, 30)
	if d := DistanceToSegment(mid, a, b); math.Abs(d-30) > 0.5 {
		t.Fatalf("perpendicular %.2f", d)
	}
	beyond := Offset(b, 90, 50)
	if d := DistanceToSegment(beyond, a, b); math.Abs(d-50) > 0.5 {
		t.Fatalf("beyond end %.2f", d)
	}
}

func TestPolylineRoundTrip(t *testing.T) {
	path := []Point{klcc, midValley, {Lat: -0.000001, Lng: 179.999999}}
	got, err := DecodePolyline(EncodePolyline(path, 6), 6)
	if err != nil || len(got) != 3 {
		t.Fatal(err, got)
	}
	for i := range path {
		if math.Abs(got[i].Lat-path[i].Lat) > 1e-6 || math.Abs(got[i].Lng-path[i].Lng) > 1e-6 {
			t.Fatalf("%d: %+v vs %+v", i, got[i], path[i])
		}
	}
	// Known vector from the Google polyline documentation (precision 5).
	pts, err := DecodePolyline("_p~iF~ps|U_ulLnnqC_mqNvxq`@", 5)
	if err != nil || len(pts) != 3 || math.Abs(pts[2].Lat-43.252) > 1e-9 || math.Abs(pts[2].Lng+126.453) > 1e-9 {
		t.Fatal(err, pts)
	}
	if _, err := DecodePolyline("_p~iF~ps|U_", 5); err == nil {
		t.Fatal("truncated polyline should fail")
	}
}

func TestProjectAndDensify(t *testing.T) {
	a := klcc
	b := Offset(a, 90, 1000)
	c := Offset(b, 0, 1000)
	path := Densify([]Point{a, b, c}, 100)
	for i := 1; i < len(path); i++ {
		if d := Distance(path[i-1], path[i]); d > 100.01 {
			t.Fatalf("segment %d is %.2f m", i, d)
		}
	}
	along, off := Project(Offset(Offset(b, 0, 400), 90, 20), path)
	if math.Abs(along-1400) > 2 || math.Abs(off-20) > 1 {
		t.Fatalf("along %.1f off %.1f", along, off)
	}
}
