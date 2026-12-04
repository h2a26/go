package main

import (
	"bytes"
	"context"
	"math/rand/v2"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/h2a26/go/tools/internal/poi"
	"github.com/h2a26/go/tools/internal/rate"
	"github.com/h2a26/go/tools/internal/valhallafake"
)

func TestGenerateAndRun(t *testing.T) {
	pois, err := poi.Read("testdata/kl_pois.csv")
	if err != nil || len(pois) < 20 {
		t.Fatal(err, len(pois))
	}
	srv := httptest.NewServer(&valhallafake.Server{
		Latency:   func(string) time.Duration { return 2 * time.Millisecond },
		FailEvery: 50,
	})
	defer srv.Close()

	var buf bytes.Buffer
	o := genOpts{matrix: 20, route: 20, traces: 3, candidates: 50, radiusM: 3000, costing: "auto", traceMinutes: 2, target: srv.URL, seed: 7}
	if err := generate(context.Background(), pois, o, &buf); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "reqs.ndjson")
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	reqs, err := readRequests(path)
	if err != nil || len(reqs["matrix"]) != 20 || len(reqs["route"]) != 20 || len(reqs["trace"]) != 3 {
		t.Fatal(err, len(reqs["matrix"]), len(reqs["route"]), len(reqs["trace"]))
	}
	if n := len(reqs["matrix"][0].Targets); n != 50 {
		t.Fatalf("candidates %d", n)
	}
	if n := len(reqs["trace"][0].Shape); n != 61 {
		t.Fatalf("2-min trace at 2 s should have 61 points, got %d", n)
	}

	loads := []Load{
		{Kind: "matrix", Target: srv.URL, Stages: []rate.Stage{{PerSecond: 100, Duration: 500 * time.Millisecond}, {PerSecond: 200, Duration: 500 * time.Millisecond}}},
		{Kind: "trace", Target: srv.URL, Stages: []rate.Stage{{PerSecond: 20, Duration: 500 * time.Millisecond}}},
	}
	res, err := runLoads(context.Background(), loads, reqs, time.Second, 100, 16, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 3 || res[0].Kind != "matrix" || res[1].Stage != 1 || res[2].Kind != "trace" {
		t.Fatalf("%+v", res)
	}
	m := res[1]
	if m.AchievedPerS < 190 || m.Latency.P50Ms < 2 || m.Errors["http_5xx"] == 0 {
		t.Fatalf("stage 1: %+v", m)
	}
}

func TestDepartTimeIsWeekdayMYT(t *testing.T) {
	sat := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	r := newRand()
	for range 50 {
		d := departTime(r, sat)
		if d.Weekday() == time.Saturday || d.Weekday() == time.Sunday || d.Hour() < 7 || d.Hour() >= 23 {
			t.Fatal(d)
		}
	}
}

func newRand() *rand.Rand { return rand.New(rand.NewPCG(3, 4)) }
