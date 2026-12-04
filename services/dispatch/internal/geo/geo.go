// Package geo is the distance, bearing and H3 maths dispatch needs: straight-line pickup
// ETAs when the maps matrix is unavailable, heading penalties, and the coarse areas an
// offer shows before accept (dispatch FSD §4).
package geo

import (
	"math"

	"github.com/uber/h3-go/v4"
)

// Areas an offer shows instead of exact points.
const (
	ResPickupArea  = 8 // ~0.7 km²
	ResDropoffArea = 7 // ~5 km²
)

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

// BearingDeg is the initial bearing from a to b, 0–360 clockwise from north.
func BearingDeg(a, b Point) float64 {
	la1, lo1 := a.Deg()
	la2, lo2 := b.Deg()
	rad := math.Pi / 180
	y := math.Sin((lo2-lo1)*rad) * math.Cos(la2*rad)
	x := math.Cos(la1*rad)*math.Sin(la2*rad) - math.Sin(la1*rad)*math.Cos(la2*rad)*math.Cos((lo2-lo1)*rad)
	return math.Mod(math.Atan2(y, x)/rad+360, 360)
}

// Area returns the centre of p's H3 cell at res, or p itself if it has no cell.
func Area(p Point, res int) Point {
	lat, lng := p.Deg()
	c, err := h3.LatLngToCell(h3.LatLng{Lat: lat, Lng: lng}, res)
	if err != nil {
		return p
	}
	ll, err := c.LatLng()
	if err != nil {
		return p
	}
	return FromDeg(ll.Lat, ll.Lng)
}
