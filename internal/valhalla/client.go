// Package valhalla is a minimal client for the three Valhalla endpoints the maps service
// uses (maps TSD §5.1): /sources_to_targets, /route and /trace_attributes.
package valhalla

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"time"

	"github.com/h2a26/go/internal/geo"
)

// Client talks to one Valhalla pool over HTTP/1.1 keep-alive.
type Client struct {
	BaseURL string
	HTTP    *http.Client
}

// NewClient returns a client with a connection pool sized for load tests.
func NewClient(baseURL string, maxConns int) *Client {
	tr := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:        maxConns,
		MaxIdleConnsPerHost: maxConns,
		MaxConnsPerHost:     maxConns,
		IdleConnTimeout:     90 * time.Second,
		ForceAttemptHTTP2:   false, // Valhalla serves HTTP/1.1
	}
	return &Client{BaseURL: baseURL, HTTP: &http.Client{Transport: tr}}
}

// Error is a non-200 answer from Valhalla.
type Error struct {
	Status  int    `json:"-"`
	Code    int    `json:"error_code"`
	Message string `json:"error"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("valhalla: http %d code %d: %s", e.Status, e.Code, e.Message)
}

type loc struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
}

func locs(pts []geo.Point) []loc {
	out := make([]loc, len(pts))
	for i, p := range pts {
		out[i] = loc{p.Lat, p.Lng}
	}
	return out
}

func (c *Client) post(ctx context.Context, path string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		e := &Error{Status: resp.StatusCode}
		_ = json.Unmarshal(data, e)
		if e.Message == "" {
			e.Message = string(bytes.TrimSpace(data[:min(len(data), 200)]))
		}
		return e
	}
	return json.Unmarshal(data, out)
}

// MatrixResult holds durations in seconds and distances in km; NaN-free: unreachable pairs are -1.
type MatrixResult struct {
	Durations [][]float64
	Distances [][]float64
}

// Matrix calls /sources_to_targets with auto or motorcycle costing.
func (c *Client) Matrix(ctx context.Context, sources, targets []geo.Point, costing string) (*MatrixResult, error) {
	body := map[string]any{"sources": locs(sources), "targets": locs(targets), "costing": costing, "units": "kilometers"}
	var raw struct {
		S2T json.RawMessage `json:"sources_to_targets"`
	}
	if err := c.post(ctx, "/sources_to_targets", body, &raw); err != nil {
		return nil, err
	}
	return parseMatrix(raw.S2T)
}

func parseMatrix(raw json.RawMessage) (*MatrixResult, error) {
	// Verbose form: [[{"time":..,"distance":..}]]. Concise form: {"durations":[[..]],"distances":[[..]]}.
	var verbose [][]struct {
		Time     *float64 `json:"time"`
		Distance *float64 `json:"distance"`
	}
	if err := json.Unmarshal(raw, &verbose); err == nil {
		res := &MatrixResult{}
		for _, row := range verbose {
			d, k := make([]float64, len(row)), make([]float64, len(row))
			for j, cell := range row {
				d[j], k[j] = -1, -1
				if cell.Time != nil {
					d[j] = *cell.Time
				}
				if cell.Distance != nil {
					k[j] = *cell.Distance
				}
			}
			res.Durations = append(res.Durations, d)
			res.Distances = append(res.Distances, k)
		}
		return res, nil
	}
	var concise struct {
		Durations [][]*float64 `json:"durations"`
		Distances [][]*float64 `json:"distances"`
	}
	if err := json.Unmarshal(raw, &concise); err != nil {
		return nil, fmt.Errorf("valhalla: unexpected matrix shape: %w", err)
	}
	conv := func(in [][]*float64) [][]float64 {
		out := make([][]float64, len(in))
		for i, row := range in {
			out[i] = make([]float64, len(row))
			for j, v := range row {
				out[i][j] = -1
				if v != nil {
					out[i][j] = *v
				}
			}
		}
		return out
	}
	return &MatrixResult{Durations: conv(concise.Durations), Distances: conv(concise.Distances)}, nil
}

// RouteResult is the summary of a route.
type RouteResult struct {
	LengthKm float64
	TimeS    float64
	HasToll  bool
	Shape    []geo.Point
}

// Route calls /route. When departAt is not zero it is sent as a depart-at date_time in
// the origin's local time (Valhalla's date_time type 1).
func (c *Client) Route(ctx context.Context, points []geo.Point, costing string, departAt time.Time) (*RouteResult, error) {
	body := map[string]any{"locations": locs(points), "costing": costing, "units": "kilometers"}
	if !departAt.IsZero() {
		body["date_time"] = map[string]any{"type": 1, "value": departAt.Format("2006-01-02T15:04")}
	}
	var raw struct {
		Trip struct {
			Summary struct {
				Length  float64 `json:"length"`
				Time    float64 `json:"time"`
				HasToll bool    `json:"has_toll"`
			} `json:"summary"`
			Legs []struct {
				Shape string `json:"shape"`
			} `json:"legs"`
		} `json:"trip"`
	}
	if err := c.post(ctx, "/route", body, &raw); err != nil {
		return nil, err
	}
	res := &RouteResult{LengthKm: raw.Trip.Summary.Length, TimeS: raw.Trip.Summary.Time, HasToll: raw.Trip.Summary.HasToll}
	for _, leg := range raw.Trip.Legs {
		pts, err := geo.DecodePolyline(leg.Shape, 6)
		if err != nil {
			return nil, err
		}
		res.Shape = append(res.Shape, pts...)
	}
	return res, nil
}

// TracePoint is one GPS fix sent for map matching.
type TracePoint struct {
	geo.Point
	Time time.Time
}

// TraceOptions tune the matcher (maps TSD §5.4 step 2).
type TraceOptions struct {
	GPSAccuracyM      float64
	SearchRadiusM     float64
	BreakageDistanceM float64
}

// Edge is one matched road edge.
type Edge struct {
	LengthKm float64 `json:"length"`
	WayID    int64   `json:"way_id"`
	Toll     bool    `json:"toll"`
}

// NoEdge is the EdgeIndex of a point that lies on no matched edge.
const NoEdge = -1

// MatchedPoint says how one input point was matched.
type MatchedPoint struct {
	Type          string  `json:"type"` // matched, interpolated, unmatched
	DistFromTrace float64 `json:"distance_from_trace_point"`
	EdgeIndex     int     `json:"edge_index"` // into TraceResult.Edges, or NoEdge
}

// UnmarshalJSON reads a missing edge as NoEdge, and so Valhalla's own mark for it: the largest uint64, which it gives
// to some points of a noisy trace that it still calls "matched".
func (m *MatchedPoint) UnmarshalJSON(b []byte) error {
	var raw struct {
		Type          string  `json:"type"`
		DistFromTrace float64 `json:"distance_from_trace_point"`
		EdgeIndex     *uint64 `json:"edge_index"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*m = MatchedPoint{Type: raw.Type, DistFromTrace: raw.DistFromTrace, EdgeIndex: NoEdge}
	if raw.EdgeIndex != nil && *raw.EdgeIndex <= math.MaxInt32 {
		m.EdgeIndex = int(*raw.EdgeIndex)
	}
	return nil
}

// TraceResult is the answer from /trace_attributes.
type TraceResult struct {
	Edges   []Edge
	Shape   []geo.Point
	Matched []MatchedPoint
}

// LengthKm sums matched edge lengths.
func (r *TraceResult) LengthKm() float64 {
	var s float64
	for _, e := range r.Edges {
		s += e.LengthKm
	}
	return s
}

// TraceAttributes calls /trace_attributes with shape_match=map_snap.
func (c *Client) TraceAttributes(ctx context.Context, pts []TracePoint, costing string, o TraceOptions) (*TraceResult, error) {
	type shapePt struct {
		Lat  float64 `json:"lat"`
		Lon  float64 `json:"lon"`
		Time int64   `json:"time"`
	}
	shape := make([]shapePt, len(pts))
	for i, p := range pts {
		shape[i] = shapePt{p.Lat, p.Lng, p.Time.Unix()}
	}
	topts := map[string]any{}
	if o.GPSAccuracyM > 0 {
		topts["gps_accuracy"] = o.GPSAccuracyM
	}
	if o.SearchRadiusM > 0 {
		topts["search_radius"] = o.SearchRadiusM
	}
	if o.BreakageDistanceM > 0 {
		topts["breakage_distance"] = o.BreakageDistanceM
	}
	body := map[string]any{
		"shape": shape, "costing": costing, "shape_match": "map_snap", "use_timestamps": true,
		"units": "kilometers", "trace_options": topts,
		"filters": map[string]any{"action": "include", "attributes": []string{
			"edge.length", "edge.way_id", "edge.toll", "shape",
			"matched.type", "matched.distance_from_trace_point", "matched.edge_index",
		}},
	}
	var raw struct {
		Edges   []Edge         `json:"edges"`
		Shape   string         `json:"shape"`
		Matched []MatchedPoint `json:"matched_points"`
	}
	if err := c.post(ctx, "/trace_attributes", body, &raw); err != nil {
		return nil, err
	}
	shapePts, err := geo.DecodePolyline(raw.Shape, 6)
	if err != nil {
		return nil, err
	}
	return &TraceResult{Edges: raw.Edges, Shape: shapePts, Matched: raw.Matched}, nil
}

// EdgeWalk returns the edges along an exact road shape, such as a route's (/trace_attributes
// with shape_match=edge_walk): the way IDs a route passes, for its tolls.
func (c *Client) EdgeWalk(ctx context.Context, shape []geo.Point, costing string) ([]Edge, error) {
	body := map[string]any{
		"encoded_polyline": geo.EncodePolyline(shape, 6), "costing": costing, "shape_match": "edge_walk",
		"units":   "kilometers",
		"filters": map[string]any{"action": "include", "attributes": []string{"edge.length", "edge.way_id", "edge.toll"}},
	}
	var raw struct {
		Edges []Edge `json:"edges"`
	}
	if err := c.post(ctx, "/trace_attributes", body, &raw); err != nil {
		return nil, err
	}
	return raw.Edges, nil
}

// Status is Valhalla's /status: its version and when its tiles were built.
type Status struct {
	Version             string `json:"version"`
	TilesetLastModified int64  `json:"tileset_last_modified"`
}

// Status calls /status.
func (c *Client) Status(ctx context.Context) (*Status, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/status", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &Error{Status: resp.StatusCode, Message: "status"}
	}
	var st Status
	return &st, json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&st)
}
