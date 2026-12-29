// Package valhallafake is an in-process stand-in for a Valhalla pool. It answers
// /sources_to_targets, /route and /trace_attributes with geometrically consistent
// results so the spike tools can be tested and dry-run without tiles.
//
// It is not a router: matrix times are straight-line distance × RoadFactor ÷ SpeedMps,
// routes are straight lines, and map matching snaps points to a known path.
package valhallafake

import (
	"encoding/json"
	"math"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/h2a26/go/internal/geo"
)

// Server is the fake. Zero values give sensible defaults.
type Server struct {
	// Road is the true path the vehicle drove; trace points are snapped onto it. When
	// nil, the fake snaps to the route it served earlier that best fits the trace (so a
	// synth → match dry run behaves like real matching), or to the trace itself.
	Road []geo.Point
	// RoadWays optionally gives the OSM way ID of each Road segment (len(Road)-1), so
	// matched edges carry way IDs for toll detection.
	RoadWays []int64
	// NoEdgeEvery makes every n-th matched point lie on no edge (0 = never), which Valhalla does with a noisy trace:
	// it still says "matched", with the largest uint64 as the edge.
	NoEdgeEvery int
	// NoHeading refuses a route that names a direction, as Valhalla does when no road goes that way.
	NoHeading bool
	// SearchRadiusM: points further than this from Road are unmatched (default 50).
	SearchRadiusM float64
	RoadFactor    float64 // default 1.3
	SpeedMps      float64 // default 8.3 (30 km/h)
	// Latency, if set, is slept before answering, per endpoint ("matrix", "route", "trace").
	Latency func(endpoint string) time.Duration
	// FailEvery makes every n-th request fail with HTTP 500 (0 = never).
	FailEvery int64

	n      atomic.Int64
	mu     sync.Mutex
	routes [][]geo.Point
}

func (s *Server) remember(shape []geo.Point) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.routes) >= 1000 {
		s.routes = s.routes[1:]
	}
	s.routes = append(s.routes, shape)
}

// bestRoute returns the remembered route that the sampled points lie closest to.
func (s *Server) bestRoute(pts []geo.Point, radius float64) []geo.Point {
	s.mu.Lock()
	defer s.mu.Unlock()
	var best []geo.Point
	bestOff := radius
	step := max(1, len(pts)/10)
	for _, r := range s.routes {
		var sum float64
		n := 0
		for i := 0; i < len(pts); i += step {
			_, off := geo.Project(pts[i], r)
			sum += off
			n++
		}
		if mean := sum / float64(n); mean < bestOff {
			best, bestOff = r, mean
		}
	}
	return best
}

func (s *Server) defaults() (radius, factor, speed float64) {
	radius, factor, speed = s.SearchRadiusM, s.RoadFactor, s.SpeedMps
	if radius == 0 {
		radius = 50
	}
	if factor == 0 {
		factor = 1.3
	}
	if speed == 0 {
		speed = 8.3
	}
	return
}

type loc struct {
	Lat  float64 `json:"lat"`
	Lon  float64 `json:"lon"`
	Time int64   `json:"time"`
	// Heading is the car's direction at a route's origin.
	Heading *int `json:"heading"`
}

func (l loc) p() geo.Point { return geo.Point{Lat: l.Lat, Lng: l.Lon} }

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	endpoint := map[string]string{"/sources_to_targets": "matrix", "/route": "route", "/trace_attributes": "trace"}[r.URL.Path]
	if endpoint == "" || r.Method != http.MethodPost {
		writeErr(w, http.StatusNotFound, 106, "Try any of: /route /sources_to_targets /trace_attributes")
		return
	}
	if s.Latency != nil {
		time.Sleep(s.Latency(endpoint))
	}
	if s.FailEvery > 0 && s.n.Add(1)%s.FailEvery == 0 {
		writeErr(w, http.StatusInternalServerError, 0, "injected failure")
		return
	}
	var req struct {
		Sources   []loc `json:"sources"`
		Targets   []loc `json:"targets"`
		Locations []loc `json:"locations"`
		Shape     []loc `json:"shape"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, 100, "Failed to parse json request")
		return
	}
	switch endpoint {
	case "matrix":
		s.matrix(w, req.Sources, req.Targets)
	case "route":
		s.route(w, req.Locations)
	case "trace":
		s.trace(w, req.Shape)
	}
}

func writeErr(w http.ResponseWriter, status, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error_code": code, "error": msg, "status_code": status})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) matrix(w http.ResponseWriter, sources, targets []loc) {
	if len(sources) == 0 || len(targets) == 0 {
		writeErr(w, http.StatusBadRequest, 120, "Insufficient number of locations provided")
		return
	}
	_, factor, speed := s.defaults()
	rows := make([][]map[string]any, len(sources))
	for i, a := range sources {
		for j, b := range targets {
			d := geo.Distance(a.p(), b.p()) * factor
			rows[i] = append(rows[i], map[string]any{
				"from_index": i, "to_index": j, "distance": d / 1000, "time": math.Round(d / speed),
			})
		}
	}
	writeJSON(w, map[string]any{"sources_to_targets": rows, "units": "kilometers"})
}

func (s *Server) route(w http.ResponseWriter, locations []loc) {
	if len(locations) < 2 {
		writeErr(w, http.StatusBadRequest, 120, "Insufficient number of locations provided")
		return
	}
	if s.NoHeading && locations[0].Heading != nil {
		writeErr(w, http.StatusBadRequest, 442, "No path could be found for input")
		return
	}
	_, _, speed := s.defaults()
	pts := make([]geo.Point, len(locations))
	for i, l := range locations {
		pts[i] = l.p()
	}
	// The served shape is the straight line, bent nowhere; its length is reported as is
	// so that a trace along it can be matched back to the same distance.
	shape := geo.Densify(pts, 100)
	s.remember(shape)
	length := geo.PathLength(shape)
	last := len(shape) - 1
	writeJSON(w, map[string]any{"trip": map[string]any{
		"summary": map[string]any{"length": length / 1000, "time": math.Round(length / speed)},
		"legs": []map[string]any{{"shape": geo.EncodePolyline(shape, 6), "maneuvers": []map[string]any{ // start, destination
			{"type": 1, "begin_shape_index": 0, "end_shape_index": last},
			{"type": 4, "begin_shape_index": last, "end_shape_index": last},
		}}},
		"status": 0,
	}})
}

func (s *Server) trace(w http.ResponseWriter, shape []loc) {
	if len(shape) < 2 {
		writeErr(w, http.StatusBadRequest, 123, "Insufficient shape provided")
		return
	}
	radius, _, _ := s.defaults()
	pts := make([]geo.Point, len(shape))
	for i, l := range shape {
		pts[i] = l.p()
	}
	road := s.Road
	if road == nil {
		road = s.bestRoute(pts, radius)
	}
	if road == nil {
		road = pts
	}
	// Snap each point; matched length is the distance along the road between the first
	// and last matched projections, which is what a perfect matcher would bill.
	type mp struct {
		Type          string  `json:"type"`
		DistFromTrace float64 `json:"distance_from_trace_point"`
		EdgeIndex     *uint64 `json:"edge_index,omitempty"`
	}
	matched := make([]mp, len(shape))
	alongs := make([]float64, len(shape))
	first, last := math.Inf(1), math.Inf(-1)
	for i, l := range shape {
		along, off := geo.Project(l.p(), road)
		alongs[i] = along
		if off > radius {
			matched[i] = mp{Type: "unmatched", DistFromTrace: off} // Valhalla names no edge
			continue
		}
		matched[i] = mp{Type: "matched", DistFromTrace: off, EdgeIndex: new(uint64)}
		first, last = math.Min(first, along), math.Max(last, along)
	}
	if math.IsInf(first, 1) {
		writeErr(w, http.StatusBadRequest, 442, "No suitable edges near location")
		return
	}
	outShape := subPath(road, first, last)
	edges := []map[string]any{{"length": (last - first) / 1000, "way_id": 1, "toll": false}}
	if s.Road != nil && len(s.RoadWays) == len(s.Road)-1 {
		edges = wayEdges(s.Road, s.RoadWays, first, last)
		// Each matched point names the edge it lies on, as Valhalla does.
		for i := range matched {
			if matched[i].Type == "unmatched" {
				continue
			}
			end := first
			for k, e := range edges {
				end += e["length"].(float64) * 1000
				if alongs[i] <= end+0.001 || k == len(edges)-1 {
					*matched[i].EdgeIndex = uint64(k)
					break
				}
			}
		}
	}
	if s.NoEdgeEvery > 0 {
		for i := range matched {
			if matched[i].EdgeIndex != nil && i%s.NoEdgeEvery == s.NoEdgeEvery-1 {
				*matched[i].EdgeIndex = math.MaxUint64
			}
		}
	}
	writeJSON(w, map[string]any{
		"edges": edges, "shape": geo.EncodePolyline(outShape, 6), "matched_points": matched, "units": "kilometers",
	})
}

// wayEdges splits [from, to] along road into one edge per run of segments with the same way.
func wayEdges(road []geo.Point, ways []int64, from, to float64) []map[string]any {
	var out []map[string]any
	var cum float64
	for i := 1; i < len(road); i++ {
		seg := geo.Distance(road[i-1], road[i])
		a, b := cum, cum+seg
		cum = b
		lo, hi := math.Max(a, from), math.Min(b, to)
		if hi <= lo {
			continue
		}
		w := ways[i-1]
		if n := len(out); n > 0 && out[n-1]["way_id"] == w {
			out[n-1]["length"] = out[n-1]["length"].(float64) + (hi-lo)/1000
			continue
		}
		out = append(out, map[string]any{"length": (hi - lo) / 1000, "way_id": w, "toll": false})
	}
	return out
}

// subPath returns the part of path between two along-path distances.
func subPath(path []geo.Point, from, to float64) []geo.Point {
	var out []geo.Point
	var cum float64
	for i := 1; i < len(path); i++ {
		seg := geo.Distance(path[i-1], path[i])
		a, b := cum, cum+seg
		if b >= from && a <= to && seg > 0 {
			s := math.Max(0, (from-a)/seg)
			e := math.Min(1, (to-a)/seg)
			if len(out) == 0 {
				out = append(out, geo.Lerp(path[i-1], path[i], s))
			}
			out = append(out, geo.Lerp(path[i-1], path[i], e))
		}
		cum = b
	}
	return out
}
