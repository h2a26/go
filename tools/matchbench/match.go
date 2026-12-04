package main

import (
	"context"
	"math"
	"sort"
	"time"

	"github.com/h2a26/go/tools/internal/geo"
	"github.com/h2a26/go/tools/internal/trace"
	"github.com/h2a26/go/tools/internal/valhalla"
)

// Params are the MatchTrace knobs from maps TSD §5.4. The confidence formula's weights
// are what this spike calibrates, so they are flags rather than constants.
type Params struct {
	Costing       string
	MaxAccuracyM  float64       // step 1: drop worse fixes (50)
	MaxSpeedKmh   float64       // step 1: drop impossible jumps (200)
	SparseEvery   time.Duration // step 1: fewer than 1 point per this on average → sparse (30 s)
	SparseGapM    float64       // step 1: a gap longer than this → sparse (2000)
	Window        time.Duration // step 2: chunk length (20 min)
	Overlap       time.Duration // step 2: chunk overlap (30 s)
	NearM         float64       // step 4: "within 30 m of the matched path"
	GapFreeM      float64       // step 4: gaps up to this cost nothing (500)
	SearchRadiusM float64       // passed to Valhalla
}

// DefaultParams returns the TSD values.
func DefaultParams() Params {
	return Params{Costing: "auto", MaxAccuracyM: 50, MaxSpeedKmh: 200, SparseEvery: 30 * time.Second, SparseGapM: 2000,
		Window: 20 * time.Minute, Overlap: 30 * time.Second, NearM: 30, GapFreeM: 500, SearchRadiusM: 50}
}

// Outcome is the result of matching one trace.
type Outcome struct {
	Status     string // ok, TRACE_TOO_SPARSE, MATCH_FAILED
	MatchedKm  float64
	RawKm      float64
	Confidence float64
	Closeness  float64
	NearShare  float64
	GapPenalty float64
	MaxGapM    float64
	Points     int
	Chunks     int
	Tolls      []string // toll charges detected, in order: plaza IDs, or ENTRY>EXIT on closed systems
}

// clean applies step 1: accuracy filter, time order and dedupe, impossible jumps.
func clean(pts []trace.Point, p Params) []trace.Point {
	in := make([]trace.Point, 0, len(pts))
	for _, x := range pts {
		if x.AccuracyM <= p.MaxAccuracyM {
			in = append(in, x)
		}
	}
	sort.SliceStable(in, func(i, j int) bool { return in[i].T.Before(in[j].T) })
	out := make([]trace.Point, 0, len(in))
	maxMps := p.MaxSpeedKmh / 3.6
	for _, x := range in {
		if n := len(out); n > 0 {
			last := out[n-1]
			dt := x.T.Sub(last.T).Seconds()
			if dt <= 0 {
				continue // duplicate timestamp
			}
			if geo.Distance(last.Point, x.Point)/dt > maxMps {
				continue // impossible jump: keep the last good fix as the anchor
			}
		}
		out = append(out, x)
	}
	return out
}

func maxGap(pts []trace.Point) float64 {
	var g float64
	for i := 1; i < len(pts); i++ {
		g = math.Max(g, geo.Distance(pts[i-1].Point, pts[i].Point))
	}
	return g
}

// chunks splits a cleaned trace into windows that overlap by p.Overlap. bounds[i] is the
// index in chunk i of the first point not shared with chunk i-1.
func chunks(pts []trace.Point, p Params) (out [][]trace.Point, bounds []int) {
	start := 0
	for start < len(pts) {
		end := start
		for end+1 < len(pts) && pts[end+1].T.Sub(pts[start].T) <= p.Window {
			end++
		}
		out = append(out, pts[start:end+1])
		if end == len(pts)-1 {
			break
		}
		// Next chunk starts Overlap before this one's end.
		next := end
		for next > start+1 && pts[end].T.Sub(pts[next-1].T) <= p.Overlap {
			next--
		}
		bounds = append(bounds, end+1-next) // points of the next chunk that this chunk already covered
		start = next
	}
	return out, append([]int{0}, bounds...)
}

// match runs steps 1–4 of MatchTrace against a Valhalla matching pool.
func match(ctx context.Context, c *valhalla.Client, raw []trace.Point, p Params, tolls *Tolls) Outcome {
	pts := clean(raw, p)
	o := Outcome{Points: len(pts), RawKm: trace.RawLength(pts) / 1000, MaxGapM: maxGap(pts)}
	if len(pts) < 2 {
		o.Status = "TRACE_TOO_SPARSE"
		return o
	}
	dur := pts[len(pts)-1].T.Sub(pts[0].T)
	if float64(len(pts)) < dur.Seconds()/p.SparseEvery.Seconds() || o.MaxGapM > p.SparseGapM {
		o.Status = "TRACE_TOO_SPARSE"
		return o
	}
	cs, bounds := chunks(pts, p)
	o.Chunks = len(cs)
	var matchedM float64
	var near, counted int
	for i, ch := range cs {
		tps := make([]valhalla.TracePoint, len(ch))
		var accs []float64
		for j, x := range ch {
			tps[j] = valhalla.TracePoint{Point: x.Point, Time: x.T}
			accs = append(accs, x.AccuracyM)
		}
		sort.Float64s(accs)
		res, err := c.TraceAttributes(ctx, tps, p.Costing, valhalla.TraceOptions{
			GPSAccuracyM: math.Max(5, accs[len(accs)/2]), SearchRadiusM: p.SearchRadiusM,
		})
		if err != nil {
			o.Status = "MATCH_FAILED"
			return o
		}
		length := geo.PathLength(res.Shape)
		skip := bounds[i]
		var along float64
		if skip > 0 && skip < len(ch) {
			// Count only the part of this chunk after the points the previous chunk covered.
			along, _ = geo.Project(ch[skip-1].Point, res.Shape)
			length -= along
		}
		matchedM += math.Max(0, length)
		if tolls != nil {
			// Edges ending inside the overlap were already counted by the previous chunk.
			var cum float64
			var fresh []valhalla.Edge
			for _, e := range res.Edges {
				cum += e.LengthKm * 1000
				if cum > along+1 {
					fresh = append(fresh, e)
				}
			}
			o.Tolls = tolls.crossings(o.Tolls, fresh)
		}
		for j, m := range res.Matched {
			if j < skip {
				continue
			}
			counted++
			if m.Type != "unmatched" && m.DistFromTrace <= p.NearM {
				near++
			}
		}
	}
	if tolls != nil {
		o.Tolls = tolls.charges(o.Tolls)
	}
	o.Status = "ok"
	o.MatchedKm = matchedM / 1000
	if o.RawKm > 0 && o.MatchedKm > 0 {
		o.Closeness = math.Min(o.MatchedKm, o.RawKm) / math.Max(o.MatchedKm, o.RawKm)
	}
	if counted > 0 {
		o.NearShare = float64(near) / float64(counted)
	}
	o.GapPenalty = 1
	if o.MaxGapM > p.GapFreeM {
		o.GapPenalty = math.Max(0, 1-(o.MaxGapM-p.GapFreeM)/(p.SparseGapM-p.GapFreeM))
	}
	o.Confidence = o.Closeness * o.NearShare * o.GapPenalty
	return o
}
