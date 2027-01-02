// Package geo is the platform's spherical geometry: distances, bearings, offsets,
// point-to-path distance, Valhalla polyline6 decoding, and points in the wire format with
// their H3 cells. A service's own geo package adds only what it alone needs.
package geo

import (
	"errors"
	"math"
)

// EarthRadiusM is the mean Earth radius in metres.
const EarthRadiusM = 6371008.8

// Point is a WGS84 position in degrees.
type Point struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lon"`
}

func rad(d float64) float64 { return d * math.Pi / 180 }
func deg(r float64) float64 { return r * 180 / math.Pi }

// Distance returns the great-circle distance in metres (haversine).
func Distance(a, b Point) float64 {
	dLat := rad(b.Lat - a.Lat)
	dLng := rad(b.Lng - a.Lng)
	s := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(rad(a.Lat))*math.Cos(rad(b.Lat))*math.Sin(dLng/2)*math.Sin(dLng/2)
	return 2 * EarthRadiusM * math.Asin(math.Min(1, math.Sqrt(s)))
}

// Bearing returns the initial bearing from a to b in degrees [0,360).
func Bearing(a, b Point) float64 {
	y := math.Sin(rad(b.Lng-a.Lng)) * math.Cos(rad(b.Lat))
	x := math.Cos(rad(a.Lat))*math.Sin(rad(b.Lat)) - math.Sin(rad(a.Lat))*math.Cos(rad(b.Lat))*math.Cos(rad(b.Lng-a.Lng))
	return math.Mod(deg(math.Atan2(y, x))+360, 360)
}

// Offset returns the point reached from p after distM metres on bearingDeg.
func Offset(p Point, bearingDeg, distM float64) Point {
	d := distM / EarthRadiusM
	b := rad(bearingDeg)
	lat1, lng1 := rad(p.Lat), rad(p.Lng)
	lat2 := math.Asin(math.Sin(lat1)*math.Cos(d) + math.Cos(lat1)*math.Sin(d)*math.Cos(b))
	lng2 := lng1 + math.Atan2(math.Sin(b)*math.Sin(d)*math.Cos(lat1), math.Cos(d)-math.Sin(lat1)*math.Sin(lat2))
	return Point{Lat: deg(lat2), Lng: math.Mod(deg(lng2)+540, 360) - 180}
}

// Lerp interpolates linearly between a and b (adequate for the short segments of a road graph).
func Lerp(a, b Point, f float64) Point {
	return Point{Lat: a.Lat + (b.Lat-a.Lat)*f, Lng: a.Lng + (b.Lng-a.Lng)*f}
}

// PathLength returns the summed length of a polyline in metres.
func PathLength(path []Point) float64 {
	var total float64
	for i := 1; i < len(path); i++ {
		total += Distance(path[i-1], path[i])
	}
	return total
}

// DistanceToSegment returns the distance in metres from p to segment ab, using a local
// equirectangular projection around p (accurate to well under 1% for segments under a few km).
func DistanceToSegment(p, a, b Point) float64 {
	k := math.Cos(rad(p.Lat))
	ax, ay := rad(a.Lng-p.Lng)*k, rad(a.Lat-p.Lat)
	bx, by := rad(b.Lng-p.Lng)*k, rad(b.Lat-p.Lat)
	dx, dy := bx-ax, by-ay
	t := 0.0
	if l2 := dx*dx + dy*dy; l2 > 0 {
		t = math.Max(0, math.Min(1, -(ax*dx+ay*dy)/l2))
	}
	x, y := ax+t*dx, ay+t*dy
	return math.Hypot(x, y) * EarthRadiusM
}

// DistanceToPath returns the distance from p to the nearest segment of path.
func DistanceToPath(p Point, path []Point) float64 {
	switch len(path) {
	case 0:
		return math.Inf(1)
	case 1:
		return Distance(p, path[0])
	}
	best := math.Inf(1)
	for i := 1; i < len(path); i++ {
		best = math.Min(best, DistanceToSegment(p, path[i-1], path[i]))
	}
	return best
}

// ErrPolyline reports a malformed encoded polyline.
var ErrPolyline = errors.New("geo: malformed polyline")

// DecodePolyline decodes a Google-style encoded polyline with the given precision
// (Valhalla uses 6 decimal places).
func DecodePolyline(s string, precision int) ([]Point, error) {
	factor := math.Pow10(precision)
	var out []Point
	var lat, lng int64
	i := 0
	next := func() (int64, error) {
		var result int64
		var shift uint
		for {
			if i >= len(s) {
				return 0, ErrPolyline
			}
			b := int64(s[i]) - 63
			i++
			if b < 0 || shift > 60 {
				return 0, ErrPolyline
			}
			result |= (b & 0x1f) << shift
			shift += 5
			if b < 0x20 {
				break
			}
		}
		if result&1 != 0 {
			return ^(result >> 1), nil
		}
		return result >> 1, nil
	}
	for i < len(s) {
		dlat, err := next()
		if err != nil {
			return nil, err
		}
		dlng, err := next()
		if err != nil {
			return nil, err
		}
		lat += dlat
		lng += dlng
		out = append(out, Point{Lat: float64(lat) / factor, Lng: float64(lng) / factor})
	}
	return out, nil
}

// EncodePolyline is the inverse of DecodePolyline.
func EncodePolyline(path []Point, precision int) string {
	factor := math.Pow10(precision)
	var buf []byte
	enc := func(v int64) {
		u := v << 1
		if v < 0 {
			u = ^u
		}
		for u >= 0x20 {
			buf = append(buf, byte((0x20|(u&0x1f))+63))
			u >>= 5
		}
		buf = append(buf, byte(u+63))
	}
	var plat, plng int64
	for _, p := range path {
		lat := int64(math.Round(p.Lat * factor))
		lng := int64(math.Round(p.Lng * factor))
		enc(lat - plat)
		enc(lng - plng)
		plat, plng = lat, lng
	}
	return string(buf)
}

// E7 converts degrees to the protocol's 1e-7 degree integers.
func E7(d float64) int32 { return int32(math.Round(d * 1e7)) }

// FromE7 converts 1e-7 degree integers back to a Point.
func FromE7(lat, lng int32) Point { return Point{Lat: float64(lat) / 1e7, Lng: float64(lng) / 1e7} }

// Project returns where p falls on path: the distance along the path in metres to the
// nearest point, and the distance from p to it.
func Project(p Point, path []Point) (alongM, offM float64) {
	if len(path) == 0 {
		return 0, math.Inf(1)
	}
	if len(path) == 1 {
		return 0, Distance(p, path[0])
	}
	offM = math.Inf(1)
	var cum float64
	k := math.Cos(rad(p.Lat))
	for i := 1; i < len(path); i++ {
		a, b := path[i-1], path[i]
		seg := Distance(a, b)
		ax, ay := rad(a.Lng-p.Lng)*k, rad(a.Lat-p.Lat)
		bx, by := rad(b.Lng-p.Lng)*k, rad(b.Lat-p.Lat)
		dx, dy := bx-ax, by-ay
		t := 0.0
		if l2 := dx*dx + dy*dy; l2 > 0 {
			t = math.Max(0, math.Min(1, -(ax*dx+ay*dy)/l2))
		}
		d := math.Hypot(ax+t*dx, ay+t*dy) * EarthRadiusM
		if d < offM {
			offM, alongM = d, cum+t*seg
		}
		cum += seg
	}
	return alongM, offM
}

// Densify returns path with extra points so no segment is longer than stepM.
func Densify(path []Point, stepM float64) []Point {
	if len(path) < 2 || stepM <= 0 {
		return append([]Point(nil), path...)
	}
	out := []Point{path[0]}
	for i := 1; i < len(path); i++ {
		d := Distance(path[i-1], path[i])
		n := int(math.Ceil(d / stepM))
		for j := 1; j <= n; j++ {
			out = append(out, Lerp(path[i-1], path[i], float64(j)/float64(n)))
		}
	}
	return out
}
