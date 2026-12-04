package demand

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
)

// placeWeight weights OSM places by how many trips they plausibly draw. The values are a
// starting point; S-04 reports results with ±30% demand sensitivity anyway.
func placeWeight(tags map[string]any) (kind string, w float64) {
	get := func(k string) string { v, _ := tags[k].(string); return v }
	switch {
	case get("aeroway") == "terminal":
		return "airport", 30
	case get("railway") == "station", get("public_transport") == "station":
		return "station", 8
	case get("shop") == "mall":
		return "mall", 10
	case get("amenity") == "hospital":
		return "hospital", 6
	case get("amenity") == "university", get("amenity") == "college":
		return "campus", 5
	case get("tourism") == "hotel":
		return "hotel", 3
	case get("building") == "office", get("office") != "":
		return "office", 2
	case get("amenity") == "place_of_worship":
		return "worship", 2
	case get("amenity") != "", get("shop") != "", get("leisure") != "":
		return "other", 1
	}
	return "", 0
}

// ConvertOSMPlaces turns `osmium export` GeoJSON (points and polygons with tags as
// properties) into the name,lat,lng,weight CSV the layers use. Polygons count at the
// mean of their outer ring. Features without a known kind are skipped.
func ConvertOSMPlaces(in io.Reader, out io.Writer) (map[string]int, error) {
	var fc struct {
		Features []struct {
			Geometry struct {
				Type        string          `json:"type"`
				Coordinates json.RawMessage `json:"coordinates"`
			} `json:"geometry"`
			Properties map[string]any `json:"properties"`
		} `json:"features"`
	}
	if err := json.NewDecoder(in).Decode(&fc); err != nil {
		return nil, err
	}
	w := csv.NewWriter(out)
	_ = w.Write([]string{"name", "lat", "lng", "weight"})
	counts := map[string]int{}
	for _, f := range fc.Features {
		kind, weight := placeWeight(f.Properties)
		if weight == 0 {
			continue
		}
		var ring [][]float64
		switch f.Geometry.Type {
		case "Point":
			var c []float64
			if err := json.Unmarshal(f.Geometry.Coordinates, &c); err != nil || len(c) < 2 {
				return nil, fmt.Errorf("bad point")
			}
			ring = [][]float64{c}
		case "Polygon":
			var rings [][][]float64
			if err := json.Unmarshal(f.Geometry.Coordinates, &rings); err != nil || len(rings) == 0 {
				return nil, fmt.Errorf("bad polygon")
			}
			ring = rings[0]
		case "MultiPolygon":
			var polys [][][][]float64
			if err := json.Unmarshal(f.Geometry.Coordinates, &polys); err != nil || len(polys) == 0 || len(polys[0]) == 0 {
				return nil, fmt.Errorf("bad multipolygon")
			}
			ring = polys[0][0]
		default:
			continue
		}
		var lat, lng float64
		for _, c := range ring {
			lng += c[0]
			lat += c[1]
		}
		n := float64(len(ring))
		name, _ := f.Properties["name"].(string)
		if name == "" {
			name = kind
		}
		_ = w.Write([]string{name, strconv.FormatFloat(lat/n, 'f', 6, 64), strconv.FormatFloat(lng/n, 'f', 6, 64), strconv.FormatFloat(weight, 'f', 0, 64)})
		counts[kind]++
	}
	w.Flush()
	return counts, w.Error()
}
