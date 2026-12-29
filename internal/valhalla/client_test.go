package valhalla_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/internal/valhalla"
	"github.com/h2a26/go/internal/valhallafake"
)

var klcc = geo.Point{Lat: 3.1579, Lng: 101.7123}

func TestClientAgainstFake(t *testing.T) {
	road := geo.Densify([]geo.Point{klcc, geo.Offset(klcc, 90, 2000), geo.Offset(geo.Offset(klcc, 90, 2000), 0, 1000)}, 50)
	srv := httptest.NewServer(&valhallafake.Server{Road: road})
	defer srv.Close()
	c := valhalla.NewClient(srv.URL, 4)
	ctx := context.Background()

	m, err := c.Matrix(ctx, []geo.Point{klcc}, []geo.Point{road[10], road[20]}, "auto")
	if err != nil || len(m.Durations) != 1 || len(m.Durations[0]) != 2 || m.Durations[0][1] <= m.Durations[0][0] {
		t.Fatal(m, err)
	}

	r, err := c.Route(ctx, []geo.Point{klcc, road[len(road)-1]}, "auto", time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC))
	if err != nil || r.LengthKm <= 0 || len(r.Shape) < 2 {
		t.Fatal(r, err)
	}

	var pts []valhalla.TracePoint
	t0 := time.Unix(1_800_000_000, 0)
	for i, p := range road {
		pts = append(pts, valhalla.TracePoint{Point: geo.Offset(p, 0, 5), Time: t0.Add(time.Duration(i) * 2 * time.Second)})
	}
	tr, err := c.TraceAttributes(ctx, pts, "auto", valhalla.TraceOptions{GPSAccuracyM: 10})
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(tr.LengthKm()-3.0) > 0.01 || len(tr.Matched) != len(pts) || tr.Matched[0].Type != "matched" {
		t.Fatalf("length %.3f matched %d", tr.LengthKm(), len(tr.Matched))
	}
}

// On a noisy trace Valhalla calls some points "matched" though they lie on no edge, and gives them the largest uint64
// as their edge. The rest of the trace must still count.
func TestAMatchedPointWithoutAnEdge(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"edges":[{"length":0.5,"way_id":7}],"shape":"","matched_points":[
			{"type":"matched","edge_index":0,"distance_from_trace_point":4.2},
			{"type":"matched","edge_index":18446744073709551615,"distance_from_trace_point":48.405158},
			{"type":"unmatched","distance_from_trace_point":0.0},
			{"type":"interpolated","edge_index":3,"distance_from_trace_point":2.0}]}`))
	}))
	defer srv.Close()
	r, err := valhalla.NewClient(srv.URL, 1).TraceAttributes(context.Background(), []valhalla.TracePoint{{Point: klcc}, {Point: klcc}}, "auto", valhalla.TraceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var got []int
	for _, m := range r.Matched {
		got = append(got, m.EdgeIndex)
	}
	if want := []int{0, valhalla.NoEdge, valhalla.NoEdge, 3}; !slices.Equal(got, want) {
		t.Fatalf("edges %v, want %v", got, want)
	}
	if r.Matched[1].Type != "matched" || r.Matched[1].DistFromTrace != 48.405158 || r.LengthKm() != 0.5 {
		t.Fatalf("%+v", r)
	}
}

func TestErrorsAreTyped(t *testing.T) {
	srv := httptest.NewServer(&valhallafake.Server{FailEvery: 1})
	defer srv.Close()
	_, err := valhalla.NewClient(srv.URL, 1).Matrix(context.Background(), []geo.Point{klcc}, []geo.Point{klcc}, "auto")
	var ve *valhalla.Error
	if !errors.As(err, &ve) || ve.Status != 500 {
		t.Fatal(err)
	}
}

// The direction needs its three companions, only at the origin, and the lanes are asked for with
// the maneuvers, whose indexes run on over the legs.
func TestRouteOfACar(t *testing.T) {
	var got map[string]any
	line := geo.EncodePolyline([]geo.Point{klcc, geo.Offset(klcc, 0, 100), geo.Offset(klcc, 0, 200)}, 6)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = nil
		_ = json.NewDecoder(r.Body).Decode(&got)
		leg := `{"shape":` + strconv.Quote(line) + `,"maneuvers":[{"type":1,"begin_shape_index":0,"end_shape_index":2},{"type":4,"begin_shape_index":2,"end_shape_index":2}]}`
		_, _ = w.Write([]byte(`{"trip":{"summary":{"length":0.4,"time":60},"legs":[` + leg + `,` + leg + `]}}`))
	}))
	defer srv.Close()
	c := valhalla.NewClient(srv.URL, 1)
	pts := []geo.Point{klcc, geo.Offset(klcc, 0, 200)}
	r, err := c.RouteWith(context.Background(), pts, "auto", valhalla.RouteOptions{Maneuvers: true,
		Heading: &valhalla.Heading{Deg: 0, ToleranceDeg: 45, RadiusM: 15}})
	if err != nil || len(r.Maneuvers) != 4 || r.Maneuvers[3].BeginIndex != 5 || len(r.Shape) != 6 {
		t.Fatalf("%+v %v", r, err)
	}
	from, to := got["locations"].([]any)[0].(map[string]any), got["locations"].([]any)[1].(map[string]any)
	if from["heading"] != 0.0 || from["heading_tolerance"] != 45.0 || from["radius"] != 15.0 || from["rank_candidates"] != false ||
		len(to) != 2 || got["turn_lanes"] != true {
		t.Fatalf("asked %v", got)
	}
	if r, err := c.Route(context.Background(), pts, "auto", time.Time{}); err != nil || r.Maneuvers != nil {
		t.Fatalf("%+v %v", r, err)
	}
	if from := got["locations"].([]any)[0].(map[string]any); len(from) != 2 || got["turn_lanes"] != nil {
		t.Fatalf("a plain route asked %v", got)
	}
}
