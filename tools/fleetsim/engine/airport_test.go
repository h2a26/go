package engine

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/h2a26/go/tools/internal/geo"
)

func TestAirportQueueOrder(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 21, 0, 0, 0, time.UTC)
	q := newAirportQueue(5 * time.Minute)
	for _, id := range []int32{1, 2, 3} {
		q.join(id, t0, false)
	}
	q.join(9, t0, true) // short-trip token: to the front
	q.join(8, t0, true) // a second token: behind the first, still ahead of the rest
	q.join(2, t0, true) // already queued: no change
	if want := []int32{9, 8, 1, 2, 3}; !slices.Equal(q.order, want) {
		t.Fatalf("order %v, want %v", q.order, want)
	}
	all := func(int32) bool { return true }
	if id, _ := q.head(all); id != 9 {
		t.Fatalf("head %d", id)
	}
	if id, _ := q.head(func(id int32) bool { return id != 9 && id != 8 }); id != 1 {
		t.Fatalf("head skipping busy drivers %d", id)
	}

	// Driver 1 steps out: skipped while outside, keeps the place on return within 5 min.
	q.observe(1, false, t0)
	if id, _ := q.head(func(id int32) bool { return id > 8 || id < 8 && id != 9 }); id == 1 {
		t.Fatal("a driver outside the geofence was offered")
	}
	if q.observe(1, false, t0.Add(4*time.Minute)) {
		t.Fatal("lost place inside the tolerance")
	}
	q.observe(1, true, t0.Add(4*time.Minute+30*time.Second))
	if q.observe(1, false, t0.Add(6*time.Minute)) || !q.has(1) {
		t.Fatal("the out-timer did not reset on return")
	}
	// Out again for more than 5 min: gone.
	if !q.observe(1, false, t0.Add(11*time.Minute+time.Second)) || q.has(1) {
		t.Fatal("driver kept the place after 5 min outside")
	}
	if want := []int32{9, 8, 2, 3}; !slices.Equal(q.order, want) {
		t.Fatalf("order %v, want %v", q.order, want)
	}
}

func TestAirportScenario(t *testing.T) {
	zone := geo.Offset(kl, 0, 1000)
	hold := geo.Offset(kl, 0, 2000)
	sc := &Scenario{Name: "airport", Stage: "launch", StartHour: 14, Minutes: 45, DemandScale: 0.05, SupplyScale: 0.05,
		Events: []Event{
			{Kind: "burst", FromMin: 0, ToMin: 30, Centre: zone, RadiusM: 300, Count: 150},
			{Kind: "airport_queue", FromMin: 0, ToMin: 45, Centre: zone, RadiusM: 400, HoldCentre: hold, HoldRadiusM: 300,
				Drivers: 30, InflowPerMin: 1, StepOutPerHour: 3, ShortTripShare: 1},
		}}
	e, _ := smallWorld(t, sc)
	if err := e.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	c := e.M.Result.Counters
	t.Logf("%v", c)
	if c["double_assignments"] != 0 {
		t.Fatal("double assignment")
	}
	if c["airport_assigned_from_queue"] < 60 {
		t.Fatalf("only %d airport trips from the queue", c["airport_assigned_from_queue"])
	}
	if c["airport_lost_place"] == 0 {
		t.Fatal("no driver lost a place despite stepping out often")
	}
	if c["airport_short_trips"] == 0 || c["airport_priority_reentries"] == 0 {
		t.Fatal("short-trip priority re-entry never happened")
	}
	if c["airport_priority_reentries"] > c["airport_short_trips"] {
		t.Fatal("more re-entries than tokens")
	}
	if w := e.M.Result.Latency["airport_queue_wait"]; w.Count == 0 {
		t.Fatal("no queue waits recorded")
	}
}

func TestAirportScenarioValidation(t *testing.T) {
	sc := &Scenario{Name: "x", Stage: "y1", Minutes: 10, Events: []Event{{Kind: "airport_queue", FromMin: 0, ToMin: 10, RadiusM: 100}}}
	if err := sc.validate(); err == nil {
		t.Fatal("airport_queue without a holding area accepted")
	}
}

func TestAirportSkipped(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 21, 0, 0, 0, time.UTC)
	q := newAirportQueue(5 * time.Minute)
	for _, id := range []int32{1, 2, 3} {
		q.join(id, t0, false)
	}
	free := func(id int32) bool { return id != 1 } // driver 1 is busy with another offer
	if q.skipped(2, free) {
		t.Fatal("2 is the first eligible driver")
	}
	if !q.skipped(3, free) {
		t.Fatal("offering 3 passes over 2")
	}
	if !q.skipped(99, free) {
		t.Fatal("offering a driver outside the queue passes over 2")
	}
	q.observe(2, false, t0) // 2 steps out: offering 3 is now in order
	if q.skipped(3, free) {
		t.Fatal("a driver outside the geofence is not passed over")
	}
}

// A driver with a priority token who takes a city job gives the token up; otherwise they
// park at every drop-off for the rest of the run.
func TestAssignClearsReturning(t *testing.T) {
	e, _ := smallWorld(t, &Scenario{Name: "t", Stage: "launch", StartHour: 14, Minutes: 1, DemandScale: 0.01, SupplyScale: 0.01})
	d := e.drivers[0]
	e.goOnline(d)
	d.returning, d.State = true, Offered
	q := &Request{ID: 0, Created: e.now, pNode: d.to, dNode: d.at, tried: map[int32]bool{}, driver: -1}
	e.reqs = append(e.reqs, q)
	e.assign(q, d, 60)
	if d.returning {
		t.Fatal("returning flag survived an assignment")
	}
}
