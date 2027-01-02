package app_test

import (
	"context"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/svctypes"
	"github.com/h2a26/go/internal/valkeyx/valkeytest"
	"github.com/h2a26/go/services/location/internal/adapters/events"
	"github.com/h2a26/go/services/location/internal/adapters/geostore"
	"github.com/h2a26/go/services/location/internal/app"
	"github.com/h2a26/go/services/location/internal/domain"
	"github.com/h2a26/go/services/location/internal/geo"
)

type fakeTrips struct {
	mu sync.Mutex
	m  map[string]app.ActiveTrip
	// err, when set, is returned for every call (trip is down).
	err error
	// during runs once, inside the next call (something happening while trip answers).
	during func()
}

func (f *fakeTrips) ActiveTrip(_ context.Context, id string) (app.ActiveTrip, error) {
	f.mu.Lock()
	during := f.during
	f.during = nil
	f.mu.Unlock()
	if during != nil {
		during()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.m[id], f.err
}

func (f *fakeTrips) set(id string, t app.ActiveTrip) { f.mu.Lock(); f.m[id] = t; f.mu.Unlock() }

type fakeSupply struct {
	mu sync.Mutex
	m  map[string]app.SupplyStatus
}

func (f *fakeSupply) OnlineStatus(_ context.Context, id string) (app.SupplyStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.m[id]
	if !ok {
		return app.SupplyStatus{}, apperr.New(apperr.NotFound, "DRIVER_NOT_FOUND", "no driver")
	}
	return s, nil
}

func (f *fakeSupply) set(id string, s app.SupplyStatus) { f.mu.Lock(); f.m[id] = s; f.mu.Unlock() }

type sent struct {
	rider, trip string
	p           driverstate.Position
}

type fakeOutbound struct {
	mu   sync.Mutex
	sent []sent
}

func (f *fakeOutbound) DriverPosition(_ context.Context, rider, trip string, p driverstate.Position, _ time.Time) {
	f.mu.Lock()
	f.sent = append(f.sent, sent{rider, trip, p})
	f.mu.Unlock()
}

func (f *fakeOutbound) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.sent) }

type env struct {
	svc    *app.Service
	store  geostore.Store
	clk    *clock.Fake
	trips  *fakeTrips
	supply *fakeSupply
	out    *fakeOutbound
	// origin is a random point in Malaysia, so tests sharing the Valkey instance do not
	// see each other's drivers.
	origin geo.Point
	seq    map[string]uint64
}

func newEnv(t *testing.T) *env {
	cl := valkeytest.Client(t)
	store := geostore.Store{Client: cl, RecoStream: "reco:test:" + uuid.NewString()}
	t.Cleanup(func() { cl.Do(context.Background(), cl.B().Del().Key(store.RecoStream).Build()) })
	e := &env{store: store, clk: clock.NewFake(time.Now()), trips: &fakeTrips{m: map[string]app.ActiveTrip{}},
		supply: &fakeSupply{m: map[string]app.SupplyStatus{}}, out: &fakeOutbound{}, seq: map[string]uint64{},
		origin: geo.FromDeg(2+rand.Float64()*4, 100.5+rand.Float64()*2.5)}
	e.svc = app.New(app.Deps{Index: store, Trips: store, Traces: store, Queue: store, Viewports: store, Samples: store,
		TripSvc: e.trips, Supply: e.supply, Outbound: e.out, Clock: e.clk, Params: domain.DefaultParams()})
	return e
}

// at returns the point dNorth, dEast metres from the origin.
func (e *env) at(dNorth, dEast float64) geo.Point {
	lat, lng := e.origin.Deg()
	return geo.FromDeg(lat+dNorth/111320, lng+dEast/111320)
}

// ping indexes and records a ping for id at p, received now on the fake clock.
func (e *env) ping(t *testing.T, id string, p geo.Point) uint64 {
	t.Helper()
	e.seq[id]++
	pg := driverstate.Ping{DriverID: id, DeviceID: "d-" + id, Seq: e.seq[id], LatE7: p.LatE7, LngE7: p.LngE7, AccuracyM: 5, HeadingDeg: 90,
		Received: e.clk.Now(), Recorded: e.clk.Now()}
	if err := e.svc.IndexPing(context.Background(), pg); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RecordTrace(context.Background(), pg); err != nil {
		t.Fatal(err)
	}
	return e.seq[id]
}

// online makes id available with tiers, as driver-supply's GoOnline does.
func (e *env) online(t *testing.T, id string, cash bool, tiers ...string) {
	t.Helper()
	m := svctypes.Default().Mask(tiers...)
	r, err := e.store.CAS(context.Background(), id, driverstate.CAS{From: []driverstate.State{driverstate.Offline, driverstate.Unknown}, To: driverstate.Available,
		CreateTTL: time.Minute, Attrs: driverstate.Attrs{TierMask: &m, CashOK: &cash}})
	if err != nil || !r.OK {
		t.Fatalf("online %s: %+v %v", id, r, err)
	}
	e.supply.set(id, app.SupplyStatus{Online: true, TierMask: m, CashOK: cash})
}

func (e *env) state(t *testing.T, id string) driverstate.Position {
	t.Helper()
	ps, err := e.store.Positions(context.Background(), []string{id})
	if err != nil {
		t.Fatal(err)
	}
	return ps[0]
}

func ids(cs []app.Candidate) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.DriverID
	}
	return out
}

func TestNearby(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	mk := func(name string, dN, dE float64, cash bool, tiers ...string) string {
		id := name + "-" + uuid.NewString()[:8]
		e.ping(t, id, e.at(dN, dE))
		e.online(t, id, cash, tiers...)
		return id
	}
	near := mk("near", 100, 0, true, "car")
	mid := mk("mid", 0, 600, false, "car", "car_plus")
	far := mk("far", 3500, 0, true, "car") // beyond k=4: found by the wider rings
	xl := mk("xl", 50, 50, true, "car_xl")
	tooFar := mk("toofar", 0, 9000, true, "car")
	busy := mk("busy", 20, 0, true, "car")
	if r, _ := e.store.CAS(ctx, busy, driverstate.CAS{From: []driverstate.State{driverstate.Available}, To: driverstate.Offered}); !r.OK {
		t.Fatal("offer busy")
	}
	spoof := mk("spoof", 30, 0, true, "car")
	e.clk.Advance(2 * time.Second)
	e.ping(t, spoof, e.at(30+20000, 0)) // 20 km in 2 s: suspect, and now far away
	e.ping(t, spoof, e.at(40, 0))       // back near the origin, still suspect
	mk("stale", 10, 10, true, "car")    // never pinged again: too old by the query

	e.clk.Advance(10 * time.Second)
	for _, id := range []string{near, mid, far, xl, tooFar, busy, spoof} {
		e.ping(t, id, geo.Point{LatE7: e.state(t, id).LatE7, LngE7: e.state(t, id).LngE7})
	}
	e.clk.Advance(6 * time.Second) // stale's last ping is now 18 s old

	q := app.NearbyQuery{Point: e.origin, Tier: "car", Limit: 10, MaxAge: 15 * time.Second, RadiusM: 6000}
	cs, rings, err := e.svc.Nearby(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	got := ids(cs)
	if len(got) != 3 || got[0] != near || got[1] != mid || got[2] != far {
		t.Fatalf("nearby car = %v (rings %d); want near, mid, far", got, rings)
	}
	if cs[0].DistanceM < 90 || cs[0].DistanceM > 110 || cs[0].Ver == 0 {
		t.Fatalf("candidate %+v", cs[0])
	}

	// Limit 1 stops at the first ring that covers a driver.
	q.Limit = 1
	if cs, rings, _ = e.svc.Nearby(ctx, q); len(cs) != 1 || cs[0].DriverID != near || rings > 2 {
		t.Fatalf("limit 1: %v rings %d", ids(cs), rings)
	}
	// Cash only, and the radius cap.
	q.Limit, q.CashOnly, q.RadiusM = 10, true, 1000
	if cs, _, _ = e.svc.Nearby(ctx, q); len(cs) != 1 || cs[0].DriverID != near {
		t.Fatalf("cash within 1 km: %v", ids(cs))
	}
	q.Tier, q.CashOnly, q.RadiusM = "car_xl", false, 6000
	if cs, _, _ = e.svc.Nearby(ctx, q); len(cs) != 1 || cs[0].DriverID != xl {
		t.Fatalf("xl: %v", ids(cs))
	}
	// A type the registry does not have matches no driver, without an error (SVC-BR-09).
	if cs, _, err := e.svc.Nearby(ctx, app.NearbyQuery{Point: e.origin, Tier: "boat", Limit: 1, MaxAge: time.Second, RadiusM: 6000}); err != nil || len(cs) != 0 {
		t.Fatalf("unknown tier: %v %v", ids(cs), err)
	}
	if _, _, err := e.svc.Nearby(ctx, app.NearbyQuery{Point: e.origin, Limit: 1, MaxAge: time.Second, RadiusM: 100}); apperr.KindOf(err) != apperr.Invalid {
		t.Fatalf("no tier: %v", err)
	}

	sup, err := e.svc.NearbySupply(ctx, e.origin, nil, 5, 6000)
	if err != nil {
		t.Fatal(err)
	}
	if len(sup["car"]) != 3 || len(sup["car_plus"]) != 1 || sup["car_plus"][0].DriverID != mid || len(sup["car_xl"]) != 1 {
		t.Fatalf("supply %+v", sup)
	}
}

// A driver's trip, end to end on the applier: phases move the state, the trace records,
// the rider gets throttled positions, the trip's end honours pending_offline, and a late
// end of an earlier trip does not free a driver on the next one.
func TestTripLifecycle(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	d, rider := uuid.NewString(), uuid.NewString()
	tripA, tripB := uuid.NewString(), uuid.NewString()
	e.ping(t, d, e.at(0, 0))
	e.online(t, d, true, "car")

	apply := func(ev app.TripEvent) {
		t.Helper()
		if err := e.svc.ApplyTripEvent(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	want := func(s driverstate.State) {
		t.Helper()
		if got := e.state(t, d).State; got != s {
			t.Fatalf("state %s, want %s", got, s)
		}
	}
	// No dispatch yet: the assignment moves the driver from available.
	apply(app.TripEvent{Phase: domain.PhaseAssigned, TripID: tripA, DriverID: d, RiderID: rider})
	want(driverstate.EnRoutePickup)
	ver := e.state(t, d).Ver
	apply(app.TripEvent{Phase: domain.PhaseAssigned, TripID: tripA, DriverID: d, RiderID: rider}) // redelivered
	if e.state(t, d).Ver != ver {
		t.Fatal("redelivery changed the state")
	}

	// Pings while en route go to the trace and, throttled, to the rider.
	e.clk.Advance(3 * time.Second) // past the trace recorder's drvtrip cache
	for i := range 5 {
		e.clk.Advance(500 * time.Millisecond)
		e.ping(t, d, e.at(float64(i*10), 0))
	}
	if n := e.out.count(); n != 2 {
		t.Fatalf("rider got %d positions in 2.5 s, want 2 (one per 2 s)", n)
	}
	if s := e.out.sent[0]; s.rider != rider || s.trip != tripA {
		t.Fatalf("sent %+v", s)
	}

	apply(app.TripEvent{Phase: domain.PhaseArrived, TripID: tripA, DriverID: d})
	want(driverstate.Arrived)
	apply(app.TripEvent{Phase: domain.PhaseOnTrip, TripID: tripA, DriverID: d})
	want(driverstate.OnTrip)
	e.clk.Advance(3 * time.Second)
	last := e.ping(t, d, e.at(100, 0))

	// The driver asks to go offline during the trip (driver-supply sets the flag).
	yes := true
	if _, err := e.store.SetAttrs(ctx, d, driverstate.Attrs{PendingOffline: &yes}); err != nil {
		t.Fatal(err)
	}
	apply(app.TripEvent{Phase: domain.PhaseEnded, TripID: tripA, DriverID: d, FinalSeq: last + 1})
	want(driverstate.Offline)

	// A late point up to final_seq still joins the trace; later ones do not.
	e.clk.Advance(4 * time.Second)
	e.ping(t, d, e.at(110, 0))
	e.ping(t, d, e.at(120, 0))
	pts, hi, complete, err := e.svc.Trace(ctx, tripA, last+1, 0)
	if err != nil || !complete || hi != last+1 || len(pts) != int(last) {
		t.Fatalf("trace: %d points hi %d complete %v %v (want %d points)", len(pts), hi, complete, err, last)
	}
	for i := 1; i < len(pts); i++ {
		if pts[i].Seq <= pts[i-1].Seq {
			t.Fatalf("trace not sorted at %d", i)
		}
	}

	// Trip B: online again, assigned. Then trip A's end is redelivered (another
	// partition, late): it must not free the driver.
	e.online(t, d, true, "car")
	apply(app.TripEvent{Phase: domain.PhaseAssigned, TripID: tripB, DriverID: d, RiderID: rider})
	want(driverstate.EnRoutePickup)
	apply(app.TripEvent{Phase: domain.PhaseEnded, TripID: tripA, DriverID: d})
	want(driverstate.EnRoutePickup)
	// And an event of an unknown trip (drvtrip lost) is queued for the reconciler.
	other := uuid.NewString()
	apply(app.TripEvent{Phase: domain.PhaseOnTrip, TripID: uuid.NewString(), DriverID: other})
	if n, _ := e.store.Client.Do(ctx, e.store.Client.B().Xlen().Key(e.store.RecoStream).Build()).AsInt64(); n < 1 {
		t.Fatal("unknown trip not queued for reconciliation")
	}
}

// A driver cancels after accepting: the event frees them at once and the rider stops getting
// their position. The next driver's phone has lower seqs, and the rider still follows that car;
// then that driver cancels too and the first one gets the same trip again (TSD §5.3, §5.4).
func TestDriverUnassigned(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	trip, rider := uuid.NewString(), uuid.NewString()
	d1, d2 := uuid.NewString(), uuid.NewString()
	for _, d := range []string{d1, d2} {
		for range map[string]int{d1: 20, d2: 1}[d] {
			e.ping(t, d, e.at(0, 0))
		}
		e.online(t, d, true, "car")
	}
	handle := events.State(e.svc)
	send := func(m proto.Message) {
		t.Helper()
		b, err := proto.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if err := handle(ctx, &kgo.Record{Value: b, Headers: []kgo.RecordHeader{
			{Key: kafkax.HeaderType, Value: []byte(m.ProtoReflect().Descriptor().FullName())}}}); err != nil {
			t.Fatal(err)
		}
	}
	assign := func(d string, round int32) {
		send(&tripv1.DriverAssigned{TripId: trip, RiderId: rider, DriverId: d, SearchRound: round})
	}
	leave := func(d string, round int32) {
		send(&tripv1.DriverUnassigned{TripId: trip, RiderId: rider, DriverId: d, SearchRound: round})
	}
	want := func(d string, s driverstate.State) {
		t.Helper()
		if got := e.state(t, d).State; got != s {
			t.Fatalf("state %s, want %s", got, s)
		}
	}
	// drive sends n pings 3 s apart and returns how many positions the rider got of d's car.
	drive := func(d string, n int) int {
		t.Helper()
		e.clk.Advance(4 * time.Second) // past the trace recorder's drvtrip cache
		before := e.out.count()
		for i := range n {
			e.ping(t, d, e.at(float64(i*10), 0))
			e.clk.Advance(3 * time.Second)
		}
		got := 0
		for _, s := range e.out.sent[before:] {
			if s.p.DriverID == d && s.trip == trip {
				got++
			}
		}
		return got
	}

	assign(d1, 1)
	want(d1, driverstate.EnRoutePickup)
	if n := drive(d1, 3); n != 3 {
		t.Fatalf("rider got %d positions of the first car, want 3", n)
	}
	leave(d1, 1)
	want(d1, driverstate.Available)
	if n := drive(d1, 2); n != 0 {
		t.Fatalf("rider still got %d positions of a driver who left", n)
	}
	leave(d1, 1) // redelivered
	want(d1, driverstate.Available)

	assign(d2, 2)
	if n := drive(d2, 3); n != 3 {
		t.Fatalf("rider got %d positions of the second car, want 3", n)
	}
	pts, hi, _, err := e.svc.Trace(ctx, trip, 0, 0)
	if err != nil || len(pts) != 6 || hi != 4 || pts[0].Seq != 21 || pts[3].Seq != 2 {
		t.Fatalf("trace hi %d, points %+v %v", hi, pts, err)
	}
	// Redelivered events of the first round change nothing for the second driver's trip.
	assign(d1, 1)
	want(d1, driverstate.Available)

	// The second driver cancels too, having asked to go offline; the first gets the trip again.
	yes := true
	if _, err := e.store.SetAttrs(ctx, d2, driverstate.Attrs{PendingOffline: &yes}); err != nil {
		t.Fatal(err)
	}
	leave(d2, 2)
	want(d2, driverstate.Offline)
	assign(d1, 3)
	want(d1, driverstate.EnRoutePickup)
	leave(d1, 1) // an old round
	want(d1, driverstate.EnRoutePickup)
	if n := drive(d1, 2); n != 2 {
		t.Fatalf("rider got %d positions in the third round, want 2", n)
	}
	send(&tripv1.DriverArrived{TripId: trip, DriverId: d1})
	want(d1, driverstate.Arrived)
	leave(d1, 3) // after arriving
	want(d1, driverstate.Available)
}

// raceIndex runs a hook before the first CAS, to interleave another writer.
type raceIndex struct {
	app.Index
	before func()
}

func (r *raceIndex) CAS(ctx context.Context, id string, c driverstate.CAS) (driverstate.Result, error) {
	if h := r.before; h != nil {
		r.before = nil
		h()
	}
	return r.Index.CAS(ctx, id, c)
}

// The end of trip A is being applied when trip B's assignment lands in between (another
// partition): A's end must not free the driver or take over drvtrip.
func TestTripEndRacesNextAssignment(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	d, tripA, tripB := uuid.NewString(), uuid.NewString(), uuid.NewString()
	e.ping(t, d, e.at(0, 0))
	e.online(t, d, true, "car")
	for _, p := range []domain.Phase{domain.PhaseAssigned, domain.PhaseArrived, domain.PhaseOnTrip} {
		if err := e.svc.ApplyTripEvent(ctx, app.TripEvent{Phase: p, TripID: tripA, DriverID: d, RiderID: "r"}); err != nil {
			t.Fatal(err)
		}
	}
	xlen := func() int64 {
		n, _ := e.store.Client.Do(ctx, e.store.Client.B().Xlen().Key(e.store.RecoStream).Build()).AsInt64()
		return n
	}
	queued := xlen() // the first ping's request
	ri := &raceIndex{Index: e.store}
	racing := app.New(app.Deps{Index: ri, Trips: e.store, Traces: e.store, Queue: e.store, Viewports: e.store, Samples: e.store,
		TripSvc: e.trips, Supply: e.supply, Outbound: e.out, Clock: e.clk, Params: domain.DefaultParams()})
	ri.before = func() {
		// Trip A's end, applied by another consumer, then trip B's assignment.
		for _, ev := range []app.TripEvent{{Phase: domain.PhaseEnded, TripID: tripA, DriverID: d}, {Phase: domain.PhaseAssigned, TripID: tripB, DriverID: d, RiderID: "r2"}} {
			if err := e.svc.ApplyTripEvent(ctx, ev); err != nil {
				t.Error(err)
			}
		}
	}
	if err := racing.ApplyTripEvent(ctx, app.TripEvent{Phase: domain.PhaseEnded, TripID: tripA, DriverID: d}); err != nil {
		t.Fatal(err)
	}
	if s := e.state(t, d).State; s != driverstate.EnRoutePickup {
		t.Fatalf("state %s, want en_route_pickup for trip B", s)
	}
	if dt, _ := e.store.DriverTrip(ctx, d); dt.TripID != tripB || dt.Phase != domain.PhaseAssigned {
		t.Fatalf("drvtrip %+v, want trip B assigned", dt)
	}
	// One interleaving is resolved by looking again, without bothering the reconciler.
	if n := xlen() - queued; n != 0 {
		t.Fatalf("%d reconcile requests for one race", n)
	}
}

// GetTrace waits for until_seq: a point recorded during the wait completes it; without
// one it times out incomplete.
func TestTraceWait(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	d, trip := uuid.NewString(), uuid.NewString()
	e.ping(t, d, e.at(0, 0))
	e.online(t, d, true, "car")
	if err := e.svc.ApplyTripEvent(ctx, app.TripEvent{Phase: domain.PhaseAssigned, TripID: trip, DriverID: d, RiderID: uuid.NewString()}); err != nil {
		t.Fatal(err)
	}
	e.clk.Advance(4 * time.Second)
	seq := e.ping(t, d, e.at(10, 0))

	go func() {
		time.Sleep(300 * time.Millisecond)
		e.ping(t, d, e.at(20, 0))
	}()
	t0 := time.Now()
	_, hi, complete, err := e.svc.Trace(ctx, trip, seq+1, 3*time.Second)
	if err != nil || !complete || hi != seq+1 {
		t.Fatalf("wait: hi %d complete %v %v", hi, complete, err)
	}
	if w := time.Since(t0); w < 250*time.Millisecond || w > 2*time.Second {
		t.Fatalf("waited %v", w)
	}
	t0 = time.Now()
	_, hi, complete, _ = e.svc.Trace(ctx, trip, seq+5, 400*time.Millisecond)
	if complete || hi != seq+1 || time.Since(t0) < 350*time.Millisecond {
		t.Fatalf("timeout: hi %d complete %v after %v", hi, complete, time.Since(t0))
	}
}

// Total cache loss (TSD §11 chaos): drivers' hashes are flushed mid-trip and mid-shift.
// Their next pings create them unknown, so Nearby skips them (never dispatched while
// unknown), and the reconciler restores state and attributes from trip and driver-supply.
func TestCacheLossReconciles(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	idle, onTrip, offline, offered := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for i, id := range []string{idle, onTrip, offline, offered} {
		e.ping(t, id, e.at(float64(i*30), 0))
		e.online(t, id, true, "car", "car_plus")
	}
	trip := uuid.NewString()
	e.trips.set(onTrip, app.ActiveTrip{TripID: trip, RiderID: "r1", State: "ON_TRIP"})
	e.supply.set(offline, app.SupplyStatus{Online: false})

	cl := e.store.Client
	for _, id := range []string{idle, onTrip, offline, offered} {
		cl.Do(ctx, cl.B().Del().Key(driverstate.Key(id)).Build())
	}
	e.clk.Advance(2 * time.Second)
	for i, id := range []string{idle, onTrip, offline, offered} {
		e.ping(t, id, e.at(float64(i*30), 5))
		if s := e.state(t, id).State; s != driverstate.Unknown {
			t.Fatalf("%s after flush: %s", id, s)
		}
	}
	cs, _, _ := e.svc.Nearby(ctx, app.NearbyQuery{Point: e.origin, Tier: "car", Limit: 10, MaxAge: 15 * time.Second, RadiusM: 1000})
	if len(cs) != 0 {
		t.Fatalf("unknown drivers dispatched: %v", ids(cs))
	}
	// Dispatch's offer to "offered" landed before the reconciler got to it.
	if r, _ := e.store.Force(ctx, offered, 0, driverstate.CAS{To: driverstate.Offered}); !r.OK {
		t.Fatal("offer")
	}

	// The queue holds them; run the worker until it has drained.
	wctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	w := &geostore.RecoWorker{Store: e.store, Consumer: "test", Handle: func(ctx context.Context, id string) error { _, err := e.svc.Reconcile(ctx, id); return err }}
	go func() { _ = w.Run(wctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for e.state(t, idle).State != driverstate.Available && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	stop()
	<-done

	for id, want := range map[string]driverstate.State{idle: driverstate.Available, onTrip: driverstate.OnTrip, offline: driverstate.Offline, offered: driverstate.Offered} {
		p := e.state(t, id)
		if p.State != want {
			t.Errorf("%s: %s, want %s", id, p.State, want)
		}
		if want != driverstate.Offline && p.TierMask != svctypes.Default().Mask("car", "car_plus") {
			t.Errorf("%s: tier mask %d not restored", id, p.TierMask)
		}
	}
	if dt, _ := e.store.DriverTrip(ctx, onTrip); dt.TripID != trip || dt.Phase != domain.PhaseOnTrip {
		t.Errorf("drvtrip not restored: %+v", dt)
	}
	cs, _, _ = e.svc.Nearby(ctx, app.NearbyQuery{Point: e.origin, Tier: "car", Limit: 10, MaxAge: 15 * time.Second, RadiusM: 1000})
	if len(cs) != 1 || cs[0].DriverID != idle {
		t.Fatalf("after reconcile nearby = %v, want only the idle driver", ids(cs))
	}
	pending, _ := e.store.Client.Do(ctx, e.store.Client.B().Xpending().Key(e.store.RecoStream).Group(geostore.Group).Build()).ToArray()
	if n, _ := pending[0].AsInt64(); n != 0 {
		t.Fatalf("%d entries left pending", n)
	}
}

// When trip is down the reconciler leaves the driver unknown and retries later.
func TestReconcileWhenTripDown(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	d := uuid.NewString()
	e.ping(t, d, e.at(0, 0))
	e.supply.set(d, app.SupplyStatus{Online: true, TierMask: 1})
	e.trips.err = apperr.New(apperr.Unavailable, "", "trip down")
	if _, err := e.svc.Reconcile(ctx, d); err == nil {
		t.Fatal("reconciled without trip")
	}
	if s := e.state(t, d).State; s != driverstate.Unknown {
		t.Fatalf("state %s", s)
	}
	e.trips.err = nil
	if o, err := e.svc.Reconcile(ctx, d); err != nil || o != app.OutcomeSet || e.state(t, d).State != driverstate.Available {
		t.Fatalf("after trip recovered: %s %v %s", o, err, e.state(t, d).State)
	}
}

// Dispatch offers the driver while the reconciler is asking trip: the reconciler's write
// carries the version it read, so it loses, looks again, and leaves the offer alone.
func TestReconcileLosesToConcurrentOffer(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	d := uuid.NewString()
	e.ping(t, d, e.at(0, 0)) // unknown, version 0
	e.supply.set(d, app.SupplyStatus{Online: true, TierMask: 1})
	e.trips.during = func() {
		if r, _ := e.store.CAS(ctx, d, driverstate.CAS{From: []driverstate.State{driverstate.Unknown}, To: driverstate.Offered}); !r.OK {
			t.Error("concurrent offer failed")
		}
	}
	o, err := e.svc.Reconcile(ctx, d)
	if err != nil || o != app.OutcomeLeft {
		t.Fatalf("outcome %s %v", o, err)
	}
	if p := e.state(t, d); p.State != driverstate.Offered || p.Ver != 1 {
		t.Fatalf("offer overwritten: %s ver %d", p.State, p.Ver)
	}
}

func TestSupplySampleAndViewport(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	var all []string
	for i := range 40 {
		id := uuid.NewString()
		all = append(all, id)
		e.ping(t, id, e.at(float64(i%7)*20, float64(i/7)*20))
		tiers := []string{"car"}
		if i%4 == 0 {
			tiers = append(tiers, "car_plus")
		}
		e.online(t, id, true, tiers...)
	}
	unknown := uuid.NewString()
	e.ping(t, unknown, e.at(5, 5))

	if _, err := e.svc.SampleSupply(ctx); err != nil {
		t.Fatal(err)
	}
	key := geostore.SupplyKey(geo.Cell(e.origin, geo.ResSupply), e.clk.Now().Truncate(time.Minute))
	m, _ := e.store.Client.Do(ctx, e.store.Client.B().Hgetall().Key(key).Build()).AsStrMap()
	// Drivers sit within ~140 m of the origin, so almost always one res-7 cell (~1.2 km).
	if m["car"] != "40" || m["car_plus"] != "10" {
		t.Logf("sample %s = %v (drivers may straddle a res-7 edge)", key, m)
		if m["car"] == "" {
			t.Fatal("no sample written")
		}
	}

	cell8 := geo.Cell(e.origin, geo.ResViewport)
	v, err := e.svc.Viewport(ctx, cell8, "car")
	if err != nil {
		t.Fatal(err)
	}
	// Cached for 3 s of real time, so asked at once, before the slower checks: the same snapshot comes back.
	v2, err := e.svc.Viewport(ctx, cell8, "car")
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(v, v2) {
		t.Fatal("viewport not served from cache")
	}
	if len(v.Vehicles) != 30 {
		t.Fatalf("viewport has %d vehicles, want the cap of 30", len(v.Vehicles))
	}
	drivers := make([]geo.Point, 0, len(all))
	for _, id := range all {
		p := e.state(t, id)
		drivers = append(drivers, geo.Point{LatE7: p.LatE7, LngE7: p.LngE7})
	}
	for _, m := range v.Vehicles {
		if m.HeadingDeg%45 != 0 {
			t.Fatalf("heading %d not quantised", m.HeadingDeg)
		}
		p := geo.Point{LatE7: m.Position.LatE7, LngE7: m.Position.LngE7}
		best := 1e9
		for _, d := range drivers {
			best = min(best, geo.DistanceM(p, d))
		}
		if best > 51 {
			t.Fatalf("marker %.0f m from any driver", best)
		}
	}
	if _, err := e.svc.Viewport(ctx, geo.Cell(e.origin, geo.ResIndex), "car"); apperr.KindOf(err) != apperr.Invalid {
		t.Fatalf("res-9 cell accepted: %v", err)
	}
}
