// Package roadgraph is a small directed road graph for moving simulated drivers:
// load from GeoJSON road lines (e.g. `osmium export` of the Geofabrik Malaysia extract),
// snap points to nodes, find fastest paths (A*) and wander randomly while cruising.
package roadgraph

import (
	"container/heap"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"

	"github.com/h2a26/go/tools/internal/geo"
)

// Edge is a directed road segment.
type Edge struct {
	To       int32
	LenM     float32
	SpeedMps float32
}

// Graph is an adjacency-list road network.
type Graph struct {
	Nodes []geo.Point
	Adj   [][]Edge
	maxV  float64
	index map[[2]int32][]int32 // ~250 m buckets
	cellD float64              // bucket size in degrees
}

// Default speeds by OSM highway class, km/h, before any time-of-day factor.
var classSpeedKmh = map[string]float64{
	"motorway": 80, "motorway_link": 50, "trunk": 60, "trunk_link": 40, "primary": 45, "primary_link": 35,
	"secondary": 35, "secondary_link": 30, "tertiary": 30, "tertiary_link": 25, "unclassified": 25,
	"residential": 20, "living_street": 10, "service": 12,
}

// New returns an empty graph.
func New() *Graph { return &Graph{index: map[[2]int32][]int32{}, cellD: 250.0 / 111320} }

func (g *Graph) addNode(p geo.Point) int32 {
	id := int32(len(g.Nodes))
	g.Nodes = append(g.Nodes, p)
	g.Adj = append(g.Adj, nil)
	k := g.key(p)
	g.index[k] = append(g.index[k], id)
	return id
}

func (g *Graph) key(p geo.Point) [2]int32 {
	return [2]int32{int32(math.Floor(p.Lat / g.cellD)), int32(math.Floor(p.Lng / g.cellD))}
}

func (g *Graph) addEdge(a, b int32, speedMps float64) {
	l := geo.Distance(g.Nodes[a], g.Nodes[b])
	if l == 0 {
		return
	}
	g.Adj[a] = append(g.Adj[a], Edge{To: b, LenM: float32(l), SpeedMps: float32(speedMps)})
	g.maxV = math.Max(g.maxV, speedMps)
}

// Grid builds an n×n street grid around centre with the given spacing; every fifth
// street is a faster arterial. Used in tests and quick dry runs.
func Grid(centre geo.Point, n int, spacingM float64) *Graph {
	g := New()
	g.addGrid(centre, n, spacingM)
	return g
}

func (g *Graph) addGrid(centre geo.Point, n int, spacingM float64) []int32 {
	origin := geo.Offset(geo.Offset(centre, 180, spacingM*float64(n-1)/2), 270, spacingM*float64(n-1)/2)
	ids := make([][]int32, n)
	for i := range n {
		row := geo.Offset(origin, 0, spacingM*float64(i))
		for j := range n {
			ids[i] = append(ids[i], g.addNode(geo.Offset(row, 90, spacingM*float64(j))))
		}
	}
	speed := func(k int) float64 {
		if k%5 == 0 {
			return 45 / 3.6
		}
		return 25 / 3.6
	}
	var all []int32
	for i := range n {
		all = append(all, ids[i]...)
		for j := range n {
			if j+1 < n {
				g.addEdge(ids[i][j], ids[i][j+1], speed(i))
				g.addEdge(ids[i][j+1], ids[i][j], speed(i))
			}
			if i+1 < n {
				g.addEdge(ids[i][j], ids[i+1][j], speed(j))
				g.addEdge(ids[i+1][j], ids[i][j], speed(j))
			}
		}
	}
	return all
}

// AddSatellite adds an n×n grid around centre (a hub such as KLIA outside a synthetic
// city) and joins it to the nearest existing node with a two-way expressway that has a
// node every kilometre. For dry runs only; a real graph already has the roads.
func (g *Graph) AddSatellite(centre geo.Point, n int, spacingM, linkSpeedMps float64) {
	nearest := func(p geo.Point, ids []int32) int32 {
		best, bestD := ids[0], math.Inf(1)
		for _, id := range ids {
			if d := geo.Distance(p, g.Nodes[id]); d < bestD {
				best, bestD = id, d
			}
		}
		return best
	}
	existing := make([]int32, len(g.Nodes))
	for i := range existing {
		existing[i] = int32(i)
	}
	if len(existing) == 0 {
		g.addGrid(centre, n, spacingM)
		return
	}
	city := nearest(centre, existing)
	hub := nearest(g.Nodes[city], g.addGrid(centre, n, spacingM))
	a, b := g.Nodes[city], g.Nodes[hub]
	steps := max(1, int(geo.Distance(a, b)/1000))
	prev := city
	for k := 1; k <= steps; k++ {
		next := hub
		if k < steps {
			next = g.addNode(geo.Lerp(a, b, float64(k)/float64(steps)))
		}
		g.addEdge(prev, next, linkSpeedMps)
		g.addEdge(next, prev, linkSpeedMps)
		prev = next
	}
}

// LoadGeoJSON reads LineString (and MultiLineString) features with an OSM `highway`
// property; `oneway` and `maxspeed` are honoured. Non-drivable classes are skipped.
func LoadGeoJSON(r io.Reader) (*Graph, error) {
	var fc struct {
		Features []struct {
			Geometry struct {
				Type        string          `json:"type"`
				Coordinates json.RawMessage `json:"coordinates"`
			} `json:"geometry"`
			Properties map[string]any `json:"properties"`
		} `json:"features"`
	}
	if err := json.NewDecoder(r).Decode(&fc); err != nil {
		return nil, err
	}
	g := New()
	byCoord := map[[2]int64]int32{}
	node := func(c []float64) int32 {
		k := [2]int64{int64(math.Round(c[1] * 1e6)), int64(math.Round(c[0] * 1e6))}
		if id, ok := byCoord[k]; ok {
			return id
		}
		id := g.addNode(geo.Point{Lat: c[1], Lng: c[0]})
		byCoord[k] = id
		return id
	}
	for _, f := range fc.Features {
		class, _ := f.Properties["highway"].(string)
		kmh, ok := classSpeedKmh[class]
		if !ok {
			continue
		}
		if ms, ok := f.Properties["maxspeed"].(string); ok {
			if v, err := strconv.ParseFloat(strings.Fields(ms + " x")[0], 64); err == nil && v > 0 {
				kmh = math.Min(kmh, v*0.8) // typical urban flow below the limit
			}
		}
		oneway := f.Properties["oneway"] == "yes" || f.Properties["oneway"] == "1" || class == "motorway"
		var lines [][][]float64
		switch f.Geometry.Type {
		case "LineString":
			var l [][]float64
			if err := json.Unmarshal(f.Geometry.Coordinates, &l); err != nil {
				return nil, err
			}
			lines = [][][]float64{l}
		case "MultiLineString":
			if err := json.Unmarshal(f.Geometry.Coordinates, &lines); err != nil {
				return nil, err
			}
		default:
			continue
		}
		for _, l := range lines {
			for i := 1; i < len(l); i++ {
				if len(l[i-1]) < 2 || len(l[i]) < 2 {
					return nil, errors.New("roadgraph: bad coordinate")
				}
				a, b := node(l[i-1]), node(l[i])
				g.addEdge(a, b, kmh/3.6)
				if !oneway {
					g.addEdge(b, a, kmh/3.6)
				}
			}
		}
	}
	if len(g.Nodes) == 0 {
		return nil, fmt.Errorf("roadgraph: no drivable roads in input")
	}
	return g, nil
}

// Nearest returns the closest node that has outgoing edges, searching up to maxM metres.
func (g *Graph) Nearest(p geo.Point, maxM float64) (int32, bool) {
	k := g.key(p)
	best, bestD := int32(-1), math.Inf(1)
	rings := int(math.Ceil(maxM/250)) + 1
	for r := 0; r <= rings; r++ {
		for di := -r; di <= r; di++ {
			for dj := -r; dj <= r; dj++ {
				if max(abs(di), abs(dj)) != r {
					continue
				}
				for _, id := range g.index[[2]int32{k[0] + int32(di), k[1] + int32(dj)}] {
					if len(g.Adj[id]) == 0 {
						continue
					}
					if d := geo.Distance(p, g.Nodes[id]); d < bestD {
						best, bestD = id, d
					}
				}
			}
		}
		if best >= 0 && bestD <= float64(r)*250 {
			break // nothing in a further ring can be closer
		}
	}
	return best, best >= 0 && bestD <= maxM
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

type item struct {
	n int32
	f float64
}
type pq []item

func (q pq) Len() int                 { return len(q) }
func (q pq) Less(i, j int) bool       { return q[i].f < q[j].f }
func (q pq) Swap(i, j int)            { q[i], q[j] = q[j], q[i] }
func (q *pq) Push(x any)              { *q = append(*q, x.(item)) }
func (q *pq) Pop() (x any)            { old := *q; x = old[len(old)-1]; *q = old[:len(old)-1]; return }
func (q pq) peek() item               { return q[0] }
func (q *pq) push(n int32, f float64) { heap.Push(q, item{n, f}) }

// Router finds fastest paths with reusable scratch space; one per goroutine.
type Router struct {
	g     *Graph
	dist  []float64
	prev  []int32
	stamp []uint32
	gen   uint32
	q     pq
}

// NewRouter returns a router for g.
func (g *Graph) NewRouter() *Router {
	n := len(g.Nodes)
	return &Router{g: g, dist: make([]float64, n), prev: make([]int32, n), stamp: make([]uint32, n)}
}

// Path returns the fastest node path from a to b and its travel time in seconds at
// speedFactor × edge speed. ok is false when b is unreachable.
func (g *Graph) Path(a, b int32, speedFactor float64) (path []int32, seconds float64, ok bool) {
	return g.NewRouter().Path(a, b, speedFactor)
}

// Path is A* by travel time with a straight-line heuristic at the graph's top speed.
func (rt *Router) Path(a, b int32, speedFactor float64) (path []int32, seconds float64, ok bool) {
	g := rt.g
	if a == b {
		return []int32{a}, 0, true
	}
	if speedFactor <= 0 {
		speedFactor = 1
	}
	rt.gen++
	if rt.gen == 0 { // wrapped: clear stamps
		clear(rt.stamp)
		rt.gen = 1
	}
	vmax := g.maxV * speedFactor
	h := func(n int32) float64 { return geo.Distance(g.Nodes[n], g.Nodes[b]) / vmax }
	set := func(n int32, d float64, p int32) { rt.dist[n], rt.prev[n], rt.stamp[n] = d, p, rt.gen }
	seen := func(n int32) bool { return rt.stamp[n] == rt.gen }
	rt.q = rt.q[:0]
	set(a, 0, -1)
	rt.q.push(a, h(a))
	for rt.q.Len() > 0 {
		cur := heap.Pop(&rt.q).(item)
		d := rt.dist[cur.n]
		if cur.f-h(cur.n) > d+1e-9 {
			continue // stale queue entry
		}
		if cur.n == b {
			for n := b; n != -1; n = rt.prev[n] {
				path = append(path, n)
			}
			for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
				path[i], path[j] = path[j], path[i]
			}
			return path, d, true
		}
		for _, e := range g.Adj[cur.n] {
			nd := d + float64(e.LenM)/(float64(e.SpeedMps)*speedFactor)
			if !seen(e.To) || nd < rt.dist[e.To] {
				set(e.To, nd, cur.n)
				rt.q.push(e.To, nd+h(e.To))
			}
		}
	}
	return nil, 0, false
}

// Wander picks the next node for a cruising driver: a random outgoing edge, avoiding
// an immediate U-turn when there is any other choice.
func (g *Graph) Wander(at, from int32, r *rand.Rand) (Edge, bool) {
	out := g.Adj[at]
	if len(out) == 0 {
		return Edge{}, false
	}
	if len(out) == 1 {
		return out[0], true
	}
	// Choose uniformly among edges that do not go straight back.
	n := 0
	for _, e := range out {
		if e.To != from {
			n++
		}
	}
	if n == 0 {
		return out[r.IntN(len(out))], true
	}
	k := r.IntN(n)
	for _, e := range out {
		if e.To != from {
			if k == 0 {
				return e, true
			}
			k--
		}
	}
	return out[0], true
}

// EdgeBetween returns the edge a→b.
func (g *Graph) EdgeBetween(a, b int32) (Edge, bool) {
	for _, e := range g.Adj[a] {
		if e.To == b {
			return e, true
		}
	}
	return Edge{}, false
}
