package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/trip/internal/domain"
)

type fakePaths struct {
	path  []Seen
	err   error
	calls int
}

func (f *fakePaths) Path(context.Context, string) ([]Seen, error) {
	f.calls++
	return f.path, f.err
}

var pickup = domain.LatLng{LatE7: 31_578_000, LngE7: 1_017_119_000} // fakeQuotes

// north is a driver seen every 10 s until `until`, `from` m north of the pickup and `step` m
// farther each time.
func north(until time.Time, n int, from, step float64) []Seen {
	var out []Seen
	for i := range n {
		at := pickup
		at.LatE7 += int32((from + step*float64(i)) * 90) // 1 m is about 90e-7 degrees
		out = append(out, Seen{At: at, When: until.Add(time.Duration(i-n+1) * 10 * time.Second)})
	}
	return out
}

// A rider who cancels for a fee pays nothing when the driver is the one who is late (TRP-BR-04).
// The driver accepted at t0 and promised to come in 5 minutes.
func TestLateDriver(t *testing.T) {
	down := errors.New("location is down")
	for _, c := range []struct {
		name  string
		after time.Duration
		takes int32 // seconds, by the road
		age   time.Duration
		path  func(now time.Time) []Seen
		down  bool
		fee   int64
	}{
		{name: "on the way", after: 3 * time.Minute, fee: 500},
		{name: "six minutes too late", after: 3 * time.Minute, takes: 480, fee: 0},
		{name: "the same, but the position is old", after: 3 * time.Minute, takes: 480, age: 61 * time.Second, fee: 500},
		{name: "drives away for 2 minutes", after: 3 * time.Minute, path: func(n time.Time) []Seen { return north(n, 13, 400, 40) }, fee: 0},
		{name: "drives away for a minute and a half", after: 3 * time.Minute, path: func(n time.Time) []Seen { return north(n, 10, 400, 40) }, fee: 500},
		{name: "stands still, GPS drifts", after: 3 * time.Minute, path: func(n time.Time) []Seen { return north(n, 13, 400, 2) }, fee: 500},
		{name: "came closer in between", after: 3 * time.Minute, path: func(n time.Time) []Seen {
			p := north(n, 13, 400, 40)
			p[6].At = p[3].At
			return p
		}, fee: 500},
		{name: "drove away, a while ago", after: 4 * time.Minute, path: func(n time.Time) []Seen { return north(n.Add(-time.Minute), 13, 400, 40) }, fee: 500},
		{name: "nobody answers", after: 3 * time.Minute, down: true, fee: 500},
		{name: "nobody answers, and the clock says it", after: 10*time.Minute + time.Second, down: true, fee: 0},
	} {
		s, _, clk := newService()
		ctx := context.Background()
		tr, _ := s.CreateTrip(ctx, CreateTrip{RequestID: "k", RiderID: "r1", QuoteID: "q1", PaymentMethod: "CASH"})
		if _, err := s.AssignDriver(ctx, tr.ID, 1, "o1", "d1", "v1", 300); err != nil {
			t.Fatal(err)
		}
		clk.Advance(c.after)
		pos, paths := &fakePositions{at: clk.Now().Add(-c.age)}, &fakePaths{}
		if c.path != nil {
			paths.path = c.path(clk.Now())
		}
		if c.down {
			pos.err, paths.err = down, down
		}
		s.Positions, s.Paths, s.Routes = pos, paths, &fakeRoutes{takesS: c.takes}
		p, err := s.CancelPreview(ctx, tr.ID, "r1")
		if err != nil || p.FeeSen != c.fee {
			t.Errorf("%s: preview %+v %v, want %d", c.name, p, err, c.fee)
		}
		got, err := s.CancelTrip(ctx, tr.ID, domain.ActorRider, "r1", "CHANGED_MIND", &p.FeeSen)
		if err != nil || got.CancelFeeSen != c.fee || got.Flagged(domain.FlagDriverETAGrew) != (c.fee == 0) {
			t.Errorf("%s: cancel %+v %v", c.name, got, err)
		}
	}
}

// Away before the trip was theirs is not away from it.
func TestDroveAwayStartsWithTheTrip(t *testing.T) {
	path := north(t0, 13, 400, 40)
	if !droveAway(path, pickup, t0.Add(-awayFor), t0) || droveAway(path, pickup, t0.Add(-awayFor+time.Second), t0) {
		t.Fatal("the positions before the assignment count")
	}
	if droveAway(nil, pickup, t0.Add(-time.Hour), t0) {
		t.Fatal("no positions")
	}
}

// Location and maps are asked only when the answer decides about money.
func TestLateDriverAsksOnlyWhenItMatters(t *testing.T) {
	s, _, clk := newService()
	ctx := context.Background()
	pos, paths, roads := &fakePositions{}, &fakePaths{}, &fakeRoutes{}
	s.Positions, s.Paths, s.Routes = pos, paths, roads
	tr, _ := s.CreateTrip(ctx, CreateTrip{RequestID: "k", RiderID: "r1", QuoteID: "q1", PaymentMethod: "CASH"})
	look := func(when string, want int) {
		t.Helper()
		pos.at = clk.Now()
		if _, err := s.CancelPreview(ctx, tr.ID, "r1"); err != nil || paths.calls != want || roads.calls != want {
			t.Errorf("%s: location asked %d times, maps %d, want %d (%v)", when, paths.calls, roads.calls, want, err)
		}
	}
	look("searching", 0)
	_, _ = s.AssignDriver(ctx, tr.ID, 1, "o1", "d1", "v1", 300)
	look("free window", 0)
	clk.Advance(3 * time.Minute)
	look("a fee is due", 1)
	clk.Advance(8 * time.Minute)
	look("late by the clock", 1)
	_, _ = s.MarkArrived(ctx, tr.ID, "d1")
	look("arrived", 1)
	if got, err := s.CancelTrip(ctx, tr.ID, domain.ActorRider, "r1", domain.ReasonDriverAsked, nil); err != nil || got.CancelFeeSen != 0 || paths.calls != 1 {
		t.Errorf("the driver asked: %+v %v", got, err)
	}
}

// TRP-BR-12: nothing to pay, and a rider who says it often is looked at.
func TestDriverAskedToCancel(t *testing.T) {
	s, _, clk := newService()
	ctx := context.Background()
	for i, want := range [][]string{
		{domain.FlagDriverAsked}, {domain.FlagDriverAsked}, {domain.FlagDriverAsked},
		{domain.FlagDriverAsked, domain.FlagRiderClaims},
		{domain.FlagDriverAsked}, // 31 days later
	} {
		if i == 4 {
			clk.Advance(31 * 24 * time.Hour)
		}
		tr, err := s.CreateTrip(ctx, CreateTrip{RequestID: fmt.Sprint(i), RiderID: "r1", QuoteID: fmt.Sprint(i), PaymentMethod: "CASH"})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = s.AssignDriver(ctx, tr.ID, 1, "o", "d1", "v1", 300)
		clk.Advance(5 * time.Minute)
		free := int64(0)
		got, err := s.CancelTrip(ctx, tr.ID, domain.ActorRider, "r1", domain.ReasonDriverAsked, &free)
		if err != nil || got.CancelFeeSen != 0 || !slices.Equal(got.ReviewFlags, want) {
			t.Fatalf("claim %d: fee %d flags %v %v, want %v", i+1, got.CancelFeeSen, got.ReviewFlags, err, want)
		}
	}
}

func TestShownFeeIsChecked(t *testing.T) {
	s, st, clk := newService()
	ctx := context.Background()
	tr, _ := s.CreateTrip(ctx, CreateTrip{RequestID: "k", RiderID: "r1", QuoteID: "q1", PaymentMethod: "CASH"})
	_, _ = s.AssignDriver(ctx, tr.ID, 1, "o1", "d1", "v1", 300)
	p, _ := s.CancelPreview(ctx, tr.ID, "r1")
	clk.Advance(s.Params.FreeCancelWindow + time.Second)
	n := len(st.st.events)
	if _, err := s.CancelTrip(ctx, tr.ID, domain.ActorRider, "r1", "x", &p.FeeSen); apperr.ReasonOf(err) != domain.ReasonCancelFeeChanged {
		t.Fatalf("charged more than shown: %v", err)
	}
	if got, _ := s.GetTrip(ctx, tr.ID); got.State != domain.DriverAssigned || len(st.st.events) != n {
		t.Fatalf("refused, but changed: %+v", got)
	}
}

type brokenFees struct{}

func (brokenFees) Schedule(context.Context, string, string) (FeeSchedule, error) {
	return FeeSchedule{}, apperr.New(apperr.Unavailable, "", "pricing down")
}

func TestWaitingClockHasThePrice(t *testing.T) {
	s, _, clk := newService()
	ctx := context.Background()
	tr, _ := s.CreateTrip(ctx, CreateTrip{RequestID: "k", RiderID: "r1", QuoteID: "q1", PaymentMethod: "CASH"})
	got, _ := s.AssignDriver(ctx, tr.ID, 1, "o1", "d1", "v1", 300)
	if w := s.Waiting(ctx, got); w != nil {
		t.Fatalf("waiting before the arrival: %+v", w)
	}
	got, _ = s.MarkArrived(ctx, tr.ID, "d1")
	if w := s.Waiting(ctx, got); w == nil || !w.StartedAt.Equal(clk.Now()) || w.PerMinuteSen != testSchedule.WaitingPerMinSen {
		t.Fatalf("%+v", w)
	}
	// Without a price the clock still runs.
	s.Fees = brokenFees{}
	if w := s.Waiting(ctx, got); w == nil || w.PerMinuteSen != 0 || !w.PaidFrom.Equal(clk.Now().Add(s.Params.WaitingGrace)) {
		t.Fatalf("%+v", w)
	}
}
