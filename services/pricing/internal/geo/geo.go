// Package geo is the H3 and distance maths pricing needs: res-7 surge cells (ADR-0004),
// their neighbours for smoothing, and a city's cell set.
package geo

import (
	"fmt"
	"math"

	"github.com/uber/h3-go/v4"
)

// ResSurge is the surge resolution, the same as location's supply samples.
const ResSurge = 7

// Point is a WGS84 position in degrees × 1e7, the platform's wire format.
type Point struct{ LatE7, LngE7 int32 }

// Deg returns the point in degrees.
func (p Point) Deg() (lat, lng float64) { return float64(p.LatE7) / 1e7, float64(p.LngE7) / 1e7 }

// FromDeg builds a point from degrees.
func FromDeg(lat, lng float64) Point {
	return Point{int32(math.Round(lat * 1e7)), int32(math.Round(lng * 1e7))}
}

// Valid reports whether the point is on the globe and not null island.
func (p Point) Valid() bool {
	lat, lng := p.Deg()
	return lat >= -90 && lat <= 90 && lng >= -180 && lng <= 180 && (p.LatE7 != 0 || p.LngE7 != 0)
}

// Cell returns the point's cell at res, or "" for an invalid point.
func Cell(p Point, res int) string {
	lat, lng := p.Deg()
	c, err := h3.LatLngToCell(h3.LatLng{Lat: lat, Lng: lng}, res)
	if err != nil {
		return ""
	}
	return c.String()
}

// Neighbours returns the cells at grid distance 1.
func Neighbours(cell string) ([]string, error) {
	c := h3.CellFromString(cell)
	if !c.IsValid() {
		return nil, fmt.Errorf("geo: bad cell %q", cell)
	}
	ring, err := c.GridRing(1)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(ring))
	for i, n := range ring {
		out[i] = n.String()
	}
	return out, nil
}

// Disk returns the res cells whose centres lie within radiusM of centre: a city's service
// area as surge sees it (maps owns the real polygon).
func Disk(centre Point, radiusM float64, res int) ([]string, error) {
	lat, lng := centre.Deg()
	c, err := h3.LatLngToCell(h3.LatLng{Lat: lat, Lng: lng}, res)
	if err != nil {
		return nil, err
	}
	edge, err := h3.HexagonEdgeLengthAvgM(res)
	if err != nil {
		return nil, err
	}
	disk, err := c.GridDisk(int(math.Ceil(radiusM/(1.5*edge))) + 1)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range disk {
		ll, err := d.LatLng()
		if err == nil && DistanceM(centre, FromDeg(ll.Lat, ll.Lng)) <= radiusM {
			out = append(out, d.String())
		}
	}
	return out, nil
}

// DistanceM is the haversine distance in metres.
func DistanceM(a, b Point) float64 {
	const r = 6371000.0
	la1, lo1 := a.Deg()
	la2, lo2 := b.Deg()
	rad := math.Pi / 180
	dla, dlo := (la2-la1)*rad, (lo2-lo1)*rad
	h := math.Sin(dla/2)*math.Sin(dla/2) + math.Cos(la1*rad)*math.Cos(la2*rad)*math.Sin(dlo/2)*math.Sin(dlo/2)
	return 2 * r * math.Asin(math.Min(1, math.Sqrt(h)))
}
