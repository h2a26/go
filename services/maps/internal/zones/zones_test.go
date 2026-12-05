package zones

import (
	"errors"
	"testing"

	"github.com/uber/h3-go/v4"

	"github.com/h2a26/go/internal/geo"
)

func square(lat, lng, half float64) Ring {
	return Ring{{Lat: lat - half, Lng: lng - half}, {Lat: lat - half, Lng: lng + half}, {Lat: lat + half, Lng: lng + half},
		{Lat: lat + half, Lng: lng - half}, {Lat: lat - half, Lng: lng - half}}
}

func TestContainsWithHole(t *testing.T) {
	m := MultiPolygon{{square(3, 101, 1), square(3, 101, 0.2)}, {square(10, 110, 0.5)}}
	for _, c := range []struct {
		p    geo.Point
		want bool
	}{
		{geo.Point{Lat: 3.5, Lng: 101.5}, true},   // in the exterior
		{geo.Point{Lat: 3.0, Lng: 101.0}, false},  // in the hole
		{geo.Point{Lat: 10.1, Lng: 110.2}, true},  // second polygon
		{geo.Point{Lat: 5.0, Lng: 101.0}, false},  // outside
		{geo.Point{Lat: 3.9, Lng: 101.95}, true},  // near a corner
		{geo.Point{Lat: 2.0, Lng: 102.01}, false}, // just outside an edge
	} {
		if got := m.Contains(c.p); got != c.want {
			t.Errorf("%v: %v", c.p, got)
		}
	}
}

func TestParseGeoJSON(t *testing.T) {
	m, err := ParseGeoJSON([]byte(`{"type":"MultiPolygon","coordinates":[[[[101,3],[102,3],[102,4],[101,4],[101,3]]]]}`))
	if err != nil || len(m) != 1 || len(m[0][0]) != 5 || m[0][0][1] != (geo.Point{Lat: 3, Lng: 102}) {
		t.Fatalf("%v %v", m, err)
	}
	if _, err := ParseGeoJSON([]byte(`{"type":"Point","coordinates":[1,2]}`)); err == nil {
		t.Fatal("a point is not a zone")
	}
}

func TestLookupCityRegionAndZones(t *testing.T) {
	centre := geo.Point{Lat: 3.139, Lng: 101.6869}
	cell, _ := h3.LatLngToCell(h3.LatLng{Lat: centre.Lat, Lng: centre.Lng}, 5)
	ix := New(Data{
		Cities:  []City{{Code: "KUL", Area: MultiPolygon{{square(3.1, 101.6, 0.5)}}, SpeedKmh: 25}},
		Zones:   []Zone{{ID: "KUL-X", City: "KUL", Kind: "AIRPORT", Geom: MultiPolygon{{square(3.139, 101.6869, 0.01)}}}},
		Regions: map[string]int{cell.String(): 4},
		Version: "v1",
	})
	r := ix.Lookup(centre)
	if r.City != "KUL" || !r.InServiceArea || r.Region != 4 || len(r.Zones) != 1 || r.Zones[0].ID != "KUL-X" {
		t.Fatalf("%+v", r)
	}
	if r := ix.Lookup(geo.Point{Lat: 1.3, Lng: 103.8}); r.InServiceArea || r.Region != -1 || r.City != "" {
		t.Fatalf("outside: %+v", r)
	}
	cells, err := ix.Cells("KUL", 5)
	if err != nil || len(cells) == 0 {
		t.Fatal(cells, err)
	}
	found := false
	for _, c := range cells {
		found = found || c == cell.String()
	}
	if !found {
		t.Fatal("the centre's cell is not in the cover")
	}
	if _, err := ix.Cells("SIN", 5); !errors.Is(err, ErrNoCity) {
		t.Fatal(err)
	}
}
