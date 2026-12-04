// Package v2eval replays a fleetsim recording through two matchers on identical inputs
// (spike S-04 E5). Each request v1 assigned is placed in the window in which v1 assigned
// it; each window is matched twice against the same driver snapshot:
//
//   - greedy: requests in arrival order, each takes its nearest remaining driver (v1's
//     sequential logic with every offer accepted);
//   - batched: minimum total pickup time over the whole window (v2).
//
// The gain is batched against greedy, so acceptance, snapshot staleness and supply
// affect both sides equally. v1's actual outcome (with declines) is reported for context.
// It ignores the knock-on effect of different assignments on later supply, so it answers
// "is there enough to gain to justify building v2", not "what will v2 deliver".
package v2eval

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"

	"github.com/h2a26/go/tools/fleetsim/engine"
	"github.com/h2a26/go/tools/internal/geo"
)

// Options tune the evaluator.
type Options struct {
	WindowMs     int64   // batching window (2–5 s)
	Candidates   int     // per request, nearest first
	MaxRadiusM   float64 // beyond this a pair is infeasible
	RoadFactor   float64
	RankSpeedMps float64
	BurstOnly    bool // only requests from burst events (dense areas)
}

// DefaultOptions mirror the engine's ranking.
func DefaultOptions() Options {
	p := engine.DefaultParams()
	return Options{WindowMs: 3000, Candidates: p.Candidates, MaxRadiusM: p.MaxRadiusM, RoadFactor: p.RoadFactor, RankSpeedMps: p.RankSpeedMps}
}

// Result compares v1 and v2 on the same requests.
type Result struct {
	Requests        int     `json:"requests_compared"`
	Windows         int     `json:"windows"`
	GreedyUnmatched int     `json:"greedy_unmatched"`
	BatchUnmatched  int     `json:"batch_unmatched"`
	GreedyMedianS   float64 `json:"greedy_median_pickup_s"`
	GreedyP90S      float64 `json:"greedy_p90_pickup_s"`
	BatchMedianS    float64 `json:"batch_median_pickup_s"`
	BatchP90S       float64 `json:"batch_p90_pickup_s"`
	MedianGainPc    float64 `json:"median_improvement_pct"` // batch vs greedy
	P90GainPc       float64 `json:"p90_improvement_pct"`
	V1ActualMedianS float64 `json:"v1_actual_median_pickup_s"` // with declines, for context
	V1ActualP90S    float64 `json:"v1_actual_p90_pickup_s"`
}

type req struct {
	id      int32
	created int64
	t       int64 // when v1 assigned it
	p       geo.Point
	burst   bool
}

type snap struct {
	t       int64
	sf      float64
	drivers [][3]float64
}

// Evaluate reads a recording and compares v1 with batched matching.
func Evaluate(r io.Reader, o Options) (Result, error) {
	var reqs []req
	v1 := map[int32]float64{}
	v1At := map[int32]int64{}
	var snaps []snap
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var ev engine.RecEvent
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			return Result{}, err
		}
		switch ev.Type {
		case "req":
			reqs = append(reqs, req{id: ev.Req, created: ev.T, p: geo.Point{Lat: ev.Lat, Lng: ev.Lng}, burst: ev.Burst})
		case "assign":
			// A request can be assigned again after a driver cancels; the last one counts.
			v1[ev.Req], v1At[ev.Req] = ev.EstS, ev.T
		case "avail":
			snaps = append(snaps, snap{ev.T, ev.SF, ev.Drivers})
		}
	}
	if err := sc.Err(); err != nil {
		return Result{}, err
	}
	if len(snaps) == 0 {
		return Result{}, fmt.Errorf("v2eval: recording has no driver snapshots")
	}
	kept := reqs[:0]
	for _, q := range reqs {
		if at, ok := v1At[q.id]; ok && (!o.BurstOnly || q.burst) {
			q.t = at
			kept = append(kept, q)
		}
	}
	reqs = kept
	sort.Slice(reqs, func(i, j int) bool { return reqs[i].t < reqs[j].t })
	var res Result
	var v1s, greedy, batched []float64
	for i := 0; i < len(reqs); {
		w0 := reqs[i].t - reqs[i].t%o.WindowMs
		var batch []req
		for ; i < len(reqs) && reqs[i].t < w0+o.WindowMs; i++ {
			batch = append(batch, reqs[i])
		}
		sort.SliceStable(batch, func(a, b int) bool { return batch[a].created < batch[b].created })
		res.Windows++
		// The latest snapshot before the window ends (the batch is matched then).
		k := sort.Search(len(snaps), func(k int) bool { return snaps[k].t > w0+o.WindowMs }) - 1
		if k < 0 {
			k = 0
		}
		s := snaps[k]
		speed := o.RankSpeedMps * math.Max(0.1, s.sf)
		// Collect each request's nearest candidates; the union forms the columns.
		col := map[int]int{}
		var cols [][3]float64
		type pair struct {
			c int
			s float64
		}
		rows := make([][]pair, len(batch))
		for bi, q := range batch {
			var near []pair
			for di, d := range s.drivers {
				dist := geo.Distance(q.p, geo.Point{Lat: d[1], Lng: d[2]})
				if dist <= o.MaxRadiusM {
					near = append(near, pair{di, dist * o.RoadFactor / speed})
				}
			}
			sort.Slice(near, func(a, b int) bool { return near[a].s < near[b].s })
			if len(near) > o.Candidates {
				near = near[:o.Candidates]
			}
			for _, nb := range near {
				if _, ok := col[nb.c]; !ok {
					col[nb.c] = len(cols)
					cols = append(cols, s.drivers[nb.c])
				}
			}
			rows[bi] = near
		}
		// Infeasible pairs cost more than any real pickup, so they are chosen only when
		// a request has no feasible driver left; such requests count as unmatched.
		const infeasible = 1e7
		m := max(len(cols), len(batch))
		cost := make([][]float64, len(batch))
		for bi := range batch {
			cost[bi] = make([]float64, m)
			for j := range cost[bi] {
				cost[bi][j] = infeasible
			}
			for _, nb := range rows[bi] {
				cost[bi][col[nb.c]] = nb.s
			}
		}
		for bi, j := range assign(cost) {
			res.Requests++
			v1s = append(v1s, v1[batch[bi].id])
			if cost[bi][j] >= infeasible {
				res.BatchUnmatched++
				continue
			}
			batched = append(batched, cost[bi][j])
		}
		// Greedy on the same inputs: arrival order, nearest remaining driver.
		taken := map[int]bool{}
		for bi := range batch {
			best, bestS := -1, math.Inf(1)
			for _, nb := range rows[bi] {
				if c := col[nb.c]; !taken[c] && nb.s < bestS {
					best, bestS = c, nb.s
				}
			}
			if best < 0 {
				res.GreedyUnmatched++
				continue
			}
			taken[best] = true
			greedy = append(greedy, bestS)
		}
	}
	res.V1ActualMedianS, res.V1ActualP90S = quantiles(v1s)
	res.GreedyMedianS, res.GreedyP90S = quantiles(greedy)
	res.BatchMedianS, res.BatchP90S = quantiles(batched)
	if res.GreedyMedianS > 0 {
		res.MedianGainPc = math.Round(1000*(res.GreedyMedianS-res.BatchMedianS)/res.GreedyMedianS) / 10
	}
	if res.GreedyP90S > 0 {
		res.P90GainPc = math.Round(1000*(res.GreedyP90S-res.BatchP90S)/res.GreedyP90S) / 10
	}
	return res, nil
}

func quantiles(xs []float64) (p50, p90 float64) {
	if len(xs) == 0 {
		return 0, 0
	}
	sort.Float64s(xs)
	at := func(q float64) float64 { return math.Round(xs[min(len(xs)-1, int(q*float64(len(xs))))]) }
	return at(0.5), at(0.9)
}
