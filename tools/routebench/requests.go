package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"time"

	"github.com/h2a26/go/tools/internal/geo"
	"github.com/h2a26/go/tools/internal/poi"
	"github.com/h2a26/go/tools/internal/trace"
	"github.com/h2a26/go/tools/internal/valhalla"
)

// Request is one line of a request set (NDJSON).
type Request struct {
	Kind      string        `json:"kind"` // matrix, route, trace
	Costing   string        `json:"costing"`
	Sources   []geo.Point   `json:"sources,omitempty"`
	Targets   []geo.Point   `json:"targets,omitempty"`
	Locations []geo.Point   `json:"locations,omitempty"`
	DepartAt  time.Time     `json:"depart_at,omitzero"`
	Shape     []trace.Point `json:"shape,omitempty"`
}

// departTime picks a weekday time in a peak (07–10, 17–20) or off-peak band, MYT.
func departTime(r *rand.Rand, base time.Time) time.Time {
	myt := time.FixedZone("MYT", 8*3600)
	day := time.Date(base.Year(), base.Month(), base.Day(), 0, 0, 0, 0, myt)
	for day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
		day = day.AddDate(0, 0, 1)
	}
	bands := [][2]int{{7, 10}, {17, 20}, {10, 17}, {20, 23}}
	b := bands[r.IntN(len(bands))]
	return day.Add(time.Duration(b[0])*time.Hour + time.Duration(r.Float64()*float64(b[1]-b[0])*float64(time.Hour))).Truncate(time.Minute)
}

type genOpts struct {
	matrix, route, traces int
	candidates            int
	radiusM               float64
	costing               string
	traceMinutes          float64
	target                string // Valhalla used to get real road shapes for traces
	seed                  uint64
}

func generate(ctx context.Context, pois []poi.POI, o genOpts, w io.Writer) error {
	r := rand.New(rand.NewPCG(o.seed, o.seed^0x9e3779b97f4a7c15))
	pk := poi.NewPicker(pois, r)
	enc := json.NewEncoder(w)
	base := time.Now()
	for range o.matrix {
		origin := poi.InDisc(pk.Pick().P, 300, r)
		req := Request{Kind: "matrix", Costing: o.costing, Sources: []geo.Point{origin}}
		for range o.candidates {
			req.Targets = append(req.Targets, poi.InDisc(origin, o.radiusM, r))
		}
		if err := enc.Encode(req); err != nil {
			return err
		}
	}
	pair := func() (geo.Point, geo.Point) {
		a := pk.Pick()
		b := pk.Pick()
		for b.Name == a.Name {
			b = pk.Pick()
		}
		return poi.InDisc(a.P, 300, r), poi.InDisc(b.P, 300, r)
	}
	for range o.route {
		a, b := pair()
		if err := enc.Encode(Request{Kind: "route", Costing: o.costing, Locations: []geo.Point{a, b}, DepartAt: departTime(r, base)}); err != nil {
			return err
		}
	}
	if o.traces > 0 {
		if o.target == "" {
			return fmt.Errorf("-traces needs -target: trace shapes come from real routes")
		}
		c := valhalla.NewClient(o.target, 4)
		total := time.Duration(o.traceMinutes * float64(time.Minute))
		made := 0
		for attempts := 0; made < o.traces && attempts < o.traces*5; attempts++ {
			a, b := pair()
			rt, err := c.Route(ctx, []geo.Point{a, b}, o.costing, time.Time{})
			if err != nil || len(rt.Shape) < 2 || rt.TimeS < total.Seconds()/2 {
				continue // too short or unroutable; try another pair
			}
			// Keep the first `total` of the route at its own average speed.
			shape := rt.Shape
			if rt.TimeS > total.Seconds() {
				shape = cut(shape, geo.PathLength(shape)*total.Seconds()/rt.TimeS)
			}
			pts := trace.Synthesize(shape, base, total, 2*time.Second, 5, r)
			if err := enc.Encode(Request{Kind: "trace", Costing: o.costing, Shape: pts}); err != nil {
				return err
			}
			made++
		}
		if made < o.traces {
			return fmt.Errorf("only %d of %d traces could be built; use POIs further apart or shorter -trace-minutes", made, o.traces)
		}
	}
	return nil
}

// cut returns the first lengthM metres of shape.
func cut(shape []geo.Point, lengthM float64) []geo.Point {
	out := []geo.Point{shape[0]}
	var cum float64
	for i := 1; i < len(shape); i++ {
		seg := geo.Distance(shape[i-1], shape[i])
		if cum+seg >= lengthM {
			return append(out, geo.Lerp(shape[i-1], shape[i], (lengthM-cum)/seg))
		}
		out = append(out, shape[i])
		cum += seg
	}
	return out
}

func readRequests(path string) (map[string][]Request, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string][]Request{}
	dec := json.NewDecoder(bufio.NewReaderSize(f, 1<<20))
	for {
		var r Request
		if err := dec.Decode(&r); err == io.EOF {
			break
		} else if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if r.Costing == "" {
			r.Costing = "auto"
		}
		out[r.Kind] = append(out[r.Kind], r)
	}
	return out, nil
}
