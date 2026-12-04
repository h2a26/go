package v2eval

import (
	"bytes"
	"encoding/json"
	"math"
	"math/rand/v2"
	"testing"

	"github.com/h2a26/go/tools/fleetsim/engine"
	"github.com/h2a26/go/tools/internal/geo"
)

func bruteForce(cost [][]float64) float64 {
	n, m := len(cost), len(cost[0])
	best := math.Inf(1)
	used := make([]bool, m)
	var rec func(i int, sum float64)
	rec = func(i int, sum float64) {
		if i == n {
			best = math.Min(best, sum)
			return
		}
		for j := range m {
			if !used[j] {
				used[j] = true
				rec(i+1, sum+cost[i][j])
				used[j] = false
			}
		}
	}
	rec(0, 0)
	return best
}

func TestAssignMatchesBruteForce(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for trial := range 200 {
		n := 1 + r.IntN(5)
		m := n + r.IntN(3)
		cost := make([][]float64, n)
		for i := range cost {
			for range m {
				cost[i] = append(cost[i], math.Round(r.Float64()*100))
			}
		}
		got := assign(cost)
		seen := map[int]bool{}
		var sum float64
		for i, j := range got {
			if seen[j] {
				t.Fatalf("trial %d: column %d used twice", trial, j)
			}
			seen[j] = true
			sum += cost[i][j]
		}
		if want := bruteForce(cost); math.Abs(sum-want) > 1e-9 {
			t.Fatalf("trial %d: got %v want %v", trial, sum, want)
		}
	}
}

// Two requests and two drivers in a line: sequential nearest-first gives the first
// request the driver the second one needed; batching fixes that.
func TestBatchBeatsGreedy(t *testing.T) {
	o := geo.Point{Lat: 3.14, Lng: 101.69}
	p := func(m float64) geo.Point { return geo.Offset(o, 90, m) }
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	d0, d1 := p(1000), p(-1500)
	_ = enc.Encode(engine.RecEvent{Type: "avail", T: 1000, SF: 1, Drivers: [][3]float64{{0, d0.Lat, d0.Lng}, {1, d1.Lat, d1.Lng}}})
	q0, q1 := p(0), p(1200)
	_ = enc.Encode(engine.RecEvent{Type: "req", T: 1000, Req: 1, Lat: q0.Lat, Lng: q0.Lng})
	_ = enc.Encode(engine.RecEvent{Type: "req", T: 1500, Req: 2, Lat: q1.Lat, Lng: q1.Lng})
	opt := DefaultOptions()
	speed := opt.RankSpeedMps
	est := func(m float64) float64 { return m * opt.RoadFactor / speed }
	// Greedy v1: request 1 took d0 (1000 m), request 2 got d1 (2700 m).
	_ = enc.Encode(engine.RecEvent{Type: "assign", T: 1000, Req: 1, Driver: 0, EstS: est(1000)})
	_ = enc.Encode(engine.RecEvent{Type: "assign", T: 1500, Req: 2, Driver: 1, EstS: est(2700)})
	res, err := Evaluate(&buf, opt)
	if err != nil {
		t.Fatal(err)
	}
	// Batched: request 1 → d1 (1500 m), request 2 → d0 (200 m): 1700 m in total instead of 3700 m.
	if res.Requests != 2 || res.BatchUnmatched != 0 || res.GreedyUnmatched != 0 || res.Windows != 1 {
		t.Fatalf("%+v", res)
	}
	if res.BatchP90S > est(1500)+1 || res.GreedyP90S < est(2700)-1 || res.P90GainPc < 40 {
		t.Fatalf("%+v", res)
	}
}
