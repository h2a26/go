package domain

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/h2a26/go/internal/apperr"
)

var t0 = time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)

func quote() Quote {
	return Quote{ID: "q1", RiderID: "r1", City: "KUL", Tier: "car", Pickup: LatLng{31_578_000, 1_017_119_000},
		Dropoff: LatLng{31_340_000, 1_016_860_000}, FareSen: 1800, ExpiresAt: t0.Add(time.Minute), Snapshot: []byte{1}}
}

// edges is the FSD Trip Lifecycle §1 diagram.
var edges = map[State][]State{
	Searching:            {DriverAssigned, NoDriverFound, CancelledByRider, CancelledByOps},
	DriverAssigned:       {DriverArrived, Searching, CancelledByRider, CancelledByOps},
	DriverArrived:        {OnTrip, NoShow, CancelledByRider, Searching},
	OnTrip:               {CompletedPendingFare, CancelledByOps},
	CompletedPendingFare: {Completed},
}

// TestStateMachineProperties drives one trip with random commands, including retries,
// stale rounds and the wrong driver, and checks after every step that only diagram
// edges are taken, a change bumps the version by exactly one, a refused or repeated
// command changes nothing, and the driver fields match the state.
func TestStateMachineProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		p := DefaultParams()
		now := t0
		tr, err := New("t1", "ABCD2345", quote(), "CASH", now)
		if err != nil {
			rt.Fatal(err)
		}
		drivers := []string{"d1", "d2", "d3"}
		for range rapid.IntRange(1, 40).Draw(rt, "steps") {
			now = now.Add(time.Duration(rapid.IntRange(0, 400).Draw(rt, "advance_s")) * time.Second)
			before := *tr
			before.ReviewFlags = slices.Clone(tr.ReviewFlags)
			drv := rapid.SampledFrom(append(drivers, tr.DriverID)).Draw(rt, "driver")
			round := tr.SearchRound - rapid.IntRange(0, 1).Draw(rt, "stale")
			var changed bool
			var err error
			redispatch := false
			switch cmd := rapid.IntRange(0, 7).Draw(rt, "cmd"); cmd {
			case 0:
				changed, err = tr.Assign(round, drv, "v-"+drv, now)
			case 1:
				changed, err = tr.Arrive(drv, rapid.Bool().Draw(rt, "unverified"), now)
			case 2:
				changed, err = tr.Start(drv, now)
			case 3:
				changed, err = tr.Complete(drv, 99, now)
			case 4:
				changed = tr.SearchExpired(round, now)
			case 5:
				changed, err = tr.CancelByRider(RiderCancel{Reason: "x", FeeSen: 500,
					ETAGrowth: time.Duration(rapid.IntRange(0, 600).Draw(rt, "eta_growth_s")) * time.Second}, p, now)
			case 6:
				reason := rapid.SampledFrom([]string{ReasonNoShow, "car broke down"}).Draw(rt, "reason")
				var r DriverCancelResult
				r, err = tr.CancelByDriver(drv, reason, 500, p, now)
				changed, redispatch = r.Changed, r.Redispatch
				if r.Redispatch && r.LeftDriver != before.DriverID {
					rt.Fatalf("left driver %q, was %q", r.LeftDriver, before.DriverID)
				}
			case 7:
				changed, err = tr.CancelByOps(ActorOps, "safety", now)
			}

			if err != nil || !changed {
				if !reflect.DeepEqual(before, *tr) {
					rt.Fatalf("refused or repeated command changed the trip: err=%v\nbefore %+v\nafter  %+v", err, before, *tr)
				}
				if err != nil && apperr.ReasonOf(err) == "" && apperr.KindOf(err) != apperr.Invalid {
					rt.Fatalf("refusal without a reason: %v", err)
				}
				continue
			}
			if !slices.Contains(edges[before.State], tr.State) {
				rt.Fatalf("illegal edge %s → %s", before.State, tr.State)
			}
			if tr.Version != before.Version+1 {
				rt.Fatalf("version %d → %d", before.Version, tr.Version)
			}
			wantRound := before.SearchRound
			if redispatch {
				wantRound++
			}
			if tr.SearchRound != wantRound {
				rt.Fatalf("search round %d → %d (redispatch %v)", before.SearchRound, tr.SearchRound, redispatch)
			}
			if tr.State.HoldsDriver() && tr.DriverID == "" || tr.State == Searching && tr.DriverID != "" {
				rt.Fatalf("state %s with driver %q", tr.State, tr.DriverID)
			}
			if tr.CancelFeeSen != 0 && tr.State != CancelledByRider && tr.State != NoShow {
				rt.Fatalf("fee %d in %s", tr.CancelFeeSen, tr.State)
			}
		}
	})
}

func TestRiderCancelFees(t *testing.T) {
	p := DefaultParams()
	p.Ref = "trip@/v4"
	assigned := func() *Trip {
		tr, _ := New("t1", "C", quote(), "CASH", t0)
		_, _ = tr.Assign(1, "d1", "v1", t0)
		return tr
	}
	cases := []struct {
		name  string
		after time.Duration
		c     RiderCancel
		fee   int64
		flag  bool
	}{
		{"inside free window (TRP-BR-02)", 2 * time.Minute, RiderCancel{FeeSen: 500}, 0, false},
		{"after free window (TRP-BR-03)", 2*time.Minute + time.Second, RiderCancel{FeeSen: 500}, 500, false},
		{"driver ETA grew (TRP-BR-04)", 10 * time.Minute, RiderCancel{FeeSen: 500, ETAGrowth: 6 * time.Minute}, 0, true},
		{"driver moved away (TRP-BR-04)", 10 * time.Minute, RiderCancel{FeeSen: 500, MovedAway: true}, 0, true},
	}
	for _, c := range cases {
		tr := assigned()
		if _, err := tr.CancelByRider(c.c, p, t0.Add(c.after)); err != nil {
			t.Fatal(c.name, err)
		}
		if tr.CancelFeeSen != c.fee || slices.Contains(tr.ReviewFlags, FlagDriverETAGrew) != c.flag || tr.ParamsVersion != "trip@/v4" {
			t.Errorf("%s: fee %d flags %v params %q", c.name, tr.CancelFeeSen, tr.ReviewFlags, tr.ParamsVersion)
		}
	}
	tr, _ := New("t1", "C", quote(), "CASH", t0)
	if _, _ = tr.CancelByRider(RiderCancel{FeeSen: 500}, p, t0.Add(time.Hour)); tr.CancelFeeSen != 0 {
		t.Error("cancel while searching must be free (TRP-BR-01)")
	}
}

func TestDriverCancel(t *testing.T) {
	p := DefaultParams()
	tr, _ := New("t1", "C", quote(), "CASH", t0)
	_, _ = tr.Assign(1, "d1", "v1", t0)
	_, _ = tr.Arrive("d1", false, t0.Add(time.Minute))
	if _, err := tr.CancelByDriver("d1", ReasonNoShow, 500, p, t0.Add(5*time.Minute)); apperr.ReasonOf(err) != ReasonIllegalTransition {
		t.Fatalf("no-show before the wait: %v", err)
	}
	r, err := tr.CancelByDriver("d1", "flat tyre", 500, p, t0.Add(5*time.Minute))
	if err != nil || !r.Redispatch || tr.State != Searching || tr.SearchRound != 2 || tr.DriverID != "" {
		t.Fatalf("TRP-BR-07: %+v %v %+v", r, err, tr)
	}
	if _, err := tr.Assign(1, "d2", "v2", t0.Add(6*time.Minute)); apperr.ReasonOf(err) != ReasonStaleSearchRound {
		t.Fatalf("offer from round 1 after re-dispatch: %v", err)
	}
	_, _ = tr.Assign(2, "d2", "v2", t0.Add(6*time.Minute))
	_, _ = tr.Arrive("d2", false, t0.Add(7*time.Minute))
	if _, err := tr.CancelByDriver("d2", ReasonNoShow, 500, p, t0.Add(12*time.Minute)); err != nil || tr.State != NoShow || tr.CancelFeeSen != 500 {
		t.Fatalf("TRP-BR-06: %v %+v", err, tr)
	}
}

func TestWrongDriverLooksLikeNotFound(t *testing.T) {
	tr, _ := New("t1", "C", quote(), "CASH", t0)
	_, _ = tr.Assign(1, "d1", "v1", t0)
	if _, err := tr.Arrive("d2", false, t0); apperr.KindOf(err) != apperr.NotFound {
		t.Fatalf("%v", err)
	}
}

func TestExpiredQuote(t *testing.T) {
	if _, err := New("t1", "C", quote(), "CASH", t0.Add(2*time.Minute)); apperr.ReasonOf(err) != ReasonQuoteExpired {
		t.Fatal(err)
	}
}
