package app

import (
	"context"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/golang-jwt/jwt/v5"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/services/trip/internal/domain"
)

// completed books a card trip and drives it to COMPLETED_PENDING_FARE, with waitFor of
// waiting between arrival and start.
func completed(t *testing.T, s *Service, clk interface{ Advance(time.Duration) }, waitFor time.Duration) *domain.Trip {
	t.Helper()
	ctx := context.Background()
	tr, err := s.CreateTrip(ctx, CreateTrip{RequestID: "k", RiderID: "r1", QuoteID: "q1", PaymentMethod: "CARD"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AssignDriver(ctx, tr.ID, 1, "o1", "d1", "v1", 300); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkArrived(ctx, tr.ID, "d1"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(waitFor)
	if _, err := s.StartTrip(ctx, tr.ID, "d1"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(10 * time.Minute)
	got, err := s.CompleteTrip(ctx, tr.ID, "d1", 7, domain.LatLng{})
	if err != nil || got.State != domain.CompletedPendingFare {
		t.Fatalf("complete: %v %+v", err, got)
	}
	return got
}

func fareEvents(st *memStore) []*tripv1.FareFinalized {
	var out []*tripv1.FareFinalized
	for _, e := range st.st.events {
		if f, ok := e.Payload.(*tripv1.FareFinalized); ok {
			out = append(out, f)
		}
	}
	return out
}

func TestFinalizeFareSettlesOnceWithWaiting(t *testing.T) {
	s, st, clk := newService()
	ctx := context.Background()
	tr := completed(t, s, clk, 5*time.Minute) // 2 billable minutes after the 3-minute grace
	for range 2 {                             // a redelivered TripCompleted changes nothing
		if err := s.FinalizeFare(ctx, tr.ID); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := s.GetTrip(ctx, tr.ID)
	if got.State != domain.Completed || got.FinalFareSen != 1860 || len(got.FinalFare) == 0 {
		t.Fatalf("trip %s fare %d", got.State, got.FinalFareSen)
	}
	var b pricingv1.FareBreakdown
	if err := proto.Unmarshal(got.FinalFare, &b); err != nil || b.GetRider().GetWaitingMinor() != 60 {
		t.Fatalf("stored breakdown %v %v", &b, err)
	}
	// The inputs are kept for a refund's fare review, which a user's token cannot read.
	if got.FareSource != domain.FareSourcePriced || got.FareWaitingS != 120 {
		t.Fatalf("fare inputs %s %d", got.FareSource, got.FareWaitingS)
	}
	if in, err := s.GetFareInputs(ctx, tr.ID); err != nil || in.ID != tr.ID {
		t.Fatalf("fare inputs: %v", err)
	}
	user := authn.WithClaims(ctx, &authn.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: tr.RiderID}, Role: "RIDER"})
	if _, err := s.GetFareInputs(user, tr.ID); apperr.KindOf(err) != apperr.NotFound {
		t.Fatalf("a rider read the fare inputs: %v", err)
	}
	evs := fareEvents(st)
	if len(evs) != 1 {
		t.Fatalf("%d FareFinalized events", len(evs))
	}
	f := evs[0]
	d := f.GetBreakdown().GetDriver()
	if f.RiderTotalMinor != 1860 || f.PaymentMethod != "CARD" || f.City != "KUL" || f.DriverId != "d1" ||
		d.GetFareMinor() != 1800 || d.GetWaitingMinor() != 60 || d.GetCommissionMinor() != 360 || f.DriverNetMinor != 1500 {
		t.Fatalf("event %v", f)
	}
}

func TestSweeperFallsBackAfterPendingMax(t *testing.T) {
	s, st, clk := newService()
	ctx := context.Background()
	down := true
	s.Fares = fakeFares{down: &down}
	tr := completed(t, s, clk, time.Minute) // inside the grace: no waiting
	if err := s.FinalizeFare(ctx, tr.ID); err == nil {
		t.Fatal("finalised while pricing is down")
	}
	if n, err := s.SweepPendingFares(ctx); err != nil || n != 0 {
		t.Fatalf("swept a fresh trip: %d %v", n, err)
	}
	clk.Advance(s.Params.FarePendingMax + time.Second)
	if n, err := s.SweepPendingFares(ctx); err != nil || n != 1 {
		t.Fatalf("sweep: %d %v", n, err)
	}
	got, _ := s.GetTrip(ctx, tr.ID)
	evs := fareEvents(st)
	if got.State != domain.Completed || got.FinalFareSen != 1800 || len(evs) != 1 || got.FareSource != domain.FareSourceFallback ||
		!slices.Contains(evs[0].Flags, domain.FlagFareFallback) || !slices.Contains(got.ReviewFlags, domain.FlagFareFallback) {
		t.Fatalf("fallback %+v %v", got, evs)
	}
	// Pricing answers late: the fare already stands.
	down = false
	if err := s.FinalizeFare(ctx, tr.ID); err != nil || len(fareEvents(st)) != 1 {
		t.Fatalf("late finalise: %v", err)
	}
}

func TestRiderOutstandingBlocksBooking(t *testing.T) {
	s, _, _ := newService()
	ctx := context.Background()
	if err := s.RiderOutstanding(ctx, "r1", true, 1860); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTrip(ctx, CreateTrip{RequestID: "k", RiderID: "r1", QuoteID: "q1", PaymentMethod: "CARD"}); err == nil {
		t.Fatal("blocked rider booked")
	}
	if err := s.RiderOutstanding(ctx, "r1", false, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTrip(ctx, CreateTrip{RequestID: "k2", RiderID: "r1", QuoteID: "q2", PaymentMethod: "CARD"}); err != nil {
		t.Fatalf("unblocked rider: %v", err)
	}
}

// A quote pricing refuses is settled at the upfront fare at once, flagged for review.
func TestRefusedQuoteFallsBackAtOnce(t *testing.T) {
	s, st, clk := newService()
	s.Fares = fakeFares{refuse: true}
	tr := completed(t, s, clk, 0)
	if err := s.FinalizeFare(context.Background(), tr.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetTrip(context.Background(), tr.ID)
	evs := fareEvents(st)
	if got.State != domain.Completed || got.FinalFareSen != 1800 || len(evs) != 1 ||
		!slices.Contains(evs[0].GetBreakdown().GetFlags(), domain.FlagFareFallback) {
		t.Fatalf("trip %s fare %d, %d events", got.State, got.FinalFareSen, len(evs))
	}
}

// A snapshot nothing can price is flagged for ops once and then left out of the sweep.
func TestUnpriceableTripIsParkedForOps(t *testing.T) {
	s, st, clk := newService()
	ctx := context.Background()
	s.Fares = fakeFares{refuse: true}
	tr := completed(t, s, clk, 0)
	st.mu.Lock()
	bad := st.st.trips[tr.ID]
	bad.Quote.Snapshot = []byte{0xff, 0xff}
	st.st.trips[tr.ID] = bad
	st.mu.Unlock()

	if err := s.FinalizeFare(ctx, tr.ID); err != nil {
		t.Fatal(err)
	}
	clk.Advance(s.Params.FarePendingMax + time.Second)
	if n, err := s.SweepPendingFares(ctx); err != nil || n != 0 {
		t.Fatalf("sweep: %d %v", n, err)
	}
	got, _ := s.GetTrip(ctx, tr.ID)
	if got.State != domain.CompletedPendingFare || !got.Flagged(domain.FlagFareUnpriced) || len(fareEvents(st)) != 0 {
		t.Fatalf("%s %v", got.State, got.ReviewFlags)
	}
	if ids, _ := st.PendingFares(ctx, clk.Now(), 10); len(ids) != 0 {
		t.Fatalf("still swept: %v", ids)
	}
}

// fakeActuals answers Actuals with a or err and records what it was asked.
type fakeActuals struct {
	a        *pricingv1.Actuals
	err      error
	finalSeq int64
	started  time.Time
}

func (f *fakeActuals) Actuals(_ context.Context, _ string, finalSeq int64, startedAt time.Time) (*pricingv1.Actuals, error) {
	f.finalSeq, f.started = finalSeq, startedAt
	return f.a, f.err
}

// The matched trace goes to pricing; a matching pool that is down is retried, and any
// other failure finalises without actuals (the upfront fare).
func TestFareUsesTheMatchedTrace(t *testing.T) {
	ctx := context.Background()
	matched := &pricingv1.Actuals{MatchedDistanceM: 4200, MatchedDurationS: 600, MatchConfidence: 0.95, TileVersion: "t1"}
	for _, c := range []struct {
		name    string
		err     error
		wantErr bool
		want    *pricingv1.Actuals
	}{
		{"matched", nil, false, matched},
		{"maps down", apperr.New(apperr.Unavailable, "", "maps down"), true, nil},
		{"location refused", apperr.New(apperr.Internal, "", "bad trace"), false, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, clk := newService()
			var sent []*pricingv1.Actuals
			s.Fares = fakeFares{sent: &sent}
			act := &fakeActuals{a: matched, err: c.err}
			if c.err != nil {
				act.a = nil
			}
			s.Actuals = act
			tr := completed(t, s, clk, 0)
			cur, _ := s.GetTrip(ctx, tr.ID)
			err := s.FinalizeFare(ctx, tr.ID)
			if (err != nil) != c.wantErr {
				t.Fatal(err)
			}
			if act.finalSeq != cur.FinalSeq || !act.started.Equal(cur.StartedAt) || cur.StartedAt.IsZero() {
				t.Fatalf("asked for seq %d from %v, trip has %d from %v", act.finalSeq, act.started, cur.FinalSeq, cur.StartedAt)
			}
			got, _ := s.GetTrip(ctx, tr.ID)
			if c.wantErr {
				if len(sent) != 0 || got.State != domain.CompletedPendingFare {
					t.Fatalf("priced while maps was down: %s, %d calls", got.State, len(sent))
				}
				return
			}
			if len(sent) != 1 || sent[0] != c.want || got.State != domain.Completed {
				t.Fatalf("sent %v, want %v; %s", sent, c.want, got.State)
			}
		})
	}
}

// A user sees only a trip they ride or drive (conventions §5.1).
func TestGetTripAsASecondUser(t *testing.T) {
	s, _, clk := newService()
	tr := completed(t, s, clk, 0)
	as := func(sub string) context.Context {
		return authn.WithClaims(context.Background(), &authn.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: sub}})
	}
	for _, who := range []string{tr.RiderID, tr.DriverID} {
		if _, err := s.GetTrip(as(who), tr.ID); err != nil {
			t.Fatalf("%s on the trip: %v", who, err)
		}
	}
	if _, err := s.GetTrip(as("someone-else"), tr.ID); apperr.ReasonOf(err) != domain.ReasonTripNotFound {
		t.Fatalf("second user: %v", err)
	}
	if _, err := s.GetTrip(context.Background(), tr.ID); err != nil {
		t.Fatalf("service call: %v", err)
	}
}

func TestPlannedRoute(t *testing.T) {
	q, _ := proto.Marshal(&pricingv1.Quote{QuoteId: "q1", Route: &pricingv1.RouteSummary{Polyline: "abc"}})
	sq, _ := proto.Marshal(&pricingv1.SignedQuote{Quote: q})
	if got := PlannedRoute(sq); got != "abc" {
		t.Fatalf("route %q", got)
	}
	if got := PlannedRoute([]byte("not a quote")); got != "" {
		t.Fatalf("garbage gave %q", got)
	}
}
