package domain

import (
	"testing"

	"pgregory.net/rapid"

	"github.com/h2a26/go/internal/driverstate"
)

func TestDecide(t *testing.T) {
	cases := []struct {
		cur  driverstate.State
		f    Facts
		want Decision
	}{
		{driverstate.Unknown, Facts{Phase: PhaseOnTrip, Online: true}, Decision{To: driverstate.OnTrip}},
		{driverstate.Available, Facts{Phase: PhaseAssigned}, Decision{To: driverstate.EnRoutePickup}},
		{driverstate.Unknown, Facts{Phase: PhaseArrived, Online: false}, Decision{To: driverstate.Arrived}},
		{driverstate.Offered, Facts{Online: true}, Decision{Leave: true}},
		{driverstate.Offered, Facts{Online: false}, Decision{To: driverstate.Offline}},
		{driverstate.Unknown, Facts{Online: true}, Decision{To: driverstate.Available}},
		{driverstate.OnTrip, Facts{Online: true}, Decision{To: driverstate.Available}},
		{driverstate.Unknown, Facts{Online: true, PendingOffline: true}, Decision{To: driverstate.Offline}},
		{driverstate.Available, Facts{}, Decision{To: driverstate.Offline}},
		{driverstate.Missing, Facts{Phase: PhaseEnded, Online: true}, Decision{To: driverstate.Available}},
	}
	for _, c := range cases {
		if got := Decide(c.cur, c.f); got != c.want {
			t.Errorf("Decide(%q, %+v) = %+v, want %+v", c.cur, c.f, got, c.want)
		}
	}
}

// The reconciler never makes a driver dispatchable while trip says they have a trip, and
// never while driver-supply says they are offline (TSD §5.5: a gap only reduces supply).
func TestDecideNeverDoubleBooks(t *testing.T) {
	states := []driverstate.State{driverstate.Missing, driverstate.Unknown, driverstate.Offline, driverstate.Available,
		driverstate.Offered, driverstate.EnRoutePickup, driverstate.Arrived, driverstate.OnTrip}
	phases := []Phase{PhaseNone, PhaseAssigned, PhaseArrived, PhaseOnTrip, PhaseEnded}
	rapid.Check(t, func(t *rapid.T) {
		cur := rapid.SampledFrom(states).Draw(t, "cur")
		f := Facts{Phase: rapid.SampledFrom(phases).Draw(t, "phase"), Online: rapid.Bool().Draw(t, "online"),
			PendingOffline: rapid.Bool().Draw(t, "pending")}
		d := Decide(cur, f)
		end := d.To
		if d.Leave {
			end = cur
		}
		if end == driverstate.Available && (f.Phase.Active() || !f.Online || f.PendingOffline) {
			t.Fatalf("available with %+v", f)
		}
		if f.Phase.Active() && !end.Busy() {
			t.Fatalf("trip in phase %s but state %s", f.Phase, end)
		}
	})
}

func TestTransitions(t *testing.T) {
	for _, p := range []Phase{PhaseAssigned, PhaseArrived, PhaseOnTrip, PhaseEnded} {
		tr := TransitionTo(p)
		if tr.To == driverstate.Missing || len(tr.From) == 0 {
			t.Errorf("phase %s has no transition", p)
		}
	}
	if !TransitionTo(PhaseEnded).Honour {
		t.Error("trip end must honour pending_offline")
	}
	if TransitionTo(PhaseNone).To != driverstate.Missing {
		t.Error("no transition for PhaseNone")
	}
}

func TestRecords(t *testing.T) {
	if (DriverTrip{}).Records(1) {
		t.Error("no trip records nothing")
	}
	if !(DriverTrip{TripID: "t", Phase: PhaseOnTrip}).Records(99) {
		t.Error("active trip records")
	}
	ended := DriverTrip{TripID: "t", Phase: PhaseEnded, FinalSeq: 10}
	if !ended.Records(10) || ended.Records(11) {
		t.Error("ended trip records late points up to final_seq only")
	}
}

func TestTraceCodecAndSort(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		p := TracePoint{Seq: rapid.Uint64().Draw(t, "seq"), LatE7: rapid.Int32().Draw(t, "lat"), LngE7: rapid.Int32().Draw(t, "lng"),
			AtMs: rapid.Int64().Draw(t, "at"), AccuracyM: rapid.Uint32().Draw(t, "acc"), Round: rapid.IntRange(0, 1000).Draw(t, "round")}
		got, err := DecodeTracePoint(p.Encode())
		if err != nil || got != p {
			t.Fatalf("round trip %+v → %+v, %v", p, got, err)
		}
	})
	ps := SortTrace([]TracePoint{{Seq: 3, AtMs: 1}, {Seq: 1}, {Seq: 3, AtMs: 2}, {Seq: 2}, {Seq: 1}})
	if len(ps) != 3 || ps[0].Seq != 1 || ps[1].Seq != 2 || ps[2].Seq != 3 || ps[2].AtMs != 1 {
		t.Fatalf("sorted %+v", ps)
	}
	// Two drivers' phones count their own seq: the first driver's points come first, and the same
	// seq of both is two points.
	ps = SortTrace([]TracePoint{{Seq: 1, Round: 2}, {Seq: 9, Round: 1}, {Seq: 2, Round: 2}, {Seq: 2, Round: 1}, {Seq: 2, Round: 2, AtMs: 7}})
	if len(ps) != 4 || ps[0] != (TracePoint{Seq: 2, Round: 1}) || ps[1].Seq != 9 || ps[2].Seq != 1 || ps[3] != (TracePoint{Seq: 2, Round: 2}) {
		t.Fatalf("two drivers sorted %+v", ps)
	}
	// Points recorded before rounds existed.
	if p, err := DecodeTracePoint("1:2:3:4:5"); err != nil || p.Round != 0 || p.AccuracyM != 5 {
		t.Fatalf("old format %+v %v", p, err)
	}
	if _, err := DecodeTracePoint("1:2:3"); err == nil {
		t.Fatal("short point accepted")
	}
	if _, err := DecodeTracePoint("1:x:3:4:5"); err == nil {
		t.Fatal("bad lat accepted")
	}
}

func TestPhaseOfTripState(t *testing.T) {
	for s, want := range map[string]Phase{"DRIVER_ASSIGNED": PhaseAssigned, "DRIVER_ARRIVED": PhaseArrived, "ON_TRIP": PhaseOnTrip,
		"COMPLETED_PENDING_FARE": PhaseNone, "SEARCHING": PhaseNone} {
		if got := PhaseOfTripState(s); got != want {
			t.Errorf("%s → %q", s, got)
		}
	}
}
