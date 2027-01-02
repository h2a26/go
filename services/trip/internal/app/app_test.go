package app

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"pgregory.net/rapid"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/services/trip/internal/domain"
)

var t0 = time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)

type fakeQuotes struct {
	clk     clock.Clock
	expired *bool // set: every claim fails QUOTE_EXPIRED
}

func (f fakeQuotes) Claim(_ context.Context, quoteID, riderID, _ string, _ []byte) (domain.Quote, error) {
	if f.expired != nil && *f.expired {
		return domain.Quote{}, apperr.New(apperr.FailedPrecondition, domain.ReasonQuoteExpired, "quote expired")
	}
	return domain.Quote{ID: quoteID, RiderID: riderID, City: "KUL", Tier: "car", RegionID: 2,
		Pickup: domain.LatLng{LatE7: 31_578_000, LngE7: 1_017_119_000}, Dropoff: domain.LatLng{LatE7: 31_340_000, LngE7: 1_016_860_000},
		FareSen: 1800, ExpiresAt: f.clk.Now().Add(time.Minute), Snapshot: snapshot(quoteID)}, nil
}

// snapshot is a stored quote: RM 18 of base, distance and time.
func snapshot(quoteID string) []byte {
	q, _ := proto.Marshal(&pricingv1.Quote{QuoteId: quoteID, TotalMinor: 1800, ParamsVersion: "p1",
		Fare: &pricingv1.FareLines{BaseMinor: 300, DistanceMinor: 1050, TimeMinor: 450}})
	b, _ := proto.Marshal(&pricingv1.SignedQuote{Quote: q})
	return b
}

var testSchedule = FeeSchedule{CancellationFeeSen: 500, NoShowFeeSen: 600, WaitingPerMinSen: 30, CommissionBP: 2000}

type fakeFees struct{}

func (fakeFees) Schedule(context.Context, domain.Quote) (FeeSchedule, error) {
	return testSchedule, nil
}

// fakeFares finalises like pricing without a trace, fails while down is set, or refuses
// every quote when refuse is set.
type fakeFares struct {
	down   *bool
	refuse bool
	sent   *[]*pricingv1.Actuals // records the actuals of each call, when set
}

func (f fakeFares) Finalize(_ context.Context, snap []byte, waiting time.Duration, a *pricingv1.Actuals) (*pricingv1.FareBreakdown, error) {
	if f.sent != nil {
		*f.sent = append(*f.sent, a)
	}
	if f.down != nil && *f.down {
		return nil, apperr.New(apperr.Unavailable, "", "pricing down")
	}
	if f.refuse {
		return nil, apperr.New(apperr.FailedPrecondition, "QUOTE_INVALID", "quote does not verify")
	}
	b, err := Fallback(snap, waiting, testSchedule)
	if err == nil {
		b.Flags = []string{"LOW_MATCH_CONFIDENCE"}
	}
	return b, err
}

func newService() (*Service, *memStore, *clock.Fake) {
	clk := clock.NewFake(t0)
	st := newMemStore()
	return New(Deps{Store: st, Quotes: fakeQuotes{clk: clk}, Fees: fakeFees{}, Fares: fakeFares{}, Clock: clk, Params: domain.DefaultParams()}), st, clk
}

// TestInvariantsUnderRandomOperations is the trip TSD §11 property test: random
// interleavings of create, assign, arrive, start, complete, every kind of cancel,
// re-dispatch and no-driver-found, with retries, stale rounds and wrong users, never
// break one-driver-one-trip or one-active-trip-per-rider, and the uniqueness tables
// always agree with the trips.
func TestInvariantsUnderRandomOperations(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s, st, clk := newService()
		ctx := context.Background()
		riders := []string{"r1", "r2", "r3"}
		drivers := []string{"d1", "d2", "d3"}
		var trips []string
		pickTrip := func() string {
			if len(trips) == 0 {
				return "none"
			}
			return rapid.SampledFrom(trips).Draw(rt, "trip")
		}
		for i := range rapid.IntRange(1, 60).Draw(rt, "steps") {
			clk.Advance(time.Duration(rapid.IntRange(0, 400).Draw(rt, "advance_s")) * time.Second)
			var err error
			switch rapid.IntRange(0, 7).Draw(rt, "cmd") {
			case 0:
				r := rapid.SampledFrom(riders).Draw(rt, "rider")
				var tr *domain.Trip
				tr, err = s.CreateTrip(ctx, CreateTrip{RequestID: rapid.SampledFrom([]string{"a", "b", fmt.Sprint(i)}).Draw(rt, "req"),
					RiderID: r, QuoteID: fmt.Sprint("q", i), PaymentMethod: "CASH"})
				if err == nil {
					trips = append(trips, tr.ID)
				}
			case 1:
				id := pickTrip()
				round := 1
				if cur, e := st.Trip(ctx, id); e == nil {
					round = cur.SearchRound - rapid.IntRange(0, 1).Draw(rt, "stale")
				}
				_, err = s.AssignDriver(ctx, id, round, "o", rapid.SampledFrom(drivers).Draw(rt, "driver"), "v", 300)
			case 2:
				_, err = s.MarkArrived(ctx, pickTrip(), rapid.SampledFrom(drivers).Draw(rt, "driver"))
			case 3:
				_, err = s.StartTrip(ctx, pickTrip(), rapid.SampledFrom(drivers).Draw(rt, "driver"))
			case 4:
				_, err = s.CompleteTrip(ctx, pickTrip(), rapid.SampledFrom(drivers).Draw(rt, "driver"), 7, domain.LatLng{})
			case 5:
				actor := rapid.SampledFrom([]string{domain.ActorRider, domain.ActorDriver, domain.ActorOps}).Draw(rt, "actor")
				user := rapid.SampledFrom(append(riders, drivers...)).Draw(rt, "user")
				reason := rapid.SampledFrom([]string{domain.ReasonNoShow, domain.ReasonDriverAsked, "other"}).Draw(rt, "reason")
				_, err = s.CancelTrip(ctx, pickTrip(), actor, user, reason, nil)
			case 6:
				id := pickTrip()
				if cur, e := st.Trip(ctx, id); e == nil {
					err = s.NoDriverFound(ctx, id, cur.SearchRound-rapid.IntRange(0, 1).Draw(rt, "stale"))
				}
			case 7:
				// a retried AssignDriver for the trip's current driver and round must succeed again
				if id := pickTrip(); id != "none" {
					cur, _ := st.Trip(ctx, id)
					if cur.DriverID != "" && cur.State.HoldsDriver() {
						if _, err := s.AssignDriver(ctx, id, cur.SearchRound, "o", cur.DriverID, "v", 300); err != nil {
							rt.Fatalf("retried assignment refused: %v", err)
						}
					}
				}
			}
			if err != nil && apperr.KindOf(err) == apperr.Internal {
				rt.Fatalf("internal error: %v", err)
			}
			checkInvariants(rt, st)
		}
	})
}

func checkInvariants(rt *rapid.T, st *memStore) {
	st.mu.Lock()
	defer st.mu.Unlock()
	busyDriver, busyRider := map[string]string{}, map[string]string{}
	for _, tr := range st.st.trips {
		if tr.State.HoldsDriver() {
			if prev, ok := busyDriver[tr.DriverID]; ok {
				rt.Fatalf("driver %s on %s and %s", tr.DriverID, prev, tr.ID)
			}
			busyDriver[tr.DriverID] = tr.ID
		}
		if tr.State.HoldsRider() {
			if prev, ok := busyRider[tr.RiderID]; ok {
				rt.Fatalf("rider %s has %s and %s active", tr.RiderID, prev, tr.ID)
			}
			busyRider[tr.RiderID] = tr.ID
		}
	}
	if fmt.Sprint(busyDriver) != fmt.Sprint(st.st.drivers) {
		rt.Fatalf("driver_active_assignment %v, trips say %v", st.st.drivers, busyDriver)
	}
	if fmt.Sprint(busyRider) != fmt.Sprint(st.st.riders) {
		rt.Fatalf("rider_active_trip %v, trips say %v", st.st.riders, busyRider)
	}
}

func TestCreateTripIsIdempotent(t *testing.T) {
	s, st, _ := newService()
	ctx := context.Background()
	a, err := s.CreateTrip(ctx, CreateTrip{RequestID: "k", RiderID: "r1", QuoteID: "q1", PaymentMethod: "CASH"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateTrip(ctx, CreateTrip{RequestID: "k", RiderID: "r1", QuoteID: "q1", PaymentMethod: "CASH"})
	if err != nil || b.ID != a.ID || len(st.st.trips) != 1 {
		t.Fatalf("retry made %d trips: %v", len(st.st.trips), err)
	}
	// The retry comes after the quote expired: still the same trip, pricing is not asked again.
	expired := true
	s.Quotes = fakeQuotes{clk: clock.NewFake(t0), expired: &expired}
	if c, err := s.CreateTrip(ctx, CreateTrip{RequestID: "k", RiderID: "r1", QuoteID: "q1", PaymentMethod: "CASH"}); err != nil || c.ID != a.ID {
		t.Fatalf("retry after expiry: %v", err)
	}
	expired = false
	if _, err := s.CreateTrip(ctx, CreateTrip{RequestID: "k2", RiderID: "r1", QuoteID: "q2", PaymentMethod: "CASH"}); apperr.ReasonOf(err) != domain.ReasonActiveTripExists {
		t.Fatalf("second active trip: %v", err)
	}
	// TripRequested, JobRequested (explicit partition = region) and a TripUpdated to the rider.
	var job *dispatchv1.JobRequested
	var updates int
	for _, e := range st.st.events {
		switch p := e.Payload.(type) {
		case *dispatchv1.JobRequested:
			job = p
			if e.Partition == nil || *e.Partition != 2 {
				t.Fatalf("job partition %v", e.Partition)
			}
		case *devicev1.OutboundMessage:
			updates++
		}
	}
	if job == nil || job.SearchRound != 1 || updates != 1 || len(st.st.events) != 3 {
		t.Fatalf("events %v", st.st.events)
	}
}

func TestDriverCancelRedispatchesWithPriority(t *testing.T) {
	s, st, clk := newService()
	ctx := context.Background()
	tr, _ := s.CreateTrip(ctx, CreateTrip{RequestID: "k", RiderID: "r1", QuoteID: "q1", PaymentMethod: "CASH"})
	if _, err := s.AssignDriver(ctx, tr.ID, 1, "o1", "d1", "v1", 300); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Minute)
	n := len(st.st.events)
	got, err := s.CancelTrip(ctx, tr.ID, domain.ActorDriver, "d1", "flat tyre", nil)
	if err != nil || got.State != domain.Searching || got.SearchRound != 2 {
		t.Fatalf("%v %+v", err, got)
	}
	left, ok := st.st.events[n].Payload.(*tripv1.DriverUnassigned)
	if !ok || left.DriverId != "d1" || left.TripId != tr.ID || left.RiderId != "r1" || left.SearchRound != 1 || left.Reason != "flat tyre" ||
		left.Version != uint64(got.Version) || left.AtMs != clk.Now().UnixMilli() {
		t.Fatalf("first event %v, want DriverUnassigned for d1 in round 1", st.st.events[n].Payload)
	}
	if ev := st.st.events[n]; ev.Topic != TopicLifecycle || ev.Key != tr.ID {
		t.Fatalf("DriverUnassigned on %s with key %s", ev.Topic, ev.Key)
	}
	job, ok := st.st.events[n+1].Payload.(*dispatchv1.JobRequested)
	if !ok || !job.Priority || job.SearchRound != 2 || len(job.ExcludedDriverIds) != 1 || job.ExcludedDriverIds[0] != "d1" {
		t.Fatalf("re-dispatch %v", st.st.events[n+1].Payload)
	}
	if a, _ := s.GetActiveAssignment(ctx, "d1"); a != "" {
		t.Fatal("driver still held after cancelling")
	}
	if _, err := s.AssignDriver(ctx, tr.ID, 1, "o1", "d2", "v2", 300); apperr.ReasonOf(err) != domain.ReasonStaleSearchRound {
		t.Fatalf("stale offer accepted: %v", err)
	}
}

func TestCancelPreviewWritesNothing(t *testing.T) {
	s, st, clk := newService()
	ctx := context.Background()
	tr, _ := s.CreateTrip(ctx, CreateTrip{RequestID: "k", RiderID: "r1", QuoteID: "q1", PaymentMethod: "CASH"})
	if p, err := s.CancelPreview(ctx, tr.ID, "r1"); err != nil || p.FeeSen != 0 || !p.FreeUntil.IsZero() || p.FreeReasons != nil {
		t.Fatalf("searching: %+v %v", p, err)
	}
	if _, err := s.CancelPreview(ctx, tr.ID, "r2"); apperr.KindOf(err) != apperr.NotFound {
		t.Fatalf("other rider: %v", err)
	}
	if _, err := s.AssignDriver(ctx, tr.ID, 1, "o1", "d1", "v1", 300); err != nil {
		t.Fatal(err)
	}
	p, err := s.CancelPreview(ctx, tr.ID, "r1")
	if err != nil || p.FeeSen != 0 || !p.FreeUntil.Equal(clk.Now().Add(s.Params.FreeCancelWindow)) {
		t.Fatalf("free window: %+v %v", p, err)
	}
	clk.Advance(3 * time.Minute)
	n := len(st.st.events)
	if p, err = s.CancelPreview(ctx, tr.ID, "r1"); err != nil || p.FeeSen != 500 || !p.FreeUntil.IsZero() ||
		!slices.Equal(p.FreeReasons, []string{domain.ReasonDriverAsked}) {
		t.Fatalf("after window: %+v %v", p, err)
	}
	got, _ := s.GetTrip(ctx, tr.ID)
	if got.State != domain.DriverAssigned || got.CancelFeeSen != 0 || len(st.st.events) != n {
		t.Fatalf("preview changed the trip: %+v", got)
	}
	if c, err := s.CancelTrip(ctx, tr.ID, domain.ActorRider, "r1", "changed plans", &p.FeeSen); err != nil || c.CancelFeeSen != p.FeeSen {
		t.Fatalf("cancel charged %d, preview said %d (%v)", c.CancelFeeSen, p.FeeSen, err)
	}
}

// A search that ends without a driver gives everything held for it back: payments and
// pricing follow TripCancelled, so it is published for it too.
func TestNoDriverFoundTellsTheOthers(t *testing.T) {
	s, st, _ := newService()
	ctx := context.Background()
	tr, err := s.CreateTrip(ctx, CreateTrip{RequestID: "a", RiderID: "r1", QuoteID: "q1", PaymentMethod: "pm-1"})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // redelivery tells it once
		if err := s.NoDriverFound(ctx, tr.ID, 1); err != nil {
			t.Fatal(err)
		}
	}
	got := cancelled(st)
	if len(got) != 1 || got[0].GetFinalState() != "NO_DRIVER_FOUND" || got[0].GetFeeSen() != 0 || got[0].GetPaymentMethod() != "pm-1" ||
		got[0].GetActor() != domain.ActorSystem {
		t.Fatalf("TripCancelled: %v", got)
	}
}

func cancelled(st *memStore) (out []*tripv1.TripCancelled) {
	for _, e := range st.st.events {
		if c, ok := e.Payload.(*tripv1.TripCancelled); ok {
			out = append(out, c)
		}
	}
	return out
}

// Dispatch lost the job: the search ends all the same, after twice TRP-P-06, and the
// rider can book again.
func TestALostSearchEnds(t *testing.T) {
	s, st, clk := newService()
	ctx := context.Background()
	tr, err := s.CreateTrip(ctx, CreateTrip{RequestID: "a", RiderID: "r1", QuoteID: "q1", PaymentMethod: "CASH"})
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(5 * time.Minute)
	if n, err := s.SweepLostSearches(ctx); err != nil || n != 0 {
		t.Fatalf("swept a search dispatch may still end: %d %v", n, err)
	}
	clk.Advance(2 * time.Minute)
	if n, err := s.SweepLostSearches(ctx); err != nil || n != 1 {
		t.Fatalf("sweep: %d %v", n, err)
	}
	if cur, _ := st.Trip(ctx, tr.ID); cur.State != domain.NoDriverFound || len(cancelled(st)) != 1 {
		t.Fatalf("%+v, %d events", cur, len(cancelled(st)))
	}
	if _, err := s.CreateTrip(ctx, CreateTrip{RequestID: "b", RiderID: "r1", QuoteID: "q2", PaymentMethod: "CASH"}); err != nil {
		t.Fatalf("the rider cannot book again: %v", err)
	}
}

// standing is a car that is where the test puts it.
type standing struct {
	car Car
	at  time.Time
}

func (p *standing) Position(context.Context, string) (Car, time.Time, error) { return p.car, p.at, nil }

// The place is checked for the trip's own driver, once: a retry after the arrival was
// recorded succeeds wherever the car is by then, and another driver learns nothing.
func TestArrivalIsCheckedOnce(t *testing.T) {
	s, _, clk := newService()
	ctx := context.Background()
	tr, err := s.CreateTrip(ctx, CreateTrip{RequestID: "a", RiderID: "r1", QuoteID: "q1", PaymentMethod: "CASH"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AssignDriver(ctx, tr.ID, 1, "o", "d1", "v", 300); err != nil {
		t.Fatal(err)
	}
	far := domain.LatLng{LatE7: tr.Quote.Pickup.LatE7 + 1_000_000, LngE7: tr.Quote.Pickup.LngE7}
	pos := &standing{Car{At: far}, clk.Now()}
	s.Positions = pos
	if _, err := s.MarkArrived(ctx, tr.ID, "d1"); apperr.ReasonOf(err) != domain.ReasonNotAtPickup {
		t.Fatalf("arrived from far away: %v", err)
	}
	if _, err := s.MarkArrived(ctx, tr.ID, "d2"); apperr.ReasonOf(err) != domain.ReasonTripNotFound {
		t.Fatalf("another driver: %v", err)
	}
	pos.car.At = tr.Quote.Pickup
	if _, err := s.MarkArrived(ctx, tr.ID, "d1"); err != nil {
		t.Fatal(err)
	}
	pos.car.At = far
	if _, err := s.MarkArrived(ctx, tr.ID, "d1"); err != nil {
		t.Fatalf("a retry after the arrival: %v", err)
	}
}
