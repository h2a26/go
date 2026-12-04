package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/h2a26/go/tools/fleetsim/demand"
	"github.com/h2a26/go/tools/fleetsim/roadgraph"
	"github.com/h2a26/go/tools/internal/geo"
	"github.com/h2a26/go/tools/internal/poi"
)

var kl = geo.Point{Lat: 3.1390, Lng: 101.6869}

type countSink struct{ n, onTrip int }

func (c *countSink) Ping(p Ping) error {
	c.n++
	if p.State == OnTrip {
		c.onTrip++
	}
	return nil
}
func (c *countSink) Close() error { return nil }

func smallWorld(t *testing.T, sc *Scenario) (*Engine, *countSink) {
	t.Helper()
	g := roadgraph.Grid(kl, 41, 250) // 10 km × 10 km
	pois := []poi.POI{{Name: "a", P: geo.Offset(kl, 45, 2000), Weight: 2}, {Name: "b", P: geo.Offset(kl, 225, 3000), Weight: 1}}
	dm := demand.FromPOIs(pois, kl, 4500, rand.New(rand.NewPCG(42, 1)))
	e, err := New(g, sc, DefaultParams(), dm, time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), 42)
	if err != nil {
		t.Fatal(err)
	}
	s := &countSink{}
	e.Sink = s
	return e, s
}

func TestLaunchEveningPeak(t *testing.T) {
	// Launch stage scaled down 10× in supply and demand, so it runs fast.
	sc := &Scenario{Name: "launch-peak", Stage: "launch", StartHour: 18, Minutes: 30, DemandScale: 0.1, SupplyScale: 0.1}
	e, sink := smallWorld(t, sc)
	var rec bytes.Buffer
	e.Rec = NewRecorder(&rec, 5*time.Second)
	if err := e.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if err := e.Rec.Flush(); err != nil {
		t.Fatal(err)
	}
	r := e.M.Result
	// 50k trips/day × 9% in the busiest hour × 0.1 = 450/h → ~225 in 30 min.
	if r.Counters["requests"] < 170 || r.Counters["requests"] > 290 {
		t.Fatalf("requests %d", r.Counters["requests"])
	}
	if r.Counters["double_assignments"] != 0 {
		t.Fatal("double assignment")
	}
	if r.Fulfilment < 0.7 || r.OffersPerMatch < 1 || r.OffersPerMatch > 3 || r.Counters["completed"] == 0 {
		t.Fatalf("%+v", r)
	}
	if sink.n == 0 || sink.onTrip == 0 {
		t.Fatalf("pings %d on trip %d", sink.n, sink.onTrip)
	}
	if r.Latency["pickup_wait"].Count == 0 || r.Latency["pickup_wait"].P50Ms > float64(20*time.Minute/time.Millisecond) {
		t.Fatalf("pickup wait %+v", r.Latency["pickup_wait"])
	}
	types := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(rec.String()), "\n") {
		var ev RecEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatal(err)
		}
		types[ev.Type]++
	}
	if types["req"] != int(r.Counters["requests"]) || types["assign"] == 0 || types["avail"] < 300 {
		t.Fatalf("recording %v", types)
	}
}

func TestBurstAndSupplyDrop(t *testing.T) {
	sc := &Scenario{Name: "concert", Stage: "launch", StartHour: 22, Minutes: 20, DemandScale: 0.1, SupplyScale: 0.1,
		Events: []Event{
			{Kind: "burst", FromMin: 0, ToMin: 10, Centre: geo.Offset(kl, 135, 3000), RadiusM: 300, Count: 300},
			{Kind: "supply_drop", FromMin: 5, ToMin: 20, Share: 0.5},
		}}
	e, _ := smallWorld(t, sc)
	if err := e.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	r := e.M.Result
	if r.Counters["requests"] < 300 || r.Counters["no_candidate_searches"] == 0 {
		t.Fatalf("%+v", r.Counters)
	}
	// With the burst far beyond local supply, fulfilment must fall well below normal.
	if r.Fulfilment > 0.8 {
		t.Fatalf("fulfilment %.2f during a burst", r.Fulfilment)
	}
}

func TestScenarioValidation(t *testing.T) {
	for _, sc := range []Scenario{
		{Stage: "y9", Minutes: 1},
		{Stage: "y3", Minutes: 0},
		{Stage: "y3", Minutes: 1, Events: []Event{{Kind: "meteor"}}},
		{Stage: "y3", Minutes: 1, Events: []Event{{Kind: "demand", FromMin: 5, ToMin: 1}}},
	} {
		if sc.validate() == nil {
			t.Errorf("%+v should be invalid", sc)
		}
	}
}
