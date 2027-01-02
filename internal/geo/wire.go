package geo

import (
	"math"

	"github.com/uber/h3-go/v4"
)

// Wire is a WGS84 position in degrees × 1e7, the platform's wire format.
type Wire struct{ LatE7, LngE7 int32 }

// FromDeg builds a wire point from degrees.
func FromDeg(lat, lng float64) Wire {
	return Wire{int32(math.Round(lat * 1e7)), int32(math.Round(lng * 1e7))}
}

// Deg returns the point in degrees.
func (p Wire) Deg() (lat, lng float64) { return float64(p.LatE7) / 1e7, float64(p.LngE7) / 1e7 }

// Point returns the point as the geometry functions take it.
func (p Wire) Point() Point { lat, lng := p.Deg(); return Point{Lat: lat, Lng: lng} }

// Valid reports whether the point is on the globe and not the null island the apps send
// when they have no fix.
func (p Wire) Valid() bool {
	lat, lng := p.Deg()
	return lat >= -90 && lat <= 90 && lng >= -180 && lng <= 180 && (p.LatE7 != 0 || p.LngE7 != 0)
}

// DistanceM is Distance between two wire points.
func DistanceM(a, b Wire) float64 { return Distance(a.Point(), b.Point()) }

// Cell returns the point's H3 cell at res, or "" for a point that has none.
func Cell(p Wire, res int) string {
	lat, lng := p.Deg()
	c, err := h3.LatLngToCell(h3.LatLng{Lat: lat, Lng: lng}, res)
	if err != nil {
		return ""
	}
	return c.String()
}
