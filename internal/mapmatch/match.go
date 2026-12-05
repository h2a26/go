// Package mapmatch is MatchTrace (maps TSD §5.4): clean a GPS trace, match it on
// Valhalla in overlapping windows, and derive the billing distance, a confidence and the
// toll charges. The maps service bills with it; tools/matchbench calibrates it (S-02).
package mapmatch

import (
	"context"
	"math"
	"sort"
	"time"

	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/internal/valhalla"
)

// Point is one GPS fix with its reported accuracy.
type Point struct {
	geo.Point
	T         time.Time `json:"t"`
	AccuracyM float64   `json:"acc"`
}

// RawLength is the GPS path length of a trace in metres.
func RawLength(pts []Point) float64 {
	var s float64
	for i := 1; i < len(pts); i++ {
		s += geo.Distance(pts[i-1].Point, pts[i].Point)
	}
	return s
}

// Params are the MatchTrace knobs from maps TSD §5.4. Spike S-02 calibrates the
// confidence weights with tools/matchbench, which runs this same code.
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
	Err        error  // why MATCH_FAILED
	MatchedKm  float64
	RawKm      float64
	Confidence float64
	Closeness  float64
	NearShare  float64
	GapPenalty float64
	MaxGapM    float64
	Points     int
	Chunks     int
	DurationS  float64   // from the first to the last kept point
	Charges    []Charge  // toll charges detected, in order (§5.4 step 3)
	Segments   []Segment // matched edges in order, for TraceMatched (§5.4 step 5)
}

// Segment is one matched edge and when the trace reached it.
type Segment struct {
	WayID   int64
	LengthM float64
	At      time.Time
}

// clean applies step 1: accuracy filter, time order and dedupe, impossible jumps.
func clean(pts []Point, p Params) []Point {
	in := make([]Point, 0, len(pts))
	for _, x := range pts {
		if x.AccuracyM <= p.MaxAccuracyM {
			in = append(in, x)
		}
	}
	sort.SliceStable(in, func(i, j int) bool { return in[i].T.Before(in[j].T) })
	out := make([]Point, 0, len(in))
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

func maxGap(pts []Point) float64 {
	var g float64
	for i := 1; i < len(pts); i++ {
		g = math.Max(g, geo.Distance(pts[i-1].Point, pts[i].Point))
	}
	return g
}

// chunks splits a cleaned trace into windows that overlap by p.Overlap. bounds[i] is the
// index in chunk i of the first point not shared with chunk i-1.
func chunks(pts []Point, p Params) (out [][]Point, bounds []int) {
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

// Matcher is Valhalla's /trace_attributes on the matching pool.
type Matcher interface {
	TraceAttributes(ctx context.Context, pts []valhalla.TracePoint, costing string, o valhalla.TraceOptions) (*valhalla.TraceResult, error)
}

// Match runs steps 1–4 of MatchTrace against a Valhalla matching pool. tolls may be nil.
func Match(ctx context.Context, c Matcher, raw []Point, p Params, tolls *Tolls) Outcome {
	pts := clean(raw, p)
	o := Outcome{Points: len(pts), RawKm: RawLength(pts) / 1000, MaxGapM: maxGap(pts)}
	if len(pts) < 2 {
		o.Status = "TRACE_TOO_SPARSE"
		return o
	}
	dur := pts[len(pts)-1].T.Sub(pts[0].T)
	o.DurationS = dur.Seconds()
	if float64(len(pts)) < dur.Seconds()/p.SparseEvery.Seconds() || o.MaxGapM > p.SparseGapM {
		o.Status = "TRACE_TOO_SPARSE"
		return o
	}
	cs, bounds := chunks(pts, p)
	o.Chunks = len(cs)
	var matchedM float64
	var near, counted int
	var crossed []crossing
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
			o.Status, o.Err = "MATCH_FAILED", err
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
		// Edges ending inside the overlap were already counted by the previous chunk.
		var cum float64
		var fresh []valhalla.Edge
		var at []time.Time
		for k, e := range res.Edges {
			cum += e.LengthKm * 1000
			if cum > along+1 {
				fresh = append(fresh, e)
				at = append(at, edgeTime(ch, res.Matched, k))
				o.Segments = append(o.Segments, Segment{WayID: e.WayID, LengthM: e.LengthKm * 1000, At: at[len(at)-1]})
			}
		}
		if tolls != nil {
			crossed = tolls.crossings(crossed, fresh, at)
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
		o.Charges = tolls.charges(crossed)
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

// edgeTime is when the trace reached matched edge k: the time of the first point matched
// to it or a later edge, else the chunk's last point.
func edgeTime(ch []Point, matched []valhalla.MatchedPoint, k int) time.Time {
	for j, m := range matched {
		if j < len(ch) && m.Type != "unmatched" && m.EdgeIndex >= k {
			return ch[j].T
		}
	}
	return ch[len(ch)-1].T
}
