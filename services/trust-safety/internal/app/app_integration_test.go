package app_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/metadata"

	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/pgdb/pgtest"
	"github.com/h2a26/go/services/trust-safety/internal/app"
	"github.com/h2a26/go/services/trust-safety/internal/domain"
	"github.com/h2a26/go/services/trust-safety/internal/store"
	"github.com/h2a26/go/services/trust-safety/migrations"
)

type trips struct {
	m       map[string]app.Trip
	down    bool
	arrives time.Time
	asked   int
}

func (f *trips) Arrival(context.Context, string, string) (time.Time, error) {
	f.asked++
	if f.down {
		return time.Time{}, app.ErrTripUnavailable
	}
	return f.arrives, nil
}

func (f *trips) Get(_ context.Context, id string) (app.Trip, error) {
	if f.down {
		return app.Trip{}, app.ErrTripUnavailable
	}
	t, ok := f.m[id]
	if !ok {
		return app.Trip{}, apperr.New(apperr.NotFound, "TRIP_NOT_FOUND", "trip not found")
	}
	return t, nil
}

type pages struct {
	mu  sync.Mutex
	got []string
}

func (p *pages) Page(_ context.Context, target, _ string, _ int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.got = append(p.got, target)
}

type env struct {
	svc   *app.Service
	pool  *pgxpool.Pool
	trips *trips
	pages *pages
	clk   *clock.Fake
}

func setup(t *testing.T) *env {
	t.Helper()
	pool := pgtest.ServicePool(t, migrations.FS)
	e := &env{pool: pool, trips: &trips{m: map[string]app.Trip{}}, pages: &pages{},
		// Finer than the database keeps, as Linux clocks are.
		clk: clock.NewFake(time.Now().Truncate(time.Microsecond).Add(789 * time.Nanosecond))}
	e.svc = &app.Service{Store: store.Store{Pool: pool}, Trips: e.trips, Pager: e.pages, Clock: e.clk,
		Params: domain.DefaultParams(), Rules: domain.DefaultRiskRules()}
	return e
}

func (e *env) trip(state string) (trip, rider, driver string) {
	trip, rider, driver = uuid.NewString(), uuid.NewString(), uuid.NewString()
	e.trips.m[trip] = app.Trip{RiderID: rider, DriverID: driver, State: state}
	return
}

func staff(id string, roles string) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-staff-id", id, "x-staff-roles", roles))
}

func count(t *testing.T, pool *pgxpool.Pool, typ string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM outbox WHERE ce_type = $1", typ).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// SAF-FR-03, SAF-BR-08/10/12: a rider's SOS opens one P1 case, pages the on-call queue and the
// lead, suspends the driver pending review and gives a share link; only a lead clears the
// suspension and closes the case.
func TestSosFromOpenToResolved(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	trip, rider, driver := e.trip("IN_PROGRESS")
	if _, _, err := e.svc.RaiseSos(ctx, trip, uuid.NewString(), "RIDER", nil); apperr.KindOf(err) != apperr.NotFound {
		t.Fatalf("a stranger's SOS on the trip: %v", err)
	}
	c, link, err := e.svc.RaiseSos(ctx, trip, rider, "RIDER", nil)
	if err != nil || c.Priority != 1 || c.DriverID != driver || link.Token == "" || !c.AckBy.Equal(c.Opened.Add(time.Minute)) {
		t.Fatalf("%+v %+v %v", c, link, err)
	}
	again, link2, err := e.svc.RaiseSos(ctx, trip, rider, "RIDER", nil)
	if err != nil || again.ID != c.ID || link2.Token != "" {
		t.Fatalf("second SOS: %+v %+v %v", again, link2, err)
	}
	if got, err := e.svc.ResolveShareLink(ctx, link.Token); err != nil || got.TripID != trip || got.DriverID == "" || got.State == "" {
		t.Fatalf("link: %+v %v", got, err)
	}
	if count(t, e.pool, "rh.safety.v1.SosRaised") != 1 || count(t, e.pool, "rh.safety.v1.CaseOpened") != 1 ||
		count(t, e.pool, "rh.safety.v1.RiskFlagged") != 1 {
		t.Fatal("events")
	}
	if len(e.pages.got) != 2 || e.pages.got[0] != app.PageOnCall || e.pages.got[1] != app.PageLead {
		t.Fatalf("pages %v", e.pages.got)
	}
	if d, reasons, _ := e.svc.CheckRisk(ctx, domain.SubjectDriver, driver, "", "GO_ONLINE"); d != "DENY" ||
		len(reasons) != 1 || reasons[0] != domain.FlagSOSPending {
		t.Fatalf("driver may go online: %s %v", d, reasons)
	}

	agent, lead := staff("agent-1", domain.RoleAgent), staff("lead-1", domain.RoleLead)
	if c, err = e.svc.Ack(agent, c.ID); err != nil || c.State != domain.Acked || c.Assignee != "agent-1" {
		t.Fatalf("ack: %+v %v", c, err)
	}
	if _, err := e.svc.AddNote(agent, c.ID, "medical emergency, no allegation"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Resolve(agent, c.ID, "MEDICAL", false); apperr.ReasonOf(err) != domain.ReasonLeadOnly {
		t.Fatalf("an agent closed a P1: %v", err)
	}
	if _, err := e.svc.Resolve(lead, c.ID, "MEDICAL", false); apperr.ReasonOf(err) != domain.ReasonSuspensionOpen {
		t.Fatalf("closed with the suspension open: %v", err)
	}
	_, _, flags, _ := e.svc.Case(ctx, c.ID)
	if _, err := e.svc.ClearFlag(agent, flags[0].ID, "no allegation"); apperr.ReasonOf(err) != domain.ReasonLeadOnly {
		t.Fatalf("an agent cleared a suspension: %v", err)
	}
	if _, err := e.svc.ClearFlag(lead, flags[0].ID, "no allegation"); err != nil {
		t.Fatal(err)
	}
	if d, _, _ := e.svc.CheckRisk(ctx, domain.SubjectDriver, driver, "", "GO_ONLINE"); d != "ALLOW" {
		t.Fatal("still denied after clearing")
	}
	if c, err = e.svc.Resolve(lead, c.ID, "MEDICAL", false); err != nil || c.State != domain.Resolved {
		t.Fatalf("resolve: %+v %v", c, err)
	}
	_, tl, _, _ := e.svc.Case(ctx, c.ID)
	var types []string
	for _, ev := range tl {
		types = append(types, ev.Type)
	}
	want := []string{"OPENED", "FLAG_RAISED", "SOS_REPEATED", "ACKED", "NOTE", "FLAG_CLEARED", "RESOLVED"}
	if len(types) != len(want) {
		t.Fatalf("timeline %v", types)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("timeline %v", types)
		}
	}
	if count(t, e.pool, "rh.safety.v1.RiskFlagged") != 2 || count(t, e.pool, "rh.safety.v1.CaseResolved") != 1 {
		t.Fatal("clear or resolve events")
	}
	// A new SOS on the same trip after it was resolved is a new case.
	if c2, _, err := e.svc.RaiseSos(ctx, trip, rider, "RIDER", nil); err != nil || c2.ID == c.ID {
		t.Fatalf("after resolution: %v", err)
	}
}

// A driver's SOS does not flag the driver; with trip down the case still opens (TSD §13.2).
func TestSosWithoutDriverFlag(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	trip, _, driver := e.trip("IN_PROGRESS")
	if _, _, err := e.svc.RaiseSos(ctx, trip, driver, "DRIVER", nil); err != nil {
		t.Fatal(err)
	}
	e.trips.down = true
	other, rider := uuid.NewString(), uuid.NewString()
	c, _, err := e.svc.RaiseSos(ctx, other, rider, "RIDER", nil)
	if err != nil || c.RiderID != rider || c.DriverID != "" {
		t.Fatalf("with trip down: %+v %v", c, err)
	}
	if count(t, e.pool, "rh.safety.v1.RiskFlagged") != 0 || count(t, e.pool, "rh.safety.v1.CaseOpened") != 2 {
		t.Fatal("flagged a driver")
	}
	_, tl, _, _ := e.svc.Case(ctx, c.ID)
	if len(tl) != 2 || tl[1].Type != "TRIP_LOOKUP_FAILED" {
		t.Fatalf("timeline %+v", tl)
	}
	// An agent suspends the driver from the case once known: here the case has none.
	if _, err := e.svc.TakeAction(staff("a", domain.RoleAgent), c.ID, domain.ActionSuspendDriver, "threat"); apperr.KindOf(err) != apperr.FailedPrecondition {
		t.Fatalf("action without a driver: %v", err)
	}
}

// SAF-BR-10: the rider's SOS suspends the driver also when the driver asked for help
// first, once; tapping again after an agent cleared it does not suspend them again.
func TestRiderSosAfterTheDrivers(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	trip, rider, driver := e.trip("IN_PROGRESS")
	c, _, err := e.svc.RaiseSos(ctx, trip, driver, "DRIVER", nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if again, _, err := e.svc.RaiseSos(ctx, trip, rider, "RIDER", nil); err != nil || again.ID != c.ID {
			t.Fatalf("%+v %v", again, err)
		}
	}
	flags := func() int { return count(t, e.pool, "rh.safety.v1.RiskFlagged") }
	if n := flags(); n != 1 {
		t.Fatalf("%d flags on the driver, want 1", n)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE risk_flags SET cleared_by = 'agent-1', cleared_at = now()`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.RaiseSos(ctx, trip, rider, "RIDER", nil); err != nil || flags() != 1 {
		t.Fatalf("suspended again after an agent cleared it: %v", err)
	}
}

// SAF-FR-04: a link for a running trip only, revocable, expiring SAF-P-02 after the end.
func TestShareLinks(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	trip, rider, _ := e.trip("IN_PROGRESS")
	if _, err := e.svc.CreateShareLink(ctx, trip, uuid.NewString()); apperr.KindOf(err) != apperr.NotFound {
		t.Fatalf("another rider's link: %v", err)
	}
	l, err := e.svc.CreateShareLink(ctx, trip, rider)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.TripEnded(ctx, trip, e.clk.Now(), 0); err != nil {
		t.Fatal(err)
	}
	if got, err := e.svc.ResolveShareLink(ctx, l.Token); err != nil || got.TripID != trip || got.Expires == nil {
		t.Fatalf("after the end: %+v %v", got, err)
	}
	e.clk.Advance(16 * time.Minute)
	if _, err := e.svc.ResolveShareLink(ctx, l.Token); apperr.KindOf(err) != apperr.NotFound {
		t.Fatalf("expired link resolves: %v", err)
	}
	e.trips.m[trip] = app.Trip{RiderID: rider, State: "COMPLETED"}
	if _, err := e.svc.CreateShareLink(ctx, trip, rider); apperr.ReasonOf(err) != "TRIP_ENDED" {
		t.Fatalf("a link after the end: %v", err)
	}
	trip2, rider2, _ := e.trip("IN_PROGRESS")
	l2, _ := e.svc.CreateShareLink(ctx, trip2, rider2)
	if err := e.svc.RevokeShareLink(ctx, trip2, rider2); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ResolveShareLink(ctx, l2.Token); apperr.KindOf(err) != apperr.NotFound {
		t.Fatal("revoked link resolves")
	}
}

// SAF-BR-17: an SOS, and its retries, keep the link the rider already sent; without one the
// first SOS makes one.
func TestSosKeepsTheSharedLink(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	trip, rider, driver := e.trip("ON_TRIP")
	sent, err := e.svc.CreateShareLink(ctx, trip, rider)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, l, err := e.svc.RaiseSos(ctx, trip, rider, "RIDER", nil); err != nil || l.Token != "" {
			t.Fatalf("SOS made another link: %+v %v", l, err)
		}
	}
	if _, err := e.svc.ResolveShareLink(ctx, sent.Token); err != nil {
		t.Fatalf("the SOS stopped the family's link: %v", err)
	}
	_, first, err := e.svc.RaiseSos(ctx, trip, driver, "DRIVER", nil)
	if err != nil || first.Token == "" {
		t.Fatalf("the driver had no link and got none: %v", err)
	}
	if err := e.svc.RevokeShareLink(ctx, trip, rider); err != nil {
		t.Fatal(err)
	}
	if _, l, err := e.svc.RaiseSos(ctx, trip, rider, "RIDER", nil); err != nil || l.Token == "" {
		t.Fatalf("no link after the rider had stopped sharing: %v", err)
	}
}

// SAF-FR-04: the shared trip carries an arrival time while the car moves to a known place; it
// is asked for twice a minute at most, and its absence does not close the page.
func TestSharedTripArrival(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	trip, rider, _ := e.trip("ON_TRIP")
	l, err := e.svc.CreateShareLink(ctx, trip, rider)
	if err != nil {
		t.Fatal(err)
	}
	e.trips.arrives = e.clk.Now().Add(9 * time.Minute)
	for range 3 {
		got, err := e.svc.ResolveShareLink(ctx, l.Token)
		if err != nil || got.Arrives == nil || !got.Arrives.Equal(e.trips.arrives) {
			t.Fatalf("arrival %+v %v", got, err)
		}
	}
	if e.trips.asked != 1 {
		t.Fatalf("asked %d times within half a minute", e.trips.asked)
	}
	e.clk.Advance(31 * time.Second)
	e.trips.arrives = time.Time{}
	if got, err := e.svc.ResolveShareLink(ctx, l.Token); err != nil || got.Arrives != nil || e.trips.asked != 2 {
		t.Fatalf("not known: %+v %v, asked %d", got, err, e.trips.asked)
	}
	tr := e.trips.m[trip]
	tr.State = "DRIVER_ARRIVED"
	e.trips.m[trip] = tr
	if got, err := e.svc.ResolveShareLink(ctx, l.Token); err != nil || got.Arrives != nil || e.trips.asked != 2 {
		t.Fatalf("a standing car has no arrival time: %+v %v", got, err)
	}
}

// TSD §5.6: an unacknowledged case escalates once, P1 to the lead and the incident pager.
func TestEscalation(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	trip, rider, _ := e.trip("IN_PROGRESS")
	c, _, _ := e.svc.RaiseSos(ctx, trip, rider, "RIDER", nil)
	e.pages.got = nil
	if n, _ := e.svc.EscalateOverdue(ctx); n != 0 {
		t.Fatal("escalated before the target")
	}
	e.clk.Advance(61 * time.Second)
	if n, err := e.svc.EscalateOverdue(ctx); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if n, _ := e.svc.EscalateOverdue(ctx); n != 0 || len(e.pages.got) != 2 || e.pages.got[1] != app.PageIncident {
		t.Fatalf("pages %v", e.pages.got)
	}
	if got, _, _, _ := e.svc.Case(ctx, c.ID); got.Escalated == nil {
		t.Fatal("not marked")
	}
}

// TSD §6: a fallback record becomes the same case as a direct SOS would.
func TestFallbackImport(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	trip, rider, _ := e.trip("IN_PROGRESS")
	fb := &safetyv1.SosFallback{TripId: trip, UserId: rider, Role: "RIDER"}
	for range 2 {
		if err := e.svc.ImportFallback(ctx, fb); err != nil {
			t.Fatal(err)
		}
	}
	if count(t, e.pool, "rh.safety.v1.CaseOpened") != 1 {
		t.Fatal("imported twice")
	}
	if err := e.svc.ImportFallback(ctx, &safetyv1.SosFallback{TripId: trip, UserId: uuid.NewString(), Role: "RIDER"}); err != nil {
		t.Fatalf("a stranger's record should be dropped, not retried: %v", err)
	}
}

type sources struct {
	fail  int // failures left before an answer
	trips map[string]bool
}

func (s *sources) Trip(_ context.Context, id string) ([]byte, error) {
	if s.fail > 0 {
		s.fail--
		return nil, apperr.New(apperr.Unavailable, "", "trip down")
	}
	if !s.trips[id] {
		return nil, apperr.New(apperr.NotFound, "TRIP_NOT_FOUND", "trip not found")
	}
	return []byte(`{"trip_id":"` + id + `"}`), nil
}

func (s *sources) Trace(_ context.Context, _ string, seq uint64) ([]byte, error) {
	return []byte(`{"points":[],"high_seq":"` + fmt.Sprint(seq) + `"}`), nil
}

type objects struct{ m map[string][]byte }

func (o *objects) Put(_ context.Context, k string, b []byte) error { o.m[k] = b; return nil }
func (o *objects) Get(_ context.Context, k string) ([]byte, error) { return o.m[k], nil }
func (o *objects) Delete(_ context.Context, k string) error        { delete(o.m, k); return nil }

func timeline(t *testing.T, e *env, caseID, typ string) int {
	t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), "SELECT count(*) FROM case_events WHERE case_id = $1 AND type = $2",
		caseID, typ).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// SAF-BR-13 (TSD §5.7, §13.4): evidence is copied when the case opens, retried until done,
// copied again at trip end, and every read is in the timeline.
func TestEvidenceCapture(t *testing.T) {
	e := setup(t)
	src, objs := &sources{fail: 1, trips: map[string]bool{}}, &objects{m: map[string][]byte{}}
	e.svc.Sources, e.svc.Objects = src, objs
	ctx := context.Background()
	trip, rider, _ := e.trip("IN_PROGRESS")
	src.trips[trip] = true
	c, _, err := e.svc.RaiseSos(ctx, trip, rider, "RIDER", nil)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := e.svc.CaptureDue(ctx); n != 0 {
		t.Fatal("captured while trip was down")
	}
	if n, _ := e.svc.CaptureDue(ctx); n != 0 {
		t.Fatal("retried before the backoff")
	}
	e.clk.Advance(11 * time.Second)
	if n, err := e.svc.CaptureDue(ctx); n != 1 || err != nil {
		t.Fatalf("retry: %d %v", n, err)
	}
	if err := e.svc.TripEnded(ctx, trip, e.clk.Now(), 42); err != nil {
		t.Fatal(err)
	}
	if n, err := e.svc.CaptureDue(ctx); n != 1 || err != nil {
		t.Fatalf("trip end: %d %v", n, err)
	}
	if _, _, err := e.svc.Evidence(ctx, c.ID); apperr.KindOf(err) != apperr.PermissionDenied {
		t.Fatalf("read without a staff caller: %v", err)
	}
	items, purged, err := e.svc.Evidence(staff("agent-1", domain.RoleAgent), c.ID)
	if err != nil || purged != nil || len(items) != 4 {
		t.Fatalf("evidence: %d items, purged %v, %v", len(items), purged, err)
	}
	if items[3].Source != domain.SourceTrace || items[3].Phase != domain.PhaseTripEnd || len(items[3].Content) == 0 ||
		len(items[3].SHA256Hex()) != 64 {
		t.Fatalf("last item %+v", items[3].Item)
	}
	if timeline(t, e, c.ID, "EVIDENCE_CAPTURED") != 4 || timeline(t, e, c.ID, "EVIDENCE_READ") != 1 {
		t.Fatal("timeline lacks the captures or the read")
	}

	// A trip that trip does not know ends the capture with a note instead of retrying forever.
	trip2, rider2, _ := e.trip("IN_PROGRESS")
	c2, _, _ := e.svc.RaiseSos(ctx, trip2, rider2, "RIDER", nil)
	if n, _ := e.svc.CaptureDue(ctx); n != 1 || timeline(t, e, c2.ID, "EVIDENCE_UNAVAILABLE") != 1 {
		t.Fatal("unknown trip not ended")
	}
}

// SAF-BR-13: a resolved case is purged after SAF-P-07 unless a legal hold stops it; holds are
// for the safety lead and are reviewed after SAF-P-08.
func TestRetentionAndLegalHolds(t *testing.T) {
	e := setup(t)
	src, objs := &sources{trips: map[string]bool{}}, &objects{m: map[string][]byte{}}
	e.svc.Sources, e.svc.Objects = src, objs
	ctx, lead, agent := context.Background(), staff("lead-1", domain.RoleLead), staff("agent-1", domain.RoleAgent)
	trip, rider, _ := e.trip("COMPLETED")
	src.trips[trip] = true
	c, _, _ := e.svc.RaiseSos(ctx, trip, rider, "RIDER", nil)
	if _, err := e.svc.CaptureDue(ctx); err != nil {
		t.Fatal(err)
	}
	flags, _ := store.CaseFlags(ctx, e.pool, c.ID)
	if _, err := e.svc.ClearFlag(lead, flags[0].ID, "spoke to both"); err != nil {
		t.Fatal(err)
	}
	resolved, err := e.svc.Resolve(lead, c.ID, "NO_ISSUE", false)
	if err != nil || resolved.PurgeAfter == nil || resolved.PurgeAfter.Sub(*resolved.ResolvedAt) != domain.DefaultParams().EvidenceRetention {
		t.Fatalf("resolve: %+v %v", resolved, err)
	}

	if _, err := e.svc.PlaceHold(agent, c.ID, "police request", "IPD-1"); apperr.ReasonOf(err) != domain.ReasonLeadOnly {
		t.Fatalf("agent placed a hold: %v", err)
	}
	h, err := e.svc.PlaceHold(lead, c.ID, "police request", "IPD-1")
	if err != nil {
		t.Fatal(err)
	}
	e.clk.Advance(domain.DefaultParams().EvidenceRetention + time.Hour)
	if n, err := e.svc.PurgeDue(ctx); n != 0 || err != nil {
		t.Fatalf("purged under a hold: %d %v", n, err)
	}
	if due, _ := e.svc.Holds(lead, true, ""); len(due) != 1 {
		t.Fatalf("hold not due a review: %+v", due)
	}
	if h, err = e.svc.RenewHold(lead, h.ID, "investigation open"); err != nil || !h.ReviewBy.After(e.clk.Now()) {
		t.Fatalf("renew: %+v %v", h, err)
	}
	if _, err := e.svc.LiftHold(lead, h.ID, "case closed by police"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.LiftHold(lead, h.ID, "again"); apperr.ReasonOf(err) != domain.ReasonHoldLifted {
		t.Fatalf("lifted twice: %v", err)
	}
	if n, err := e.svc.PurgeDue(ctx); n != 1 || err != nil {
		t.Fatalf("purge: %d %v", n, err)
	}
	got, _ := store.GetCase(ctx, e.pool, c.ID, false)
	if got.Purged == nil || got.TripID != "" || got.RiderID != "" || got.DriverID != "" || got.Kind != "SOS" ||
		got.Resolution != "NO_ISSUE" || len(objs.m) != 0 {
		t.Fatalf("after purge: %+v, %d objects", got, len(objs.m))
	}
	if items, purged, err := e.svc.Evidence(agent, c.ID); err != nil || purged == nil || len(items) != 0 {
		t.Fatalf("purged evidence: %d %v %v", len(items), purged, err)
	}
	if _, err := e.svc.PlaceHold(lead, c.ID, "late request", ""); apperr.ReasonOf(err) != domain.ReasonCasePurged {
		t.Fatalf("hold on a purged case: %v", err)
	}
}
