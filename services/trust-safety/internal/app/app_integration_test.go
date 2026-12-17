//go:build integration

package app_test

import (
	"context"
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
	m    map[string]app.Trip
	down bool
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
	e := &env{pool: pool, trips: &trips{m: map[string]app.Trip{}}, pages: &pages{}, clk: clock.NewFake(time.Now().UTC())}
	e.svc = &app.Service{Store: store.Store{Pool: pool}, Trips: e.trips, Pager: e.pages, Clock: e.clk,
		Params: domain.DefaultParams()}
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
	if err != nil || again.ID != c.ID || link2.Token == link.Token {
		t.Fatalf("second SOS: %+v %v", again, err)
	}
	if got, _ := e.svc.ResolveShareLink(ctx, link.Token); got.TripID != "" {
		t.Fatal("the replaced link still resolves")
	}
	if got, err := e.svc.ResolveShareLink(ctx, link2.Token); err != nil || got.TripID != trip || got.DriverID == "" || got.State == "" {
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
