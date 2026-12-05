// Package zones is maps' in-memory zone index (maps TSD §5.5): cities and their service
// areas, zones (airport, restricted pickup, surcharge, holding area) and dispatch regions,
// loaded from Postgres on start and answered without I/O. A point-in-polygon test behind
// a bounding-box filter is enough for the few zones of a city; the TSD's H3 res-9 polyfill
// is for when zones number in the thousands.
package zones

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/uber/h3-go/v4"

	"github.com/h2a26/go/internal/geo"
)

// Ring is a closed loop of points; Polygon is an exterior ring then holes.
type (
	Ring         []geo.Point
	Polygon      []Ring
	MultiPolygon []Polygon
)

// ParseGeoJSON reads a Polygon or MultiPolygon as PostGIS ST_AsGeoJSON writes it.
func ParseGeoJSON(b []byte) (MultiPolygon, error) {
	var g struct {
		Type        string          `json:"type"`
		Coordinates json.RawMessage `json:"coordinates"`
	}
	if err := json.Unmarshal(b, &g); err != nil {
		return nil, err
	}
	conv := func(rings [][][2]float64) Polygon {
		p := make(Polygon, len(rings))
		for i, r := range rings {
			p[i] = make(Ring, len(r))
			for j, c := range r {
				p[i][j] = geo.Point{Lat: c[1], Lng: c[0]}
			}
		}
		return p
	}
	switch g.Type {
	case "Polygon":
		var c [][][2]float64
		if err := json.Unmarshal(g.Coordinates, &c); err != nil {
			return nil, err
		}
		return MultiPolygon{conv(c)}, nil
	case "MultiPolygon":
		var c [][][][2]float64
		if err := json.Unmarshal(g.Coordinates, &c); err != nil {
			return nil, err
		}
		out := make(MultiPolygon, len(c))
		for i, p := range c {
			out[i] = conv(p)
		}
		return out, nil
	}
	return nil, fmt.Errorf("zones: geometry type %q is not a polygon", g.Type)
}

// Contains is a ray-casting point-in-polygon test (inside the exterior, outside every hole).
func (m MultiPolygon) Contains(p geo.Point) bool {
	for _, poly := range m {
		if len(poly) == 0 || !poly[0].contains(p) {
			continue
		}
		inHole := false
		for _, h := range poly[1:] {
			if h.contains(p) {
				inHole = true
				break
			}
		}
		if !inHole {
			return true
		}
	}
	return false
}

func (r Ring) contains(p geo.Point) bool {
	in := false
	for i, j := 0, len(r)-1; i < len(r); j, i = i, i+1 {
		a, b := r[i], r[j]
		if (a.Lat > p.Lat) != (b.Lat > p.Lat) && p.Lng < (b.Lng-a.Lng)*(p.Lat-a.Lat)/(b.Lat-a.Lat)+a.Lng {
			in = !in
		}
	}
	return in
}

type bbox struct{ minLat, minLng, maxLat, maxLng float64 }

func (m MultiPolygon) bounds() bbox {
	b := bbox{90, 180, -90, -180}
	for _, poly := range m {
		for _, p := range poly[0] {
			b.minLat, b.maxLat = min(b.minLat, p.Lat), max(b.maxLat, p.Lat)
			b.minLng, b.maxLng = min(b.minLng, p.Lng), max(b.maxLng, p.Lng)
		}
	}
	return b
}

func (b bbox) has(p geo.Point) bool {
	return p.Lat >= b.minLat && p.Lat <= b.maxLat && p.Lng >= b.minLng && p.Lng <= b.maxLng
}

// City is a city and its service area.
type City struct {
	Code, Name, TZ string
	SpeedKmh       float64 // straight-line fallback speed (TSD §6)
	Area           MultiPolygon
}

// Zone is an active zone of a city.
type Zone struct {
	ID, City, Kind string
	Geom           MultiPolygon
}

// Data is what the index is built from.
type Data struct {
	Cities  []City
	Zones   []Zone
	Regions map[string]int // H3 res-5 cell → dispatch region
	Version string         // changes whenever the data does
}

// Result is what LookupZones answers for one point.
type Result struct {
	City          string
	InServiceArea bool
	Region        int // -1 outside the service area or any region
	Zones         []Zone
}

// Index answers lookups from memory; it is immutable, replaced whole on reload.
type Index struct {
	data   Data
	cities []indexed[City]
	zones  []indexed[Zone]
	cells  sync.Map // city/res → []string
}

type indexed[T any] struct {
	v T
	b bbox
}

// New builds an index.
func New(d Data) *Index {
	ix := &Index{data: d}
	for _, c := range d.Cities {
		ix.cities = append(ix.cities, indexed[City]{c, c.Area.bounds()})
	}
	for _, z := range d.Zones {
		ix.zones = append(ix.zones, indexed[Zone]{z, z.Geom.bounds()})
	}
	return ix
}

// Version is the data version the index was built from.
func (ix *Index) Version() string { return ix.data.Version }

// Lookup finds the city, region and zones of p.
func (ix *Index) Lookup(p geo.Point) Result {
	r := Result{Region: -1}
	for _, c := range ix.cities {
		if c.b.has(p) && c.v.Area.Contains(p) {
			r.City, r.InServiceArea = c.v.Code, true
			break
		}
	}
	if !r.InServiceArea {
		return r
	}
	if cell, err := h3.LatLngToCell(h3.LatLng{Lat: p.Lat, Lng: p.Lng}, 5); err == nil {
		if reg, ok := ix.data.Regions[cell.String()]; ok {
			r.Region = reg
		}
	}
	for _, z := range ix.zones {
		if z.v.City == r.City && z.b.has(p) && z.v.Geom.Contains(p) {
			r.Zones = append(r.Zones, z.v)
		}
	}
	return r
}

// City returns a city by code.
func (ix *Index) City(code string) (City, bool) {
	for _, c := range ix.cities {
		if c.v.Code == code {
			return c.v, true
		}
	}
	return City{}, false
}

// CityAt returns the city whose service area holds p.
func (ix *Index) CityAt(p geo.Point) (City, bool) {
	for _, c := range ix.cities {
		if c.b.has(p) && c.v.Area.Contains(p) {
			return c.v, true
		}
	}
	return City{}, false
}

// ErrNoCity is a city code the index does not know.
var ErrNoCity = errors.New("zones: no such city")

// Cells returns the H3 cells at res that overlap the city's service area, sorted.
func (ix *Index) Cells(city string, res int) ([]string, error) {
	key := fmt.Sprintf("%s/%d", city, res)
	if v, ok := ix.cells.Load(key); ok {
		return v.([]string), nil
	}
	c, ok := ix.City(city)
	if !ok {
		return nil, ErrNoCity
	}
	out, err := Cover(c.Area, res)
	if err != nil {
		return nil, err
	}
	ix.cells.Store(key, out)
	return out, nil
}

// Cover returns the H3 cells at res that overlap m, sorted.
func Cover(m MultiPolygon, res int) ([]string, error) {
	seen := map[string]bool{}
	for _, poly := range m {
		gp := h3.GeoPolygon{GeoLoop: loop(poly[0])}
		for _, h := range poly[1:] {
			gp.Holes = append(gp.Holes, loop(h))
		}
		cells, err := h3.PolygonToCellsExperimental(gp, res, h3.ContainmentOverlapping)
		if err != nil {
			return nil, err
		}
		for _, c := range cells {
			seen[c.String()] = true
		}
	}
	out := make([]string, 0, len(seen))
	for c := range seen {
		out = append(out, c)
	}
	sort.Strings(out)
	return out, nil
}

func loop(r Ring) h3.GeoLoop {
	out := make(h3.GeoLoop, 0, len(r))
	for i, p := range r {
		if i == len(r)-1 && len(r) > 1 && p == r[0] {
			break // GeoJSON closes rings; H3 does not
		}
		out = append(out, h3.LatLng{Lat: p.Lat, Lng: p.Lng})
	}
	return out
}
