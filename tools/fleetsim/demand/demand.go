// Package demand turns weighted point layers into trip origins and destinations by hour
// (spike S-04 §2 demand model). Typical layers: residential population (DOSM), rail
// stations weighted by ridership, places from OpenStreetMap, plus a uniform background.
// Each layer has its own hourly curve for origins and for destinations, so mornings run
// home → work and evenings the other way.
package demand

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"

	"github.com/h2a26/go/tools/internal/geo"
	"github.com/h2a26/go/tools/internal/poi"
)

// Curve is a relative weight per hour (MYT). Missing values default to 1.
type Curve [24]float64

// Built-in curves, by name, so configs stay short.
var curves = map[string]Curve{
	"flat": flat(),
	// Leaving home: strong morning peak, some evening outings.
	"home_origin": {0.3, 0.2, 0.1, 0.1, 0.2, 0.8, 2.0, 2.6, 2.4, 1.4, 1.0, 0.9, 0.9, 0.9, 0.9, 0.9, 0.9, 0.9, 1.0, 1.2, 1.1, 0.8, 0.6, 0.4},
	// Going home: evening peak and late night.
	"home_destination": {1.4, 1.0, 0.6, 0.3, 0.2, 0.2, 0.3, 0.4, 0.4, 0.5, 0.6, 0.7, 0.8, 0.8, 0.8, 0.9, 1.2, 1.9, 2.4, 2.1, 1.7, 1.6, 1.6, 1.5},
	// Offices, malls, hospitals: arrivals in the morning, departures in the evening.
	"place_origin":      {0.6, 0.4, 0.3, 0.2, 0.2, 0.3, 0.4, 0.5, 0.6, 0.8, 1.0, 1.1, 1.3, 1.2, 1.1, 1.2, 1.5, 2.2, 2.4, 2.0, 1.7, 1.6, 1.3, 0.9},
	"place_destination": {0.4, 0.3, 0.2, 0.2, 0.3, 0.8, 1.8, 2.4, 2.4, 1.8, 1.4, 1.3, 1.3, 1.1, 1.0, 1.0, 1.0, 1.0, 1.0, 1.0, 0.9, 0.7, 0.6, 0.5},
	// First and last mile around rail stations: both peaks, service hours only.
	"station": {0.1, 0, 0, 0, 0, 0.3, 1.5, 2.6, 2.4, 1.2, 0.8, 0.8, 0.9, 0.9, 0.9, 1.0, 1.3, 2.4, 2.6, 1.8, 1.1, 0.8, 0.6, 0.3},
}

func flat() Curve {
	var c Curve
	for i := range c {
		c[i] = 1
	}
	return c
}

// LayerConfig is one layer in a demand config file.
type LayerConfig struct {
	Name    string  `json:"name"`
	File    string  `json:"file"`     // CSV name,lat,lng,weight; relative to the config file
	Weight  float64 `json:"weight"`   // the layer's share before hourly curves
	RadiusM float64 `json:"radius_m"` // trips start within this distance of a point
	Origin  string  `json:"origin_curve"`
	Dest    string  `json:"destination_curve"`
}

// Config is a demand config file.
type Config struct {
	Background  float64       `json:"background"` // share of trips anywhere in the city
	CityRadiusM float64       `json:"city_radius_m"`
	Layers      []LayerConfig `json:"layers"`
}

type layer struct {
	name   string
	weight float64
	radius float64
	origin Curve
	dest   Curve
	pick   *poi.Picker
}

// Model draws trip end points.
type Model struct {
	centre     geo.Point
	cityR      float64
	background float64
	layers     []layer
}

// Load reads a config file and its layer files.
func Load(path string, centre geo.Point, r *rand.Rand) (*Model, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	m := &Model{centre: centre, cityR: c.CityRadiusM, background: c.Background}
	if m.cityR == 0 {
		m.cityR = 15000
	}
	for _, lc := range c.Layers {
		f := lc.File
		if !filepath.IsAbs(f) {
			f = filepath.Join(filepath.Dir(path), f)
		}
		pts, err := poi.Read(f)
		if err != nil {
			return nil, fmt.Errorf("layer %s: %w", lc.Name, err)
		}
		l, err := newLayer(lc, pts, r)
		if err != nil {
			return nil, err
		}
		m.layers = append(m.layers, l)
	}
	if len(m.layers) == 0 && m.background == 0 {
		return nil, fmt.Errorf("%s: no layers and no background", path)
	}
	return m, nil
}

func newLayer(lc LayerConfig, pts []poi.POI, r *rand.Rand) (layer, error) {
	pick := func(name, def string) (Curve, error) {
		if name == "" {
			name = def
		}
		c, ok := curves[name]
		if !ok {
			return Curve{}, fmt.Errorf("layer %s: unknown curve %q", lc.Name, name)
		}
		return c, nil
	}
	o, err := pick(lc.Origin, "flat")
	if err != nil {
		return layer{}, err
	}
	d, err := pick(lc.Dest, "flat")
	if err != nil {
		return layer{}, err
	}
	if lc.Weight <= 0 {
		return layer{}, fmt.Errorf("layer %s: weight must be positive", lc.Name)
	}
	radius := lc.RadiusM
	if radius == 0 {
		radius = 500
	}
	return layer{name: lc.Name, weight: lc.Weight, radius: radius, origin: o, dest: d, pick: poi.NewPicker(pts, r)}, nil
}

// FromPOIs is the default model: one place layer (70%) and background (30%), flat in time.
func FromPOIs(pois []poi.POI, centre geo.Point, cityR float64, r *rand.Rand) *Model {
	m := &Model{centre: centre, cityR: cityR, background: 0.3 / 0.7}
	if len(pois) == 0 {
		m.background = 1
		return m
	}
	l, _ := newLayer(LayerConfig{Name: "places", Weight: 1, RadiusM: 800}, pois, r)
	m.layers = []layer{l}
	return m
}

// SetCityRadius changes the background area.
func (m *Model) SetCityRadius(rm float64) { m.cityR = rm }

func (m *Model) draw(hour int, dest bool, r *rand.Rand) geo.Point {
	total := m.background
	for _, l := range m.layers {
		total += l.weight * l.curve(dest)[hour%24]
	}
	x := r.Float64() * total
	for _, l := range m.layers {
		w := l.weight * l.curve(dest)[hour%24]
		if x < w {
			return poi.InDisc(l.pick.Pick().P, l.radius, r)
		}
		x -= w
	}
	return poi.InDisc(m.centre, m.cityR, r)
}

func (l layer) curve(dest bool) Curve {
	if dest {
		return l.dest
	}
	return l.origin
}

// Origin draws a pickup point for the hour.
func (m *Model) Origin(hour int, r *rand.Rand) geo.Point { return m.draw(hour, false, r) }

// Destination draws a drop-off point for the hour.
func (m *Model) Destination(hour int, r *rand.Rand) geo.Point { return m.draw(hour, true, r) }

// Shares returns each layer's share of origins at an hour, for reports and tests.
func (m *Model) Shares(hour int) map[string]float64 {
	total := m.background
	for _, l := range m.layers {
		total += l.weight * l.origin[hour%24]
	}
	out := map[string]float64{"background": m.background / total}
	for _, l := range m.layers {
		out[l.name] = l.weight * l.origin[hour%24] / total
	}
	return out
}
