package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/trip/internal/domain"
)

type fakePositions struct {
	at  time.Time
	err error
}

var car = domain.LatLng{LatE7: 31_600_000, LngE7: 1_017_000_000}

func (f *fakePositions) Position(_ context.Context, driverID string) (Car, time.Time, error) {
	if driverID != "d1" {
		return Car{}, time.Time{}, errors.New("wrong driver")
	}
	east := uint32(90)
	return Car{At: car, HeadingDeg: &east, SpeedDmps: 120, AccuracyM: 6}, f.at, f.err
}

type fakeRoutes struct {
	car      Car
	from, to domain.LatLng
	turns    bool
	calls    int
	none     bool
	err      error
	takesS   int32 // 0: 135
}

func (f *fakeRoutes) Route(_ context.Context, from Car, to domain.LatLng, turns bool) (Route, bool, error) {
	f.car, f.from, f.to, f.turns, f.calls = from, from.At, to, turns, f.calls+1
	if f.none || f.err != nil {
		return Route{}, false, f.err
	}
	r := Route{Polyline: "abc", DistanceM: 900, DurationS: 135}
	if f.takesS > 0 {
		r.DurationS = f.takesS
	}
	if turns {
		r.Turns = []Turn{{Kind: "ARRIVE"}}
	}
	return r, true, nil
}

// TestLiveRouteFollowsTheTrip walks a trip: no route while searching and waiting, to the pickup
// once assigned, to the drop-off on the trip, and none after it.
func TestLiveRouteFollowsTheTrip(t *testing.T) {
	s, _, clk := newService()
	pos, roads := &fakePositions{at: clk.Now()}, &fakeRoutes{}
	s.Routes = roads
	ctx := context.Background()
	tr, err := s.CreateTrip(ctx, CreateTrip{RequestID: "k", RiderID: "r1", QuoteID: "q1", PaymentMethod: "CASH"})
	if err != nil {
		t.Fatal(err)
	}
	want := func(when, leg string, to domain.LatLng) {
		t.Helper()
		s.Positions = pos // set only here: the arrival check has its own tests
		defer func() { s.Positions = nil }()
		pos.at = clk.Now().Add(-20 * time.Second)
		users := []string{"r1"}
		if leg != "" {
			users = append(users, "d1")
		}
		for _, user := range users {
			roads.calls = 0
			l, err := s.LiveRoute(ctx, tr.ID, user)
			switch {
			case err != nil:
				t.Fatalf("%s as %s: %v", when, user, err)
			case leg == "" && (l != nil || roads.calls != 0):
				t.Fatalf("%s: a route %+v, maps asked %d times", when, l, roads.calls)
			case leg != "" && (l == nil || l.Leg != leg || l.Polyline != "abc" || l.DurationS != 135 || !l.PositionAt.Equal(pos.at) ||
				roads.from != car || roads.to != to || *roads.car.HeadingDeg != 90 || roads.turns):
				t.Fatalf("%s as %s: %+v, from %v to %v", when, user, l, roads.from, roads.to)
			}
		}
	}
	step := func(_ *domain.Trip, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	want("searching", "", domain.LatLng{})
	step(s.AssignDriver(ctx, tr.ID, 1, "o1", "d1", "v1", 300))
	want("assigned", LegToPickup, tr.Quote.Pickup)
	step(s.MarkArrived(ctx, tr.ID, "d1"))
	want("arrived", "", domain.LatLng{})
	step(s.StartTrip(ctx, tr.ID, "d1"))
	want("on the trip", LegToDropoff, tr.Quote.Dropoff)
	step(s.CompleteTrip(ctx, tr.ID, "d1", 7, domain.LatLng{}))
	want("completed", "", domain.LatLng{})
}

// TestLiveRouteIsForTheTripsPeople: anyone else, and a driver who gave the trip up, gets the
// answer for a trip that does not exist.
func TestLiveRouteIsForTheTripsPeople(t *testing.T) {
	s, _, clk := newService()
	s.Routes = &fakeRoutes{}
	ctx := context.Background()
	tr, _ := s.CreateTrip(ctx, CreateTrip{RequestID: "k", RiderID: "r1", QuoteID: "q1", PaymentMethod: "CASH"})
	refused := func(user string) {
		t.Helper()
		if l, err := s.LiveRoute(ctx, tr.ID, user); l != nil || apperr.ReasonOf(err) != domain.ReasonTripNotFound {
			t.Fatalf("%q got %+v %v", user, l, err)
		}
	}
	refused("") // no driver yet: an empty caller must not match the empty driver
	if _, err := s.AssignDriver(ctx, tr.ID, 1, "o1", "d1", "v1", 300); err != nil {
		t.Fatal(err)
	}
	s.Positions = &fakePositions{at: clk.Now()}
	refused("r2")
	refused("d2")
	if _, err := s.CancelTrip(ctx, tr.ID, domain.ActorDriver, "d1", "flat tyre", nil); err != nil {
		t.Fatal(err)
	}
	refused("d1")
}

// TestLiveRouteWithoutAnAnswer: an old or missing position, no road and a failing neighbour are
// all "no route", never an error.
func TestLiveRouteWithoutAnAnswer(t *testing.T) {
	down := apperr.New(apperr.Unavailable, "", "down")
	for name, c := range map[string]struct {
		age    time.Duration
		posErr error
		roads  *fakeRoutes
		asked  int
	}{
		"old position":  {age: liveRouteFresh + time.Second, roads: &fakeRoutes{}},
		"no position":   {posErr: apperr.New(apperr.NotFound, "", "unknown driver"), roads: &fakeRoutes{}},
		"location down": {posErr: down, roads: &fakeRoutes{}},
		"no road":       {roads: &fakeRoutes{none: true}, asked: 1},
		"maps down":     {roads: &fakeRoutes{err: down}, asked: 1},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, clk := newService()
			ctx := context.Background()
			tr, _ := s.CreateTrip(ctx, CreateTrip{RequestID: "k", RiderID: "r1", QuoteID: "q1", PaymentMethod: "CASH"})
			if _, err := s.AssignDriver(ctx, tr.ID, 1, "o1", "d1", "v1", 300); err != nil {
				t.Fatal(err)
			}
			if l, err := s.LiveRoute(ctx, tr.ID, "r1"); l != nil || err != nil { // neither service configured
				t.Fatalf("%+v %v", l, err)
			}
			s.Positions, s.Routes = &fakePositions{at: clk.Now().Add(-c.age), err: c.posErr}, c.roads
			if l, err := s.LiveRoute(ctx, tr.ID, "r1"); l != nil || err != nil || c.roads.calls != c.asked {
				t.Fatalf("%+v %v, maps asked %d times", l, err, c.roads.calls)
			}
		})
	}
}

// TestNavigationIsFromThePhone: the driver gets the road and its turns from the position in the
// request, without the one location knows; nobody else does, and there is none between the legs.
func TestNavigationIsFromThePhone(t *testing.T) {
	s, _, clk := newService()
	roads := &fakeRoutes{}
	s.Routes = roads // no Positions: navigation does not need them
	ctx := context.Background()
	tr, err := s.CreateTrip(ctx, CreateTrip{RequestID: "k", RiderID: "r1", QuoteID: "q1", PaymentMethod: "CASH"})
	if err != nil {
		t.Fatal(err)
	}
	phone := Car{At: domain.LatLng{LatE7: 31_700_000, LngE7: 1_016_900_000}, SpeedDmps: 80, AccuracyM: 9}
	refused := func(user string) {
		t.Helper()
		if l, err := s.Navigation(ctx, tr.ID, user, phone); l != nil || apperr.ReasonOf(err) != domain.ReasonTripNotFound {
			t.Fatalf("%q got %+v %v", user, l, err)
		}
	}
	want := func(leg string, to domain.LatLng) {
		t.Helper()
		roads.calls = 0
		l, err := s.Navigation(ctx, tr.ID, "d1", phone)
		switch {
		case err != nil:
			t.Fatal(err)
		case leg == "" && (l != nil || roads.calls != 0):
			t.Fatalf("a road %+v, maps asked %d times", l, roads.calls)
		case leg != "" && (l == nil || l.Leg != leg || len(l.Turns) != 1 || !l.PositionAt.Equal(clk.Now()) || roads.car != phone || roads.to != to):
			t.Fatalf("%+v from %+v to %v", l, roads.car, roads.to)
		}
	}
	refused("") // no driver yet
	step := func(_ *domain.Trip, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	step(s.AssignDriver(ctx, tr.ID, 1, "o1", "d1", "v1", 300))
	refused("r1") // the rider has the live route, not the turns
	refused("d2")
	want(LegToPickup, tr.Quote.Pickup)
	step(s.MarkArrived(ctx, tr.ID, "d1"))
	want("", domain.LatLng{})
	step(s.StartTrip(ctx, tr.ID, "d1"))
	want(LegToDropoff, tr.Quote.Dropoff)
	roads.none = true
	if l, err := s.Navigation(ctx, tr.ID, "d1", phone); l != nil || err != nil {
		t.Fatalf("no road: %+v %v", l, err)
	}
	roads.none, roads.err = false, apperr.New(apperr.Unavailable, "", "down")
	if l, err := s.Navigation(ctx, tr.ID, "d1", phone); l != nil || err != nil {
		t.Fatalf("maps down: %+v %v", l, err)
	}
}
