package main

import (
	"bytes"
	"context"
	"math"
	"math/rand/v2"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/h2a26/go/tools/internal/geo"
	"github.com/h2a26/go/tools/internal/trace"
	"github.com/h2a26/go/tools/internal/valhalla"
	"github.com/h2a26/go/tools/internal/valhallafake"
)

var origin = geo.Point{Lat: 3.1579, Lng: 101.7123}

// lShape is a 30 km L-shaped road: driven in 40 minutes, so it needs three overlapping chunks.
func lShape() []geo.Point {
	corner := geo.Offset(origin, 90, 15000)
	return geo.Densify([]geo.Point{origin, corner, geo.Offset(corner, 0, 15000)}, 50)
}

func testDrive() (Drive, *httptest.Server) {
	road := lShape()
	r := rand.New(rand.NewPCG(5, 6))
	pts := trace.Synthesize(road, time.Unix(1_800_000_000, 0), 40*time.Minute, time.Second, 4, r)
	d := Drive{Meta: Meta{ID: "d1", TruthKm: geo.PathLength(road) / 1000,
		Tunnels: []Tunnel{{Point: trace.At(road, 7000), RadiusM: 400}}}, Points: pts}
	return d, httptest.NewServer(&valhallafake.Server{Road: road})
}

func TestMatchOriginalIsAccurateAcrossChunks(t *testing.T) {
	d, srv := testDrive()
	defer srv.Close()
	o := match(context.Background(), valhalla.NewClient(srv.URL, 2), resample(d.Points, 2*time.Second), DefaultParams(), nil)
	if o.Status != "ok" || o.Chunks != 3 { // 0–20, 19:30–39:30, 39:00–40:00
		t.Fatalf("%+v", o)
	}
	if err := math.Abs(o.MatchedKm-d.Meta.TruthKm) / d.Meta.TruthKm; err > 0.005 {
		t.Fatalf("matched %.3f km vs truth %.3f km", o.MatchedKm, d.Meta.TruthKm)
	}
	if o.Confidence < 0.9 {
		t.Fatalf("confidence %.3f", o.Confidence)
	}
}

func TestSparseAndSpoof(t *testing.T) {
	d, srv := testDrive()
	defer srv.Close()
	c := valhalla.NewClient(srv.URL, 2)
	base := resample(d.Points, 2*time.Second)
	if o := match(context.Background(), c, trace.Gap(base, 2500), DefaultParams(), nil); o.Status != "TRACE_TOO_SPARSE" {
		t.Fatalf("2.5 km gap: %+v", o)
	}
	// A spoofed jump is removed by the speed filter, so distance stays right.
	o := match(context.Background(), c, trace.SpoofJump(base, 5000, 10), DefaultParams(), nil)
	if o.Status != "ok" || math.Abs(o.MatchedKm-d.Meta.TruthKm)/d.Meta.TruthKm > 0.01 {
		t.Fatalf("spoof: %+v", o)
	}
}

func TestCleanDropsBadFixes(t *testing.T) {
	t0 := time.Unix(0, 0)
	pts := []trace.Point{
		{Point: origin, T: t0, AccuracyM: 5},
		{Point: geo.Offset(origin, 0, 20), T: t0.Add(2 * time.Second), AccuracyM: 80}, // inaccurate
		{Point: geo.Offset(origin, 0, 30), T: t0.Add(2 * time.Second), AccuracyM: 5},  // kept
		{Point: geo.Offset(origin, 0, 31), T: t0.Add(2 * time.Second), AccuracyM: 5},  // duplicate time
		{Point: geo.Offset(origin, 0, 900), T: t0.Add(4 * time.Second), AccuracyM: 5}, // 435 m/s jump
		{Point: geo.Offset(origin, 0, 60), T: t0.Add(4 * time.Second), AccuracyM: 5},  // duplicate time of a dropped fix: kept
	}
	if got := clean(pts, DefaultParams()); len(got) != 3 {
		t.Fatalf("kept %d", len(got))
	}
}

func TestRunAndCalibrate(t *testing.T) {
	d, srv := testDrive()
	defer srv.Close()
	rows := runAll(context.Background(), valhalla.NewClient(srv.URL, 4), []Drive{d}, allVariants, 2*time.Second, DefaultParams(), nil, 4, 1)
	if len(rows) != len(allVariants) {
		t.Fatalf("%d rows", len(rows))
	}
	var buf bytes.Buffer
	if err := writeRows(&buf, rows); err != nil {
		t.Fatal(err)
	}
	back, err := readRows(&buf)
	if err != nil || len(back) != len(rows) || back[0].Variant != "original" {
		t.Fatal(err, back)
	}
	c := calibrate(back, 3, 0.95, 1)
	if c.Originals != 1 || c.MedianAbsErr > 0.5 {
		t.Fatalf("%+v", c)
	}
}

func TestCalibrateRule(t *testing.T) {
	var rows []Row
	add := func(conf, err float64, n int) {
		for range n {
			rows = append(rows, Row{Variant: "drop50", Status: "ok", Confidence: conf, ErrPct: err})
		}
	}
	add(0.95, 1, 50)  // high confidence, accurate
	add(0.75, 2, 50)  // still accurate
	add(0.55, 10, 50) // inaccurate
	add(0.30, 1, 50)  // accurate again (a dip that must not be chosen)
	rows = append(rows, Row{Variant: "original", Status: "ok", Confidence: 0.5, ErrPct: 1}, Row{Variant: "original", Status: "ok", Confidence: 0.9, ErrPct: 1})
	c := calibrate(rows, 3, 0.95, 30)
	if !c.Found || c.Threshold != 0.75 || c.OriginalBelow != 0.5 {
		t.Fatalf("%+v", c)
	}
}

// Plaza A spans two consecutive ways and must count once; plaza C is never crossed. The
// 40-minute drive spans three chunks, so a crossing in an overlap must not count twice.
func TestTollDetection(t *testing.T) {
	road := lShape()
	ways := make([]int64, len(road)-1)
	for i := range ways {
		ways[i] = 100 + int64(i/20) // a new way every ~1 km
	}
	tolls, err := readTolls(strings.NewReader("id,highway,osm_way_ids\n# comment\nA,NKVE,103;104\nB,LDP,120\nC,SKVE,999\n"))
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewPCG(5, 6))
	pts := trace.Synthesize(road, time.Unix(1_800_000_000, 0), 40*time.Minute, time.Second, 3, r)
	srv := httptest.NewServer(&valhallafake.Server{Road: road, RoadWays: ways})
	defer srv.Close()
	o := match(context.Background(), valhalla.NewClient(srv.URL, 2), resample(pts, 2*time.Second), DefaultParams(), tolls)
	if o.Status != "ok" || strings.Join(o.Tolls, ",") != "A,B" {
		t.Fatalf("crossings %v (%s)", o.Tolls, o.Status)
	}
	s := scoreTolls([]string{"A", "B"}, o.Tolls)
	if s.Rate() != 1 || s.Extra() != 0 {
		t.Fatalf("%+v", s)
	}
	if s := scoreTolls([]string{"A"}, []string{"A", "C"}); s.Rate() != 1 || s.Extra() != 1 {
		t.Fatalf("an unpaid detection must count as extra: %+v", s)
	}
	if _, err := readTolls(strings.NewReader("A,x,1\nB,y,1\n")); err == nil {
		t.Fatal("a way in two plazas must be rejected")
	}
}

// Closed systems charge once per entry/exit pair, so the pair must not count as two
// unpaid plazas (criterion 6 would fail on every PLUS drive otherwise).
func TestClosedSystemTolls(t *testing.T) {
	tolls, err := readTolls(strings.NewReader(`id,network,osm_way_ids,system
JD,PLUS,110,CLOSED
BR,PLUS,125,CLOSED
SG,PLUS,129,CLOSED
LDP1,LDP,120,OPEN
`))
	if err != nil {
		t.Fatal(err)
	}
	road := lShape()
	ways := make([]int64, len(road)-1)
	for i := range ways {
		ways[i] = 100 + int64(i/20)
	}
	r := rand.New(rand.NewPCG(7, 8))
	pts := trace.Synthesize(road, time.Unix(1_800_000_000, 0), 40*time.Minute, time.Second, 3, r)
	srv := httptest.NewServer(&valhallafake.Server{Road: road, RoadWays: ways})
	defer srv.Close()
	o := match(context.Background(), valhalla.NewClient(srv.URL, 2), resample(pts, 2*time.Second), DefaultParams(), tolls)
	if o.Status != "ok" {
		t.Fatal(o.Status)
	}
	// JD (entry) → LDP1 (open) → BR (exit) → SG (entry, never exits).
	if got := strings.Join(o.Tolls, ","); got != "LDP1,JD>BR,SG>?" {
		t.Fatalf("charges %s", got)
	}
	s := scoreTolls([]string{"JD>BR", "LDP1"}, o.Tolls)
	if s.Rate() != 1 || s.Extra() != 1 {
		t.Fatalf("the dangling entry is the only extra: %+v", s)
	}
	if _, err := readTolls(strings.NewReader("A,x,1,TICKET\n")); err == nil {
		t.Fatal("unknown system must be rejected")
	}
}
