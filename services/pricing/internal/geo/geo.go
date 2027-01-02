// Package geo is the shared geometry as pricing uses it, and the res-7 surge cells
// (ADR-0004): their neighbours for smoothing, and a city's cell set.
package geo

import (
	"fmt"
	"math"

	"github.com/uber/h3-go/v4"

	"github.com/h2a26/go/internal/geo"
)

// ResSurge is the surge resolution, the same as location's supply samples.
const ResSurge = 7

// Point is the platform's wire point.
type Point = geo.Wire

// FromDeg builds a point from degrees.
func FromDeg(lat, lng float64) Point { return geo.FromDeg(lat, lng) }

// DistanceM is the great-circle distance in metres.
func DistanceM(a, b Point) float64 { return geo.DistanceM(a, b) }

// Cell returns the point's cell at res, or "" for an invalid point.
func Cell(p Point, res int) string { return geo.Cell(p, res) }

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
