// Package trace builds GPS traces from road shapes and degrades them in controlled ways
// (spike S-02 §3.3): dropped points, noise, removed tunnel stretches, gaps and spoofed jumps.
package trace

import (
	"math"
	"math/rand/v2"
	"time"

	"github.com/h2a26/go/tools/internal/geo"
)

// Point is one GPS fix with its reported accuracy.
type Point struct {
	geo.Point
	T         time.Time `json:"t"`
	AccuracyM float64   `json:"acc"`
}

// Synthesize drives along shape at a constant speed so the whole shape takes total, and
// emits a fix every interval with Gaussian noise of sigma noiseM metres.
func Synthesize(shape []geo.Point, start time.Time, total, interval time.Duration, noiseM float64, r *rand.Rand) []Point {
	length := geo.PathLength(shape)
	if length == 0 || total <= 0 || interval <= 0 {
		return nil
	}
	n := int(total / interval)
	out := make([]Point, 0, n+1)
	for i := 0; i <= n; i++ {
		p := At(shape, length*float64(i)/float64(n))
		out = append(out, Point{Point: Jitter(p, noiseM, r), T: start.Add(time.Duration(i) * interval), AccuracyM: math.Max(3, noiseM*1.5)})
	}
	return out
}

// At returns the point at distance d metres along shape.
func At(shape []geo.Point, d float64) geo.Point {
	if len(shape) == 0 {
		return geo.Point{}
	}
	var cum float64
	for i := 1; i < len(shape); i++ {
		seg := geo.Distance(shape[i-1], shape[i])
		if cum+seg >= d && seg > 0 {
			return geo.Lerp(shape[i-1], shape[i], (d-cum)/seg)
		}
		cum += seg
	}
	return shape[len(shape)-1]
}

// Jitter moves p by a 2-D Gaussian offset with standard deviation sigma metres.
func Jitter(p geo.Point, sigma float64, r *rand.Rand) geo.Point {
	if sigma <= 0 || r == nil {
		return p
	}
	dx, dy := r.NormFloat64()*sigma, r.NormFloat64()*sigma
	return geo.Offset(p, math.Mod(math.Atan2(dx, dy)*180/math.Pi+360, 360), math.Hypot(dx, dy))
}

// RawLength is the GPS path length of a trace in metres.
func RawLength(pts []Point) float64 {
	var s float64
	for i := 1; i < len(pts); i++ {
		s += geo.Distance(pts[i-1].Point, pts[i].Point)
	}
	return s
}

// Drop removes each interior point with probability frac (first and last are kept).
func Drop(pts []Point, frac float64, r *rand.Rand) []Point {
	out := make([]Point, 0, len(pts))
	for i, p := range pts {
		if i == 0 || i == len(pts)-1 || r.Float64() >= frac {
			out = append(out, p)
		}
	}
	return out
}

// Noise adds Gaussian noise of sigma metres and raises the reported accuracy to match.
func Noise(pts []Point, sigma float64, r *rand.Rand) []Point {
	out := make([]Point, len(pts))
	for i, p := range pts {
		out[i] = Point{Point: Jitter(p.Point, sigma, r), T: p.T, AccuracyM: math.Max(p.AccuracyM, sigma*1.5)}
	}
	return out
}

// RemoveWithin drops every point within radiusM of any centre (a tunnel or covered car park).
func RemoveWithin(pts []Point, centres []geo.Point, radiusM float64) []Point {
	out := make([]Point, 0, len(pts))
next:
	for _, p := range pts {
		for _, c := range centres {
			if geo.Distance(p.Point, c) <= radiusM {
				continue next
			}
		}
		out = append(out, p)
	}
	return out
}

// Gap removes a run of points covering about gapM metres of travel, starting at the middle.
func Gap(pts []Point, gapM float64) []Point {
	if len(pts) < 3 {
		return pts
	}
	mid := len(pts) / 2
	end := mid
	var covered float64
	for end+1 < len(pts)-1 && covered < gapM {
		covered += geo.Distance(pts[end].Point, pts[end+1].Point)
		end++
	}
	return append(append([]Point(nil), pts[:mid]...), pts[end:]...)
}

// SpoofJump moves a block of n points starting at the middle by jumpM metres on a fixed
// bearing, as a mock-location app would (a straight-line teleport and back).
func SpoofJump(pts []Point, jumpM float64, n int) []Point {
	out := append([]Point(nil), pts...)
	mid := len(out) / 2
	for i := mid; i < len(out)-1 && i < mid+n; i++ {
		out[i].Point = geo.Offset(out[i].Point, 45, jumpM)
		out[i].AccuracyM = 5 // spoofers report good accuracy
	}
	return out
}
