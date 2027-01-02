package postgres_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/pgdb/pgtest"
	"github.com/h2a26/go/services/trip/internal/adapters/devpricing"
	"github.com/h2a26/go/services/trip/internal/adapters/postgres"
	"github.com/h2a26/go/services/trip/internal/app"
	"github.com/h2a26/go/services/trip/internal/domain"
	"github.com/h2a26/go/services/trip/migrations"
)

func setup(t *testing.T) (*app.Service, *pgxpool.Pool) {
	pool := pgtest.Pool(t, migrations.FS)
	p := devpricing.Pricing{Clock: clock.System{}, Regions: 6}
	return app.New(app.Deps{Store: postgres.Store{Pool: pool}, Quotes: p, Fees: p, Fares: p, Params: domain.DefaultParams()}), pool
}

func book(t *testing.T, svc *app.Service) *domain.Trip {
	t.Helper()
	tr, err := svc.CreateTrip(context.Background(), app.CreateTrip{RequestID: uuid.NewString(), RiderID: uuid.NewString(),
		QuoteID: uuid.NewString(), PaymentMethod: "CASH"})
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func count(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// parallel runs n calls at once and returns their errors.
func parallel(n int, fn func(i int) error) []error {
	errs := make([]error, n)
	var start, wg sync.WaitGroup
	start.Add(1)
	for i := range n {
		wg.Go(func() { start.Wait(); errs[i] = fn(i) })
	}
	start.Done()
	wg.Wait()
	return errs
}

// Trip TSD §11: 100 parallel AssignDriver for one trip, each from a different driver →
// exactly one success; the rest see the trip is no longer SEARCHING.
func TestHundredDriversRaceForOneTrip(t *testing.T) {
	svc, pool := setup(t)
	tr := book(t, svc)
	errs := parallel(100, func(int) error {
		_, err := svc.AssignDriver(context.Background(), tr.ID, 1, uuid.NewString(), uuid.NewString(), uuid.NewString(), 300)
		return err
	})
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case apperr.ReasonOf(err) != domain.ReasonIllegalTransition:
			t.Fatalf("unexpected refusal: %v", err)
		}
	}
	if ok != 1 || count(t, pool, "SELECT count(*) FROM driver_active_assignment") != 1 ||
		count(t, pool, "SELECT count(*) FROM outbox WHERE ce_type = 'rh.trip.v1.DriverAssigned'") != 1 {
		t.Fatalf("%d successes", ok)
	}
}

// Trip TSD §11: one driver accepting 50 trips at once → exactly one assignment.
func TestOneDriverRacesFiftyTrips(t *testing.T) {
	svc, pool := setup(t)
	trips := make([]*domain.Trip, 50)
	for i := range trips {
		trips[i] = book(t, svc)
	}
	driver, vehicle := uuid.NewString(), uuid.NewString()
	errs := parallel(50, func(i int) error {
		_, err := svc.AssignDriver(context.Background(), trips[i].ID, 1, uuid.NewString(), driver, vehicle, 300)
		return err
	})
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case apperr.ReasonOf(err) != domain.ReasonDriverAlreadyAssigned:
			t.Fatalf("unexpected refusal: %v", err)
		}
	}
	if ok != 1 || count(t, pool, "SELECT count(*) FROM trips WHERE driver_id = $1", driver) != 1 {
		t.Fatalf("%d successes", ok)
	}
	// The losers rolled back completely: still SEARCHING, version 1, nothing published.
	if n := count(t, pool, "SELECT count(*) FROM trips WHERE state = 'SEARCHING' AND version = 1"); n != 49 {
		t.Fatalf("%d untouched trips, want 49", n)
	}
}

// A client retrying CreateTrip with one request_id, all at once, books one trip.
func TestCreateTripRetriesBookOnce(t *testing.T) {
	svc, pool := setup(t)
	req := app.CreateTrip{RequestID: uuid.NewString(), RiderID: uuid.NewString(), QuoteID: uuid.NewString(), PaymentMethod: "CASH"}
	ids := make([]string, 20)
	errs := parallel(20, func(i int) error {
		tr, err := svc.CreateTrip(context.Background(), req)
		if err == nil {
			ids[i] = tr.ID
		}
		return err
	})
	for i, err := range errs {
		if err != nil || ids[i] != ids[0] {
			t.Fatalf("call %d: %v (%s vs %s)", i, err, ids[i], ids[0])
		}
	}
	if count(t, pool, "SELECT count(*) FROM trips") != 1 {
		t.Fatal("retries booked more than one trip")
	}
	// Response serves the finished request only for the same request and key.
	st := postgres.Store{Pool: pool}
	ctx := context.Background()
	var hash []byte
	key := req.RiderID + ":" + req.RequestID
	if err := pool.QueryRow(ctx, "SELECT request_hash FROM idempotency_keys WHERE scope = 'CreateTrip' AND key = $1", key).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if got, done, err := st.Response(ctx, "CreateTrip", key, hash); err != nil || !done || string(got) != ids[0] {
		t.Fatalf("finished request: %q %v %v", got, done, err)
	}
	if _, done, err := st.Response(ctx, "CreateTrip", key, []byte("other")); err != nil || done {
		t.Fatalf("other request under the key: %v %v", done, err)
	}
	if _, done, err := st.Response(ctx, "CreateTrip", "nobody:none", hash); err != nil || done {
		t.Fatalf("unknown key: %v %v", done, err)
	}
}

// The full booking path persists every step, frees the driver and the rider at
// completion, and keeps a gap-free timeline.
func TestBookingPath(t *testing.T) {
	svc, pool := setup(t)
	ctx := context.Background()
	tr := book(t, svc)
	driver, vehicle := uuid.NewString(), uuid.NewString()
	steps := []func() error{
		func() error { _, err := svc.AssignDriver(ctx, tr.ID, 1, "offer-1", driver, vehicle, 300); return err },
		func() error { _, err := svc.AssignDriver(ctx, tr.ID, 1, "offer-1", driver, vehicle, 300); return err }, // retry
		func() error { _, err := svc.MarkArrived(ctx, tr.ID, driver); return err },
		func() error { _, err := svc.StartTrip(ctx, tr.ID, driver); return err },
		func() error {
			_, err := svc.CompleteTrip(ctx, tr.ID, driver, 42, domain.LatLng{LatE7: 31_340_000, LngE7: 1_016_860_000})
			return err
		},
	}
	for i, s := range steps {
		if err := s(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	got, err := svc.GetTrip(ctx, tr.ID)
	if err != nil || got.State != domain.CompletedPendingFare || got.Version != 5 || got.FinalSeq != 42 ||
		len(got.ReviewFlags) != 1 || got.ReviewFlags[0] != domain.FlagArrivalUnverified || got.Code == "" || got.Quote.ID == "" {
		t.Fatalf("%v %+v", err, got)
	}
	if a, _ := svc.GetActiveAssignment(ctx, driver); a != "" {
		t.Fatal("driver still assigned after completion")
	}
	if n := count(t, pool, "SELECT count(*) FROM rider_active_trip"); n != 0 {
		t.Fatal("rider still active after completion")
	}
	if n := count(t, pool, "SELECT count(*) FROM trip_events WHERE trip_id = $1 AND seq BETWEEN 1 AND 5", tr.ID); n != 5 {
		t.Fatalf("timeline has %d of 5 entries", n)
	}
	// Lifecycle events in order on one key, then the device updates.
	rows, _ := pool.Query(ctx, "SELECT ce_type FROM outbox WHERE topic = 'trip.trip.lifecycle.v1' ORDER BY created_at, id")
	var types []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		types = append(types, s)
	}
	want := []string{"rh.trip.v1.TripRequested", "rh.trip.v1.DriverAssigned", "rh.trip.v1.DriverArrived",
		"rh.trip.v1.TripStarted", "rh.trip.v1.TripCompleted"}
	if len(types) != len(want) {
		t.Fatalf("lifecycle %v", types)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("lifecycle %v", types)
		}
	}
	if n := count(t, pool, "SELECT count(*) FROM outbox WHERE topic = 'dispatch.job.requested.v1' AND partition BETWEEN 0 AND 5"); n != 1 {
		t.Fatalf("%d JobRequested rows with a region partition", n)
	}
}

// places names every point; the zero value knows nothing.
type places struct{ p domain.Place }

func (f places) PlaceAt(context.Context, domain.LatLng) (domain.Place, error) { return f.p, nil }

// The note survives the store as one line, and a retry of the same booking is the same request (trip TSD §5.10).
func TestNoteIsStored(t *testing.T) {
	svc, _ := setup(t)
	ctx := context.Background()
	c := app.CreateTrip{RequestID: uuid.NewString(), RiderID: uuid.NewString(), QuoteID: uuid.NewString(), PaymentMethod: "CASH", Note: " By the guardhouse,\n blue shirt"}
	tr, err := svc.CreateTrip(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	again, err := svc.CreateTrip(ctx, c)
	if err != nil || again.ID != tr.ID || again.Note != "By the guardhouse, blue shirt" {
		t.Fatalf("%+v %v", again, err)
	}
	c.RequestID, c.RiderID, c.Note = uuid.NewString(), uuid.NewString(), strings.Repeat("a", domain.MaxNote+1)
	if _, err := svc.CreateTrip(ctx, c); apperr.KindOf(err) != apperr.Invalid {
		t.Fatalf("a long note: %v", err)
	}
}

// The names survive the store, and a later update of the trip keeps them (trip TSD §5.9).
func TestPlaceNamesAreStored(t *testing.T) {
	svc, _ := setup(t)
	ctx := context.Background()
	for _, want := range []domain.Place{{Name: "The Sphere", Street: "Jalan Kerinchi", Area: "Bangsar South", DistanceM: 80}, {Name: "KLCC"}, {Area: "Seputeh"}, {}} {
		svc.Places = places{want}
		tr, err := svc.CreateTrip(ctx, app.CreateTrip{RequestID: uuid.NewString(), RiderID: uuid.NewString(), QuoteID: uuid.NewString(), PaymentMethod: "CASH"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.AssignDriver(ctx, tr.ID, 1, uuid.NewString(), uuid.NewString(), uuid.NewString(), 240); err != nil {
			t.Fatal(err)
		}
		if got, err := svc.GetTrip(ctx, tr.ID); err != nil || got.PickupPlace != want || got.DropoffPlace != want {
			t.Fatalf("%+v %v", got, err)
		}
	}
}

// What the cancellation rules read survives the store: the promised pickup time, and how often
// a rider said the driver asked them (TRP-BR-04, TRP-P-09).
func TestCancelRulesReadTheStore(t *testing.T) {
	svc, pool := setup(t)
	ctx := context.Background()
	rider, driver := uuid.NewString(), uuid.NewString()
	for i, flags := range []int{1, 1, 1, 2} {
		tr, err := svc.CreateTrip(ctx, app.CreateTrip{RequestID: uuid.NewString(), RiderID: rider, QuoteID: uuid.NewString(), PaymentMethod: "CASH"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.AssignDriver(ctx, tr.ID, 1, uuid.NewString(), driver, uuid.NewString(), 240); err != nil {
			t.Fatal(err)
		}
		if got, err := svc.GetTrip(ctx, tr.ID); err != nil || got.PickupETAS != 240 {
			t.Fatalf("promised %d s, %v", got.PickupETAS, err)
		}
		got, err := svc.CancelTrip(ctx, tr.ID, domain.ActorRider, rider, domain.ReasonDriverAsked, nil)
		if err != nil || got.CancelFeeSen != 0 || len(got.ReviewFlags) != flags {
			t.Fatalf("claim %d: %v %+v", i+1, err, got)
		}
	}
	// A driver who leaves takes the promise along.
	tr := book(t, svc)
	_, _ = svc.AssignDriver(ctx, tr.ID, 1, uuid.NewString(), driver, uuid.NewString(), 240)
	if _, err := svc.CancelTrip(ctx, tr.ID, domain.ActorDriver, driver, "flat tyre", nil); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, "SELECT count(*) FROM trips WHERE id = $1 AND pickup_eta_s IS NULL", tr.ID); n != 1 {
		t.Fatal("the next driver starts with the old promise")
	}
}

// RID-BR-06: the list has the rides that took place or ended after a driver took them, newest first, page by page.
func TestTheRidersRides(t *testing.T) {
	svc, pool := setup(t)
	ctx := context.Background()
	home := domain.Place{Name: "The Sphere", Area: "Bangsar South", DistanceM: 80}
	svc.Places = places{home}
	rider, driver := uuid.NewString(), uuid.NewString()
	ride := func(rider, state string, taken bool) string {
		t.Helper()
		tr, err := svc.CreateTrip(ctx, app.CreateTrip{RequestID: uuid.NewString(), RiderID: rider, QuoteID: uuid.NewString(), PaymentMethod: "CASH"})
		if err != nil {
			t.Fatal(err)
		}
		// The states are set by hand: what is tested is which of them the list shows.
		if _, err := pool.Exec(ctx, `UPDATE trips SET state = $2::trip_state, driver_id = CASE WHEN $3 THEN $4::uuid END,
			final_fare_minor = CASE WHEN $2::trip_state = 'COMPLETED' THEN 1260 END, completed_at = CASE WHEN $2::trip_state = 'COMPLETED' THEN now() END
			WHERE id = $1`, tr.ID, state, taken, driver); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, "DELETE FROM rider_active_trip WHERE rider_id = $1", rider); err != nil {
			t.Fatal(err)
		}
		return tr.ID
	}
	var want []string
	for _, r := range []struct {
		state         string
		taken, listed bool
	}{
		{"COMPLETED", true, true}, {"NO_DRIVER_FOUND", false, false}, {"CANCELLED_BY_RIDER", false, false}, {"CANCELLED_BY_RIDER", true, true},
		{"NO_SHOW", true, true}, {"CANCELLED_BY_OPS", true, true}, {"CANCELLED_BY_OPS", false, false}, {"COMPLETED_PENDING_FARE", true, true},
		{"ON_TRIP", true, false}, {"SEARCHING", false, false},
	} {
		if id := ride(rider, r.state, r.taken); r.listed {
			want = append([]string{id}, want...)
		}
	}
	ride(uuid.NewString(), "COMPLETED", true) // another rider's

	var got []string
	before, pages := "", 0
	for {
		ts, next, err := svc.ListRiderTrips(ctx, rider, before, 2)
		if err != nil || len(ts) > 2 {
			t.Fatalf("%d rides, %v", len(ts), err)
		}
		pages++
		for _, r := range ts {
			got = append(got, r.ID)
			if r.DropoffPlace != home || r.EndedAt.IsZero() || (r.State == domain.Completed) != (r.FinalFareSen == 1260) {
				t.Fatalf("%+v", r)
			}
		}
		if before = next; next == "" {
			break
		}
	}
	if !slices.Equal(got, want) || pages != 3 {
		t.Fatalf("%d pages, rides %v, want %v", pages, got, want)
	}
	if ts, next, err := svc.ListRiderTrips(ctx, uuid.NewString(), "", 0); err != nil || len(ts) != 0 || next != "" {
		t.Fatalf("a new rider: %v %q %v", ts, next, err)
	}
}

// Trip TSD §5.3: CompleteTrip waits for the fare finalised from TripCompleted (here by
// another goroutine, as the consumer would), woken by NOTIFY trip_fare; the final fare and
// its breakdown are stored, and a second finalise changes nothing.
func TestCompleteTripWaitsForTheFare(t *testing.T) {
	svc, pool := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l := &postgres.FareListener{Pool: pool}
	go func() { _ = l.Run(ctx) }()
	svc.Waiter = l
	svc.Params.FareWait = 10 * time.Second
	svc.Params.Ref = "trip@/v7"
	time.Sleep(200 * time.Millisecond) // LISTEN is in place

	tr := book(t, svc)
	driver := uuid.NewString()
	for _, step := range []func() error{
		func() error {
			_, err := svc.AssignDriver(ctx, tr.ID, 1, uuid.NewString(), driver, uuid.NewString(), 300)
			return err
		},
		func() error { _, err := svc.MarkArrived(ctx, tr.ID, driver); return err },
		func() error { _, err := svc.StartTrip(ctx, tr.ID, driver); return err },
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	go func() {
		for ctx.Err() == nil {
			if cur, err := svc.GetTrip(ctx, tr.ID); err == nil && cur.State == domain.CompletedPendingFare {
				_ = svc.FinalizeFare(ctx, tr.ID)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	start := time.Now()
	got, err := svc.CompleteTrip(ctx, tr.ID, driver, 1, domain.LatLng{})
	if err != nil || got.State != domain.Completed || got.FinalFareSen != 1800 || len(got.FinalFare) == 0 {
		t.Fatalf("complete: %v %+v", err, got)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("woke only after %s", time.Since(start))
	}
	// The fare's inputs are stored for a refund's fare review.
	if count(t, pool, "SELECT count(*) FROM trips WHERE id = $1 AND fare_source = 'PRICED' AND fare_waiting_s IS NOT NULL", tr.ID) != 1 {
		t.Fatal("the final fare's inputs were not stored")
	}
	// The fare's billable waiting records the parameter version behind it (ADR-0018).
	if count(t, pool, "SELECT count(*) FROM trips WHERE id = $1 AND params_version = 'trip@/v7'", tr.ID) != 1 {
		t.Fatal("the final fare did not record its parameter version")
	}
	if err := svc.FinalizeFare(ctx, tr.ID); err != nil ||
		count(t, pool, "SELECT count(*) FROM outbox WHERE ce_type = 'rh.trip.v1.FareFinalized'") != 1 {
		t.Fatalf("second finalise: %v", err)
	}
}
