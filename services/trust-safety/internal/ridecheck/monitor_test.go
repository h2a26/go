package ridecheck

import (
	"testing"
	"time"

	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/services/trust-safety/internal/domain"
)

var th = Thresholds{LongStop: 4 * time.Minute, DeviationM: 1000}

func kinds(ds []Detection) []string {
	var out []string
	for _, d := range ds {
		out = append(out, d.Kind)
	}
	return out
}

func TestLongStop(t *testing.T) {
	m, t0, p := NewMonitor(), time.Date(2026, 12, 17, 23, 0, 0, 0, time.UTC), geo.Point{Lat: 3.15, Lng: 101.7}
	m.Start(Trip{DriverID: "d1", TripID: "t1"})
	if got := m.Ping("d2", p, 0, t0, th); got != nil {
		t.Fatal("a driver not on a trip is watched")
	}
	m.Ping("d1", p, 0, t0, th)
	if got := m.Ping("d1", p, 2, t0.Add(4*time.Minute), th); got != nil {
		t.Fatalf("at the threshold: %v", kinds(got))
	}
	if got := kinds(m.Ping("d1", p, 0, t0.Add(4*time.Minute+time.Second), th)); len(got) != 1 || got[0] != domain.CheckLongStop {
		t.Fatalf("past the threshold: %v", got)
	}
	if got := m.Ping("d1", p, 0, t0.Add(9*time.Minute), th); got != nil {
		t.Fatalf("repeated within 10 min: %v", kinds(got))
	}
	m.Ping("d1", p, 30, t0.Add(9*time.Minute+time.Second), th) // moves: the clock resets
	m.Ping("d1", p, 0, t0.Add(10*time.Minute), th)
	if got := kinds(m.Ping("d1", p, 0, t0.Add(14*time.Minute+time.Second+time.Millisecond), th)); len(got) != 1 {
		t.Fatalf("a second stop after 10 min: %v", got)
	}
}

func TestLongStopNotActedOnComesBack(t *testing.T) {
	m, t0, p := NewMonitor(), time.Now(), geo.Point{Lat: 3.15, Lng: 101.7}
	m.Start(Trip{DriverID: "d1", TripID: "t1"})
	m.Ping("d1", p, 0, t0, th)
	if len(m.Ping("d1", p, 0, t0.Add(5*time.Minute), th)) != 1 {
		t.Fatal("no stop")
	}
	m.Snooze("d1", t0.Add(5*time.Minute)) // the cell was jammed
	if len(m.Ping("d1", p, 0, t0.Add(9*time.Minute), th)) != 0 {
		t.Fatal("the clock did not restart")
	}
	if len(m.Ping("d1", p, 0, t0.Add(9*time.Minute+2*time.Second), th)) != 1 {
		t.Fatal("not looked at again after another SAF-P-03")
	}
	m.Unfire("d1", domain.CheckLongStop) // the prompt could not be written
	if len(m.Ping("d1", p, 0, t0.Add(9*time.Minute+3*time.Second), th)) != 1 {
		t.Fatal("the retry did not detect it again")
	}
}

func TestSpeedFromPositions(t *testing.T) {
	m, t0 := NewMonitor(), time.Now()
	m.Start(Trip{DriverID: "d1", TripID: "t1"})
	p := geo.Point{Lat: 3.15, Lng: 101.7}
	for i := range 40 { // 20 m every 2 s (36 km/h) for 80 s, no speed reported
		if got := m.Ping("d1", geo.Offset(p, 90, float64(20*i)), 0, t0.Add(time.Duration(2*i)*time.Second),
			Thresholds{LongStop: time.Minute}); got != nil {
			t.Fatalf("moving read as stopped: %v", kinds(got))
		}
	}
	q := geo.Offset(p, 90, 800)
	m.Ping("d1", q, 0, t0.Add(100*time.Second), Thresholds{LongStop: time.Minute}) // 20 m in 22 s: still moving
	m.Ping("d1", q, 0, t0.Add(102*time.Second), Thresholds{LongStop: time.Minute}) // stopped from here
	if got := m.Ping("d1", q, 0, t0.Add(161*time.Second), Thresholds{LongStop: time.Minute}); got != nil {
		t.Fatalf("stopped for 59 s: %v", kinds(got))
	}
	if got := m.Ping("d1", q, 0, t0.Add(163*time.Second), Thresholds{LongStop: time.Minute}); len(got) != 1 {
		t.Fatal("standing still without a speed reading is not a stop")
	}
}

func TestRouteDeviation(t *testing.T) {
	route := []geo.Point{{Lat: 3.10, Lng: 101.60}, {Lat: 3.10, Lng: 101.70}}
	on, off := geo.Point{Lat: 3.1005, Lng: 101.65}, geo.Point{Lat: 3.12, Lng: 101.65} // ~55 m, ~2.2 km off
	m, t0 := NewMonitor(), time.Now()
	m.Start(Trip{DriverID: "d1", TripID: "t1", Route: route})
	m.Ping("d1", off, 40, t0, th)
	m.Ping("d1", on, 40, t0.Add(time.Minute), th) // back on the route: the clock resets
	m.Ping("d1", off, 40, t0.Add(90*time.Second), th)
	if got := m.Ping("d1", off, 40, t0.Add(3*time.Minute), th); got != nil {
		t.Fatalf("off for 90 s: %v", kinds(got))
	}
	if got := kinds(m.Ping("d1", off, 40, t0.Add(3*time.Minute+30*time.Second), th)); len(got) != 1 || got[0] != domain.CheckRouteDeviation {
		t.Fatalf("off for 2 min: %v", got)
	}
	m.Start(Trip{DriverID: "d2", TripID: "t2"}) // no planned route
	m.Ping("d2", off, 40, t0, th)
	if got := m.Ping("d2", off, 40, t0.Add(5*time.Minute), th); got != nil {
		t.Fatalf("deviation without a route: %v", kinds(got))
	}
	m.End("d1", "other-trip")
	m.End("d2", "t2")
	if m.Watching() != 1 {
		t.Fatalf("watching %d", m.Watching())
	}
}
