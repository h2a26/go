package valhalla_test

import (
	"context"
	"errors"
	"math"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/h2a26/go/tools/internal/geo"
	"github.com/h2a26/go/tools/internal/valhalla"
	"github.com/h2a26/go/tools/internal/valhallafake"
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

func TestErrorsAreTyped(t *testing.T) {
	srv := httptest.NewServer(&valhallafake.Server{FailEvery: 1})
	defer srv.Close()
	_, err := valhalla.NewClient(srv.URL, 1).Matrix(context.Background(), []geo.Point{klcc}, []geo.Point{klcc}, "auto")
	var ve *valhalla.Error
	if !errors.As(err, &ve) || ve.Status != 500 {
		t.Fatal(err)
	}
}
