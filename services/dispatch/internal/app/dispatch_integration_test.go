package app_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/pgdb/pgtest"
	"github.com/h2a26/go/services/dispatch/internal/adapters/postgres"
	"github.com/h2a26/go/services/dispatch/internal/app"
	"github.com/h2a26/go/services/dispatch/internal/domain"
	"github.com/h2a26/go/services/dispatch/internal/geo"
	"github.com/h2a26/go/services/dispatch/migrations"
)

// fakeLocks is the offered lock: available ⇄ offered with state versions, as in Valkey.
type fakeLocks struct {
	mu    sync.Mutex
	state map[string]string
	ver   map[string]int64
}

func (f *fakeLocks) Lock(_ context.Context, d string, ver int64, _ time.Duration) (int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.state[d] != "available" || (ver != 0 && ver != f.ver[d]) {
		return 0, false, nil
	}
	f.ver[d]++
	f.state[d] = "offered"
	return f.ver[d], true, nil
}

func (f *fakeLocks) Release(_ context.Context, d string, lockVer int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ver[d] == lockVer {
		f.ver[d]++
		f.state[d] = "available"
	}
	return nil
}

func (f *fakeLocks) get(d string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state[d]
}

// fakeSupply returns the drivers it knows, with their current state versions.
type fakeSupply struct {
	locks *fakeLocks
	mu    sync.Mutex
	cands []domain.Candidate
	err   error
}

func (f *fakeSupply) Nearby(context.Context, app.NearbyQuery) ([]domain.Candidate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]domain.Candidate, 0, len(f.cands))
	for _, c := range f.cands {
		if f.locks.get(c.DriverID) != "available" {
			continue
		}
		f.locks.mu.Lock()
		c.StateVer = f.locks.ver[c.DriverID]
		f.locks.mu.Unlock()
		out = append(out, c)
	}
	return out, f.err
}

type fakeTimeouts struct {
	mu sync.Mutex
	n  map[string]int
}

func (f *fakeTimeouts) Incr(_ context.Context, d string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n[d]++
	return f.n[d], nil
}

func (f *fakeTimeouts) Reset(_ context.Context, d string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.n, d)
	return nil
}

// fakeTrips is trip's AssignDriver: one driver per trip and round.
type fakeTrips struct {
	mu       sync.Mutex
	assigned map[string]string
	eta      int // of the last assignment
	calls    int
	err      error // returned instead of assigning
	status   *app.TripStatus
}

func (f *fakeTrips) Assign(_ context.Context, job string, round int32, _, driver, _ string, etaS int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return f.err
	}
	if d, ok := f.assigned[job]; ok && d != driver {
		return apperr.New(apperr.FailedPrecondition, "TRIP_NOT_SEARCHING", "trip already has a driver")
	}
	f.assigned[job], f.eta = driver, etaS
	return nil
}

func (f *fakeTrips) Status(_ context.Context, job string) (app.TripStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.status != nil {
		return *f.status, nil
	}
	return app.TripStatus{State: "SEARCHING", Round: 1}, nil
}

type fakeDrivers struct {
	mu      sync.Mutex
	offline []string
}

func (f *fakeDrivers) Vehicle(context.Context, string) (string, error) { return uuid.NewString(), nil }

func (f *fakeDrivers) SetOffline(_ context.Context, d, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.offline = append(f.offline, d+":"+reason)
	return nil
}

type fakeDecisions struct {
	mu  sync.Mutex
	got []*dispatchv1.DecisionLogged
}

func (f *fakeDecisions) Log(_ context.Context, d *dispatchv1.DecisionLogged) {
	f.mu.Lock()
	f.got = append(f.got, d)
	f.mu.Unlock()
}

type env struct {
	t         *testing.T
	svc       *app.Service
	clk       *clock.Fake
	pool      *pgxpool.Pool
	locks     *fakeLocks
	supply    *fakeSupply
	timeouts  *fakeTimeouts
	trips     *fakeTrips
	drivers   *fakeDrivers
	decisions *fakeDecisions
	region    *app.Region
	ctx       context.Context
}

var pickup = geo.FromDeg(3.1390, 101.6869)

func setup(t *testing.T) *env {
	t.Helper()
	pool := pgtest.Pool(t, migrations.FS)
	locks := &fakeLocks{state: map[string]string{}, ver: map[string]int64{}}
	e := &env{t: t, pool: pool, clk: clock.NewFake(time.Now().UTC().Truncate(time.Millisecond)), locks: locks,
		supply: &fakeSupply{locks: locks}, timeouts: &fakeTimeouts{n: map[string]int{}},
		trips: &fakeTrips{assigned: map[string]string{}}, drivers: &fakeDrivers{}, decisions: &fakeDecisions{},
		ctx: context.Background()}
	e.svc = app.New(app.Deps{Store: postgres.Store{Pool: pool}, Supply: e.supply, Locks: locks, Timeouts: e.timeouts,
		Trips: e.trips, Drivers: e.drivers, Decisions: e.decisions, Clock: e.clk, Params: domain.DefaultParams()})
	e.region = e.svc.NewRegion(2)
	return e
}

// driver adds an available driver metres south of the pickup, heading north.
func (e *env) driver(metresSouth float64) string {
	id := uuid.NewString()
	e.locks.mu.Lock()
	e.locks.state[id], e.locks.ver[id] = "available", 1
	e.locks.mu.Unlock()
	p := geo.FromDeg(3.1390-metresSouth/111_000, 101.6869)
	e.supply.mu.Lock()
	e.supply.cands = append(e.supply.cands, domain.Candidate{DriverID: id, Position: p, DistanceM: int(geo.DistanceM(p, pickup))})
	e.supply.mu.Unlock()
	return id
}

// job requests a ride in region 2 and tells the region's actor.
func (e *env) job() string {
	e.t.Helper()
	id := uuid.NewString()
	j := domain.Job{ID: id, Type: "RIDE", Round: 1, RegionID: 2, City: "KUL", Tier: "car", Pickup: pickup,
		Dropoff: geo.FromDeg(3.1579, 101.7116), RiderID: uuid.NewString(), RequestedAt: e.clk.Now().UTC(),
		EstEarningsSen: 1360, DistanceM: 3500, DurationS: 900, SurgeX10: 12,
		PickupAreaName: "Kampung Cendana", DropoffAreaName: "Bangsar South"}
	if changed, err := e.svc.JobRequested(e.ctx, j); err != nil || !changed {
		e.t.Fatalf("job requested: %v %v", changed, err)
	}
	e.touch(id)
	return id
}

func (e *env) touch(jobID string) {
	e.t.Helper()
	if err := e.region.Touch(e.ctx, jobID); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) advance(d time.Duration) time.Time {
	e.clk.Advance(d)
	return e.region.Advance(e.ctx)
}

// open is the job's open offer, failing when it is not to want (any driver when "").
func (e *env) open(jobID, want string) *domain.Offer {
	e.t.Helper()
	o, err := postgres.Store{Pool: e.pool}.OpenOffer(e.ctx, jobID)
	if err != nil {
		e.t.Fatal(err)
	}
	if o == nil || (want != "" && o.DriverID != want) {
		e.t.Fatalf("open offer = %+v, want driver %s", o, want)
	}
	return o
}

func (e *env) offerState(id string) (state, reason string) {
	e.t.Helper()
	if err := e.pool.QueryRow(e.ctx, "SELECT state, coalesce(reason, '') FROM offers WHERE offer_id = $1", id).Scan(&state, &reason); err != nil {
		e.t.Fatal(err)
	}
	return state, reason
}

func (e *env) jobState(id string) string {
	e.t.Helper()
	var s string
	if err := e.pool.QueryRow(e.ctx, "SELECT state FROM jobs WHERE job_id = $1", id).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

// events are the outbox rows' types, in order.
func (e *env) events() []string {
	e.t.Helper()
	rows, err := e.pool.Query(e.ctx, "SELECT ce_type FROM outbox ORDER BY created_at, id")
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		out = append(out, s[len("rh."):])
	}
	return out
}

func (e *env) count(typ string) int {
	n := 0
	for _, t := range e.events() {
		if t == typ {
			n++
		}
	}
	return n
}

func TestOfferToBestDriverThenAccept(t *testing.T) {
	e := setup(t)
	far, near := e.driver(2000), e.driver(400)
	jobID := e.job()
	e.advance(0)

	o := e.open(jobID, near)
	if o.Attempt != 1 || e.locks.get(near) != "offered" || e.locks.get(far) != "available" {
		t.Fatalf("offer %+v, locks %s %s", o, e.locks.get(near), e.locks.get(far))
	}
	// What the driver sees: areas, not points; the trip's terms.
	var oc devicev1.OfferCreated
	if err := proto.Unmarshal(o.Payload, &oc); err != nil {
		t.Fatal(err)
	}
	area := geo.Area(pickup, geo.ResPickupArea)
	if oc.GetPickupLatE7() != area.LatE7 || oc.GetPickupLatE7() == pickup.LatE7 || oc.GetEstEarningsSen() != 1360 ||
		oc.GetSurgeMultiplier() != 1.2 || oc.GetPickupAreaName() != "Kampung Cendana" || oc.GetDropoffAreaName() != "Bangsar South" || oc.GetCountdownS() != 15 || oc.GetHardCapAtMs() != o.HardCapAt.UnixMilli() {
		t.Fatalf("offer payload: %v", &oc)
	}
	if got := e.events(); len(got) != 2 || got[0] != "dispatch.v1.OfferSent" || got[1] != "device.v1.OutboundMessage" {
		t.Fatalf("events = %v", got)
	}
	if len(e.decisions.got) != 1 || len(e.decisions.got[0].GetCandidates()) != 2 {
		t.Fatalf("decision log: %v", e.decisions.got)
	}

	// The app syncs: the offer with the time left on the server clock.
	e.clk.Advance(3 * time.Second)
	got, left, state, err := e.svc.ActiveOffer(e.ctx, near)
	if err != nil || got.GetOfferId() != o.ID || left != 17*time.Second || state != domain.OfferOffered {
		t.Fatalf("active offer: %v %v %s %v", got, left, state, err)
	}

	tripID, err := e.svc.AcceptOffer(e.ctx, o.ID, near, "r1")
	if err != nil || tripID != jobID || e.trips.assigned[jobID] != near {
		t.Fatalf("accept: %s %v", tripID, err)
	}
	if e.trips.eta != o.PickupETAS || o.PickupETAS == 0 {
		t.Fatalf("trip was promised %d s, the offer said %d", e.trips.eta, o.PickupETAS)
	}
	if s, _ := e.offerState(o.ID); s != domain.OfferAccepted || e.jobState(jobID) != domain.JobAssigned {
		t.Fatalf("after accept: offer %s job %s", s, e.jobState(jobID))
	}
	// Location moves the driver on from offered when trip's DriverAssigned arrives.
	if e.locks.get(near) != "offered" {
		t.Fatal("an accepted driver's lock must not be released")
	}
	// A retried accept answers the same; the region drops the job.
	if again, err := e.svc.AcceptOffer(e.ctx, o.ID, near, "r1"); err != nil || again != jobID || e.trips.calls != 1 {
		t.Fatalf("retry: %s %v calls=%d", again, err, e.trips.calls)
	}
	e.touch(jobID)
	if e.region.Advance(e.ctx); e.region.Jobs() != 0 {
		t.Fatal("assigned job still tracked")
	}
	if n := e.count("dispatch.v1.OfferAccepted"); n != 1 {
		t.Fatalf("OfferAccepted × %d", n)
	}
}

func TestAcceptAtTheExpiryBoundary(t *testing.T) {
	e := setup(t)
	d1 := e.driver(300)
	j1 := e.job()
	e.advance(0)
	o1 := e.open(j1, d1)
	// Delivered 2 s in: countdown to 17 s, grace to 19 s.
	if err := e.svc.Delivered(e.ctx, o1.ID, d1, e.clk.Now().Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if o := e.open(j1, d1); !o.ExpiresAt.Equal(o1.CreatedAt.Add(17 * time.Second)) {
		t.Fatalf("expires %v", o.ExpiresAt.Sub(o1.CreatedAt))
	}
	// A second ack does not restart the countdown.
	if err := e.svc.Delivered(e.ctx, o1.ID, d1, e.clk.Now().Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	e.clk.Advance(19 * time.Second)
	if _, err := e.svc.AcceptOffer(e.ctx, o1.ID, d1, "r"); err != nil {
		t.Fatalf("accept within grace: %v", err)
	}

	d2 := e.driver(300)
	j2 := e.job()
	e.advance(0)
	o2 := e.open(j2, d2)
	e.clk.Advance(22*time.Second + time.Millisecond) // undelivered: hard cap 20 s + grace 2 s
	if _, err := e.svc.AcceptOffer(e.ctx, o2.ID, d2, "r"); apperr.ReasonOf(err) != domain.ReasonOfferExpired {
		t.Fatalf("accept after grace: %v", err)
	}
	if e.trips.assigned[j2] != "" {
		t.Fatal("trip asked to assign an expired offer")
	}
}

func TestConcurrentAcceptsAssignOnce(t *testing.T) {
	e := setup(t)
	d := e.driver(300)
	other := e.driver(5000)
	jobID := e.job()
	e.advance(0)
	o := e.open(jobID, d)

	if _, err := e.svc.AcceptOffer(e.ctx, o.ID, other, "x"); apperr.ReasonOf(err) != domain.ReasonNotOfferRecipient {
		t.Fatalf("other driver: %v", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 10)
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := e.svc.AcceptOffer(e.ctx, o.ID, d, "r")
			if err == nil && got != jobID {
				err = apperr.New(apperr.Internal, "", "wrong trip "+got)
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if s, _ := e.offerState(o.ID); s != domain.OfferAccepted || e.count("dispatch.v1.OfferAccepted") != 1 {
		t.Fatalf("state %s, OfferAccepted × %d", s, e.count("dispatch.v1.OfferAccepted"))
	}
}

func TestDeclineGoesToTheNextDriver(t *testing.T) {
	e := setup(t)
	a, b := e.driver(300), e.driver(900)
	jobID := e.job()
	e.advance(0)
	oa := e.open(jobID, a)
	if err := e.svc.DeclineOffer(e.ctx, oa.ID, a, "TOO_FAR"); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.DeclineOffer(e.ctx, oa.ID, a, "TOO_FAR"); err != nil {
		t.Fatalf("repeated decline: %v", err)
	}
	if e.locks.get(a) != "available" {
		t.Fatal("declined driver still locked")
	}
	if _, err := e.svc.AcceptOffer(e.ctx, oa.ID, a, "r"); apperr.ReasonOf(err) != domain.ReasonOfferNotOpen {
		t.Fatalf("accept after decline: %v", err)
	}
	e.touch(jobID) // the OfferClosed in the region mailbox
	e.advance(0)
	ob := e.open(jobID, b)
	if ob.Attempt != 2 {
		t.Fatalf("attempt %d", ob.Attempt)
	}
	// b declines too: a is not offered again this round, so nobody is left.
	if err := e.svc.DeclineOffer(e.ctx, ob.ID, b, ""); err != nil {
		t.Fatal(err)
	}
	e.touch(jobID)
	e.advance(0)
	if o, _ := (postgres.Store{Pool: e.pool}).OpenOffer(e.ctx, jobID); o != nil {
		t.Fatalf("re-offered %s in the same round", o.DriverID)
	}
	if n := e.count("dispatch.v1.OfferClosed"); n != 2 {
		t.Fatalf("mailbox messages %d", n)
	}
}

func TestCancelWithdrawsTheOffer(t *testing.T) {
	e := setup(t)
	d := e.driver(300)
	jobID := e.job()
	e.advance(0)
	o := e.open(jobID, d)
	if changed, err := e.svc.JobCancelled(e.ctx, jobID, 1); err != nil || !changed {
		t.Fatalf("cancel: %v %v", changed, err)
	}
	if s, r := e.offerState(o.ID); s != domain.OfferWithdrawn || r != domain.WithdrawJobCancelled || e.locks.get(d) != "available" {
		t.Fatalf("offer %s %s, lock %s", s, r, e.locks.get(d))
	}
	if _, err := e.svc.AcceptOffer(e.ctx, o.ID, d, "r"); apperr.ReasonOf(err) != domain.ReasonOfferNotOpen {
		t.Fatalf("accept after cancel: %v", err)
	}
	e.touch(jobID)
	e.advance(0)
	if e.region.Jobs() != 0 || e.jobState(jobID) != domain.JobCancelled {
		t.Fatal("cancelled job still searching")
	}
	if changed, _ := e.svc.JobCancelled(e.ctx, jobID, 1); changed {
		t.Fatal("redelivered cancel changed the job")
	}
}

func TestNoDriverAfterTheSearchTimeout(t *testing.T) {
	e := setup(t)
	jobID := e.job()
	next := e.advance(0)
	if want := e.clk.Now().Add(5 * time.Second); !next.Equal(want) {
		t.Fatalf("retry at %v, want %v", next, want)
	}
	late := e.driver(13_000 * 25 / 3.6 / 1.3) // ETA past DSP-P-02: never offered
	e.advance(5 * time.Second)
	if o, _ := (postgres.Store{Pool: e.pool}).OpenOffer(e.ctx, jobID); o != nil {
		t.Fatalf("offered %s with a 13-minute pickup", late)
	}
	for i := 0; i < 30 && e.region.Jobs() > 0; i++ {
		e.advance(10 * time.Second)
	}
	if e.jobState(jobID) != domain.JobNoDriver || e.count("dispatch.v1.NoDriverFound") != 1 {
		t.Fatalf("job %s, events %v", e.jobState(jobID), e.events())
	}
	if len(e.decisions.got) < 2 {
		t.Fatalf("searches logged: %d", len(e.decisions.got))
	}
}

func TestThreeTimeoutsTakeTheDriverOffline(t *testing.T) {
	e := setup(t)
	d := e.driver(300)
	for i := 1; i <= 3; i++ {
		jobID := e.job()
		e.advance(0)
		o := e.open(jobID, d)
		e.advance(22*time.Second + time.Millisecond)
		if s, _ := e.offerState(o.ID); s != domain.OfferExpired {
			t.Fatalf("timeout %d: %s", i, s)
		}
		if e.locks.get(d) != "available" {
			t.Fatalf("timeout %d: lock %s", i, e.locks.get(d))
		}
		if _, err := e.svc.JobCancelled(e.ctx, jobID, 1); err != nil {
			t.Fatal(err)
		}
		e.touch(jobID)
	}
	if len(e.drivers.offline) != 1 || e.drivers.offline[0] != d+":"+app.ReasonConsecutiveTimeouts {
		t.Fatalf("offline calls: %v", e.drivers.offline)
	}
	if e.count("dispatch.v1.OfferExpired") != 3 {
		t.Fatal("OfferExpired events")
	}
}

func TestTripRefusesTheAccept(t *testing.T) {
	e := setup(t)
	d := e.driver(300)
	jobID := e.job()
	e.advance(0)
	o := e.open(jobID, d)
	e.trips.err = apperr.New(apperr.FailedPrecondition, "TRIP_NOT_SEARCHING", "trip cancelled")
	if _, err := e.svc.AcceptOffer(e.ctx, o.ID, d, "r"); apperr.ReasonOf(err) != domain.ReasonNotSearching {
		t.Fatalf("accept: %v", err)
	}
	if s, r := e.offerState(o.ID); s != domain.OfferWithdrawn || r != domain.WithdrawNotSearching || e.locks.get(d) != "available" {
		t.Fatalf("offer %s %s lock %s", s, r, e.locks.get(d))
	}
}

func TestStuckAcceptingIsRepairedFromTrip(t *testing.T) {
	for _, tripHasDriver := range []bool{true, false} {
		e := setup(t)
		d := e.driver(300)
		jobID := e.job()
		e.advance(0)
		o := e.open(jobID, d)
		e.trips.err = apperr.New(apperr.Unavailable, "", "trip down")
		if _, err := e.svc.AcceptOffer(e.ctx, o.ID, d, "r"); apperr.KindOf(err) != apperr.Unavailable {
			t.Fatalf("accept: %v", err)
		}
		if s, _ := e.offerState(o.ID); s != domain.OfferAccepting {
			t.Fatalf("state %s", s)
		}
		e.touch(jobID)
		// Not past the hard cap: an ACCEPTING offer never expires.
		e.advance(9 * time.Second)
		if s, _ := e.offerState(o.ID); s != domain.OfferAccepting {
			t.Fatalf("repaired early: %s", s)
		}
		st := app.TripStatus{State: "SEARCHING", Round: 1}
		if tripHasDriver {
			st = app.TripStatus{State: "DRIVER_ASSIGNED", Round: 1, DriverID: d}
		}
		e.trips.status = &st
		e.advance(time.Second)
		want := domain.OfferWithdrawn
		if tripHasDriver {
			want = domain.OfferAccepted
		}
		if s, _ := e.offerState(o.ID); s != want {
			t.Fatalf("trip has driver %v: offer %s, want %s", tripHasDriver, s, want)
		}
	}
}

func TestNewRoundWithdrawsTheOldOfferAndANewOwnerReloads(t *testing.T) {
	e := setup(t)
	a, b := e.driver(300), e.driver(900)
	jobID := e.job()
	e.advance(0)
	oa := e.open(jobID, a)

	// A driver cancelled after assignment: trip re-dispatches with round 2, excluding a.
	j := domain.Job{ID: jobID, Type: "RIDE", Round: 2, RegionID: 2, City: "KUL", Tier: "car", Pickup: pickup,
		Dropoff: pickup, RiderID: uuid.NewString(), RequestedAt: e.clk.Now(), Priority: true, Excluded: []string{a}}
	if changed, err := e.svc.JobRequested(e.ctx, j); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if changed, _ := e.svc.JobRequested(e.ctx, j); changed {
		t.Fatal("redelivered round changed the job")
	}
	if s, r := e.offerState(oa.ID); s != domain.OfferWithdrawn || r != domain.WithdrawNewSearchRound {
		t.Fatalf("old round's offer %s %s", s, r)
	}
	// A new owner of region 2 (rebalance) rebuilds from the database; so does a stale
	// owner that has not noticed it lost the region.
	r2, stale := e.svc.NewRegion(2), e.svc.NewRegion(2)
	if err := r2.Load(e.ctx); err != nil || r2.Jobs() != 1 {
		t.Fatalf("load: %d %v", r2.Jobs(), err)
	}
	if err := stale.Load(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.region = r2
	e.advance(0)
	if o := e.open(jobID, b); o.Round != 2 || o.Attempt != 1 {
		t.Fatalf("round-2 offer %+v", o)
	}
	// The stale owner finds a closer driver and tries: the database refuses a second open
	// offer for the job, and the driver it locked is freed.
	c := e.driver(100)
	stale.Advance(e.ctx)
	if e.open(jobID, b); e.locks.get(c) != "available" || e.locks.ver[c] != 3 {
		t.Fatalf("stale owner left %s %s at version %d (want locked then released: 3)", c, e.locks.get(c), e.locks.ver[c])
	}
}

func TestDriverGoingOfflineLosesTheOffer(t *testing.T) {
	e := setup(t)
	d := e.driver(300)
	jobID := e.job()
	e.advance(0)
	o := e.open(jobID, d)
	if err := e.svc.DriverGone(e.ctx, d, "rh.driversupply.v1.DriverWentOffline"); err != nil {
		t.Fatal(err)
	}
	if s, r := e.offerState(o.ID); s != domain.OfferWithdrawn || r != domain.WithdrawDriverOffline {
		t.Fatalf("offer %s %s", s, r)
	}
	if got, _, _, err := e.svc.ActiveOffer(e.ctx, d); err != nil || got != nil {
		t.Fatalf("active offer after offline: %v %v", got, err)
	}
	j, offers, ds, err := e.svc.Explain(e.ctx, jobID)
	if err != nil || j.ID != jobID || len(offers) != 1 || len(ds) != 1 {
		t.Fatalf("explain: %+v %d %d %v", j, len(offers), len(ds), err)
	}
	if _, _, _, err := e.svc.Explain(e.ctx, "nope"); apperr.KindOf(err) != apperr.Invalid {
		t.Fatalf("bad id: %v", err)
	}
}

func TestRegionRuntime(t *testing.T) {
	e := setup(t)
	d := e.driver(300)
	rs := e.svc.NewRegions()
	rs.Assigned(e.ctx, []int32{2, 3})
	defer rs.StopAll(e.ctx)

	id := uuid.NewString()
	j := domain.Job{ID: id, Type: "RIDE", Round: 1, RegionID: 2, City: "KUL", Tier: "car", Pickup: pickup, Dropoff: pickup,
		RiderID: uuid.NewString(), RequestedAt: e.clk.Now()}
	if _, err := e.svc.JobRequested(e.ctx, j); err != nil {
		t.Fatal(err)
	}
	if err := rs.Deliver(e.ctx, 2, id); err != nil {
		t.Fatal(err)
	}
	if err := rs.Deliver(e.ctx, 5, id); err != nil {
		t.Fatalf("region not owned: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if o, _ := (postgres.Store{Pool: e.pool}).OpenOffer(e.ctx, id); o != nil {
			if o.DriverID != d {
				t.Fatalf("offered %s", o.DriverID)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no offer from the region's actor")
		}
		time.Sleep(20 * time.Millisecond)
	}
	rs.Revoked(e.ctx, []int32{2})
	if got := rs.Owned(); len(got) != 1 || got[0] != 3 {
		t.Fatalf("owned after revoke: %v", got)
	}
}
