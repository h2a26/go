// Package geo is the shared geometry as location uses it, and the H3 sets of its live index
// (uber/h3-go v4, pure Go since v4.6). Resolutions follow ADR-0004: 9 for the live index, 8 for
// viewports, 7 for supply samples.
package geo

import (
	"fmt"
	"math"
	"math/rand/v2"

	"github.com/uber/h3-go/v4"

	"github.com/h2a26/go/internal/geo"
)

// Resolutions.
const (
	ResIndex    = 9
	ResViewport = 8
	ResSupply   = 7
)

// Point is the platform's wire point.
type Point = geo.Wire

// FromDeg builds a point from degrees.
func FromDeg(lat, lng float64) Point { return geo.FromDeg(lat, lng) }

// DistanceM is the great-circle distance in metres.
func DistanceM(a, b Point) float64 { return geo.DistanceM(a, b) }

// Cell returns the point's cell at res as a hex string, "" for an invalid point.
func Cell(p Point, res int) string { return geo.Cell(p, res) }

// Rings returns the cells at grid distance 0..k from the point's res-9 cell, ring by ring.
func Rings(p Point, k int) ([][]string, error) {
	lat, lng := p.Deg()
	c, err := h3.LatLngToCell(h3.LatLng{Lat: lat, Lng: lng}, ResIndex)
	if err != nil {
		return nil, fmt.Errorf("geo: cell: %w", err)
	}
	rs, err := c.GridDiskDistances(k)
	if err != nil {
		return nil, fmt.Errorf("geo: rings: %w", err)
	}
	out := make([][]string, len(rs))
	for i, r := range rs {
		out[i] = strs(r)
	}
	return out, nil
}

// RingCoverM is a radius every point of which lies inside the k-disk around any point,
// so a search that has read rings 0..k has seen every driver within it. A k-disk is
// roughly a hexagon whose narrowest half-width (between its corners) is 1.5·k cell edges;
// the search point may sit up to one edge from its cell's centre; and the 0.9 absorbs
// H3's variation in cell size. A property test checks this across Malaysia.
func RingCoverM(k int) float64 {
	edge := edgeM(ResIndex)
	return math.Max(0, 0.9*(1.5*float64(k)*edge-edge))
}

// RingsFor returns the smallest k whose cover reaches radiusM.
func RingsFor(radiusM float64) int {
	k := 1
	for RingCoverM(k) < radiusM {
		k++
	}
	return k
}

func edgeM(res int) float64 {
	m, _ := h3.HexagonEdgeLengthAvgM(res)
	return m
}

// ViewportCells returns the res-9 cells under a res-8 cell and its neighbours.
func ViewportCells(cell8 string) ([]string, error) {
	c := h3.CellFromString(cell8)
	if !c.IsValid() || c.Resolution() != ResViewport {
		return nil, fmt.Errorf("geo: %q is not an H3 res-8 cell", cell8)
	}
	disk, err := c.GridDisk(1)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range disk {
		ch, err := d.Children(ResIndex)
		if err != nil {
			return nil, err
		}
		out = append(out, strs(ch)...)
	}
	return out, nil
}

// ValidCell reports whether s is an H3 cell at res.
func ValidCell(s string, res int) bool {
	c := h3.CellFromString(s)
	return c.IsValid() && c.Resolution() == res
}

func strs(cs []h3.Cell) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.String()
	}
	return out
}

// Jitter moves p by a random distance up to maxM in a random direction, uniform over
// the disc (viewport snapshots, location TSD §5.6).
func Jitter(p Point, maxM float64, rnd *rand.Rand) Point {
	d := maxM * math.Sqrt(rnd.Float64())
	bearing := 2 * math.Pi * rnd.Float64()
	lat, lng := p.Deg()
	dLat := d * math.Cos(bearing) / 111320
	dLng := d * math.Sin(bearing) / (111320 * math.Cos(lat*math.Pi/180))
	return FromDeg(lat+dLat, lng+dLng)
}

// QuantiseHeading rounds a heading to the nearest of 8 directions.
func QuantiseHeading(deg uint32) uint32 {
	return (uint32(math.Round(float64(deg%360)/45)) % 8) * 45
}
