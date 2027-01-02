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
	DriverArrived:        {OnTrip, NoShow, CancelledByRider, CancelledByOps, Searching},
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
				changed, err = tr.Assign(round, drv, "v-"+drv, 240, now)
			case 1:
				changed, err = tr.Arrive(drv, rapid.Bool().Draw(rt, "unverified"), now)
			case 2:
				changed, err = tr.Start(drv, now)
			case 3:
				changed, err = tr.Complete(drv, 99, now)
			case 4:
				changed = tr.SearchExpired(round, now)
			case 5:
				changed, err = tr.CancelByRider(RiderCancel{Reason: rapid.SampledFrom([]string{"x", ReasonDriverAsked}).Draw(rt, "why"), FeeSen: 500,
					Arriving: now.Add(time.Duration(rapid.IntRange(0, 600).Draw(rt, "eta_s")) * time.Second)}, p, now)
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

// The driver accepted at t0 and promised to be there in 5 minutes.
func TestRiderCancelFees(t *testing.T) {
	p := DefaultParams()
	p.Ref = "trip@/v4"
	m := func(min float64) time.Time { return t0.Add(time.Duration(min * float64(time.Minute))) }
	cases := []struct {
		name    string
		arrived float64 // minutes after t0; 0: still on the way
		after   float64
		c       RiderCancel
		fee     int64
		flags   []string
	}{
		{"inside free window (TRP-BR-02)", 0, 2, RiderCancel{}, 0, nil},
		{"after free window (TRP-BR-03)", 0, 2.1, RiderCancel{}, 500, nil},
		{"arrives 5 minutes late", 0, 3, RiderCancel{Arriving: m(10)}, 500, nil},
		{"arrives more than 5 minutes late (TRP-BR-04)", 0, 3, RiderCancel{Arriving: m(10.1)}, 0, []string{FlagDriverETAGrew}},
		{"not there 5 minutes after the promise, maps silent (TRP-BR-04)", 0, 10.1, RiderCancel{}, 0, []string{FlagDriverETAGrew}},
		{"an old arrival time does not help a driver who is late by the clock", 0, 10.1, RiderCancel{Arriving: m(6)}, 0, []string{FlagDriverETAGrew}},
		{"drove away (TRP-BR-04)", 0, 4, RiderCancel{DroveAway: true}, 0, []string{FlagDriverETAGrew}},
		{"waits at the pickup, came in time", 5, 30, RiderCancel{}, 500, nil},
		{"waits at the pickup, came too late (TRP-BR-04)", 10.1, 11, RiderCancel{}, 0, []string{FlagDriverETAGrew}},
		{"the driver asked (TRP-BR-12)", 0, 5, RiderCancel{Reason: ReasonDriverAsked, EarlierClaims: 2}, 0, []string{FlagDriverAsked}},
		{"the driver asked at the pickup", 5, 9, RiderCancel{Reason: ReasonDriverAsked}, 0, []string{FlagDriverAsked}},
		{"the driver asked, for the 4th time in 30 days", 0, 5, RiderCancel{Reason: ReasonDriverAsked, EarlierClaims: 3}, 0, []string{FlagDriverAsked, FlagRiderClaims}},
	}
	for _, c := range cases {
		tr, _ := New("t1", "C", quote(), "CASH", t0)
		_, _ = tr.Assign(1, "d1", "v1", 300, t0)
		if c.arrived > 0 {
			_, _ = tr.Arrive("d1", false, m(c.arrived))
		}
		c.c.FeeSen = 500
		if _, err := tr.CancelByRider(c.c, p, m(c.after)); err != nil {
			t.Fatal(c.name, err)
		}
		if tr.CancelFeeSen != c.fee || !slices.Equal(tr.ReviewFlags, c.flags) || tr.ParamsVersion != "trip@/v4" {
			t.Errorf("%s: fee %d flags %v params %q", c.name, tr.CancelFeeSen, tr.ReviewFlags, tr.ParamsVersion)
		}
	}
	tr, _ := New("t1", "C", quote(), "CASH", t0)
	if _, _ = tr.CancelByRider(RiderCancel{FeeSen: 500, Reason: ReasonDriverAsked}, p, t0.Add(time.Hour)); tr.CancelFeeSen != 0 || tr.ReviewFlags != nil {
		t.Error("cancel while searching must be free (TRP-BR-01), and no driver can have asked")
	}
	// A trip assigned before the promise was kept: nobody is late.
	tr, _ = New("t1", "C", quote(), "CASH", t0)
	_, _ = tr.Assign(1, "d1", "v1", 0, t0)
	if _, _ = tr.CancelByRider(RiderCancel{FeeSen: 500, Arriving: m(60)}, p, m(30)); tr.CancelFeeSen != 500 {
		t.Error("late without a promise")
	}
}

// The rider never pays more than the app showed (trip TSD §5.4).
func TestRiderCancelShownFee(t *testing.T) {
	sen := func(n int64) *int64 { return &n }
	for _, c := range []struct {
		name    string
		shown   *int64
		reason  string
		refused bool
		fee     int64
	}{
		{"an older app shows nothing", nil, "x", false, 500},
		{"shown as free, a fee by now", sen(0), "x", true, 0},
		{"shown lower", sen(499), "x", true, 0},
		{"as shown", sen(500), "x", false, 500},
		{"cheaper by now", sen(800), "x", false, 500},
		{"free for its reason", sen(0), ReasonDriverAsked, false, 0},
	} {
		tr, _ := New("t1", "C", quote(), "CASH", t0)
		_, _ = tr.Assign(1, "d1", "v1", 300, t0)
		before := *tr
		changed, err := tr.CancelByRider(RiderCancel{Reason: c.reason, FeeSen: 500, ShownFeeSen: c.shown}, DefaultParams(), t0.Add(3*time.Minute))
		if c.refused {
			if changed || apperr.ReasonOf(err) != ReasonCancelFeeChanged || !reflect.DeepEqual(before, *tr) {
				t.Errorf("%s: %v %v %+v", c.name, changed, err, tr)
			}
		} else if err != nil || tr.CancelFeeSen != c.fee {
			t.Errorf("%s: %v fee %d", c.name, err, tr.CancelFeeSen)
		}
	}
}

func TestWaitingClock(t *testing.T) {
	p := DefaultParams()
	tr, _ := New("t1", "C", quote(), "CASH", t0)
	_, _ = tr.Assign(1, "d1", "v1", 300, t0)
	if _, ok := tr.Waiting(p); ok {
		t.Fatal("a clock before the arrival")
	}
	at := t0.Add(4 * time.Minute)
	_, _ = tr.Arrive("d1", false, at)
	w, ok := tr.Waiting(p)
	if !ok || !w.StartedAt.Equal(at) || !w.PaidFrom.Equal(at.Add(p.WaitingGrace)) || !w.NoShowFrom.Equal(at.Add(p.NoShowWait)) {
		t.Fatalf("%+v %v", w, ok)
	}
	// The clock and the rules agree to the millisecond.
	if _, err := tr.CancelByDriver("d1", ReasonNoShow, 500, p, w.NoShowFrom.Add(-time.Millisecond)); err == nil {
		t.Fatal("no-show before its time")
	}
	started := *tr
	_, _ = started.Start("d1", w.PaidFrom.Add(time.Minute))
	if got := started.BillableWaiting(p.WaitingGrace); got != time.Minute {
		t.Fatalf("billed %v for one minute after the free time", got)
	}
	if _, ok := started.Waiting(p); ok {
		t.Fatal("a clock on the trip")
	}
	if _, err := tr.CancelByDriver("d1", ReasonNoShow, 500, p, w.NoShowFrom); err != nil {
		t.Fatalf("no-show at its time: %v", err)
	}
}

func TestDriverCancel(t *testing.T) {
	p := DefaultParams()
	tr, _ := New("t1", "C", quote(), "CASH", t0)
	_, _ = tr.Assign(1, "d1", "v1", 300, t0)
	_, _ = tr.Arrive("d1", false, t0.Add(time.Minute))
	if _, err := tr.CancelByDriver("d1", ReasonNoShow, 500, p, t0.Add(5*time.Minute)); apperr.ReasonOf(err) != ReasonIllegalTransition {
		t.Fatalf("no-show before the wait: %v", err)
	}
	r, err := tr.CancelByDriver("d1", "flat tyre", 500, p, t0.Add(5*time.Minute))
	if err != nil || !r.Redispatch || tr.State != Searching || tr.SearchRound != 2 || tr.DriverID != "" {
		t.Fatalf("TRP-BR-07: %+v %v %+v", r, err, tr)
	}
	if _, err := tr.Assign(1, "d2", "v2", 300, t0.Add(6*time.Minute)); apperr.ReasonOf(err) != ReasonStaleSearchRound {
		t.Fatalf("offer from round 1 after re-dispatch: %v", err)
	}
	_, _ = tr.Assign(2, "d2", "v2", 300, t0.Add(6*time.Minute))
	_, _ = tr.Arrive("d2", false, t0.Add(7*time.Minute))
	if _, err := tr.CancelByDriver("d2", ReasonNoShow, 500, p, t0.Add(12*time.Minute)); err != nil || tr.State != NoShow || tr.CancelFeeSen != 500 {
		t.Fatalf("TRP-BR-06: %v %+v", err, tr)
	}
}

func TestWrongDriverLooksLikeNotFound(t *testing.T) {
	tr, _ := New("t1", "C", quote(), "CASH", t0)
	_, _ = tr.Assign(1, "d1", "v1", 300, t0)
	if _, err := tr.Arrive("d2", false, t0); apperr.KindOf(err) != apperr.NotFound {
		t.Fatalf("%v", err)
	}
}

func TestExpiredQuote(t *testing.T) {
	if _, err := New("t1", "C", quote(), "CASH", t0.Add(2*time.Minute)); apperr.ReasonOf(err) != ReasonQuoteExpired {
		t.Fatal(err)
	}
}
