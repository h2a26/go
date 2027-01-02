// Package geo is the shared geometry as dispatch uses it, and the coarse areas an offer
// shows before accept (dispatch FSD §4).
package geo

import (
	"github.com/uber/h3-go/v4"

	"github.com/h2a26/go/internal/geo"
)

// Areas an offer shows instead of exact points.
const (
	ResPickupArea  = 8 // ~0.7 km²
	ResDropoffArea = 7 // ~5 km²
)

// Point is the platform's wire point.
type Point = geo.Wire

// FromDeg builds a point from degrees.
func FromDeg(lat, lng float64) Point { return geo.FromDeg(lat, lng) }

// DistanceM is the great-circle distance in metres.
func DistanceM(a, b Point) float64 { return geo.DistanceM(a, b) }

// BearingDeg is the initial bearing from a to b, 0–360 clockwise from north.
func BearingDeg(a, b Point) float64 { return geo.Bearing(a.Point(), b.Point()) }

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
