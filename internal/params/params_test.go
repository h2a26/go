package params_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	paramsv1 "github.com/h2a26/go/gen/rh/params/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/params"
	"github.com/h2a26/go/internal/pgdb/pgtest"
)

type testParams struct {
	Version  string
	Timeout  time.Duration
	Limit    int
	PerTier  map[string]time.Duration
	Disabled bool
	Ref      string `json:"-"` // stamped, never stored or proposed
}

func defaults() testParams {
	return testParams{Timeout: 3 * time.Minute, Limit: 20, PerTier: map[string]time.Duration{"car": 12 * time.Minute}}
}

func validate(p testParams) error {
	if p.Limit <= 0 || p.Timeout <= 0 {
		return errors.New("limit and timeout must be positive")
	}
	return nil
}

func TestRefRoundTrips(t *testing.T) {
	ref := params.Ref("pricing", "KUL", 7)
	if ref != "pricing@KUL/v7" {
		t.Fatal(ref)
	}
	n, s, v, err := params.ParseRef(ref)
	if err != nil || n != "pricing" || s != "KUL" || v != 7 {
		t.Fatal(n, s, v, err)
	}
	if _, _, _, err := params.ParseRef("dispatch@/v1"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "x", "x@/v0", "x@/vz", "@/v1"} {
		if _, _, _, err := params.ParseRef(bad); err == nil {
			t.Fatal("parsed", bad)
		}
	}
}

func TestSchemaIsEveryServicesMigration(t *testing.T) {
	files, _ := filepath.Glob("../../services/*/migrations/*_param_sets.sql")
	if len(files) < 7 {
		t.Fatalf("%d services carry param_sets, want the 7 owners (ADR-0018)", len(files))
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil || string(b) != params.Schema {
			t.Errorf("%s differs from internal/params/schema.sql", f)
		}
	}
}

type harness struct {
	store  *params.Store
	set    *params.Set[testParams]
	clock  *clock.Fake
	events []*paramsv1.ParamsActivated
}

func start(t *testing.T) *harness {
	t.Helper()
	pool := pgtest.Pool(t, fstest.MapFS{"0001_param_sets.sql": {Data: []byte(params.Schema)}})
	h := &harness{clock: clock.NewFake(time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC))}
	h.store = &params.Store{Pool: pool, Service: "dispatch", Clock: h.clock,
		Emit: func(_ context.Context, _ pgx.Tx, ev *paramsv1.ParamsActivated) error {
			h.events = append(h.events, ev)
			return nil
		}}
	h.set = params.Register(h.store, params.Def[testParams]{Name: "dispatch", FourEyes: true, Default: defaults,
		Validate: validate, Stamp: func(p *testParams, v params.Version) { p.Version, p.Ref = v.Ref, v.Ref }})
	if err := h.store.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestFourEyesLifecycle(t *testing.T) {
	h := start(t)
	ctx := context.Background()
	p, v := h.set.Get()
	if v.Ref != "dispatch@/v1" || p.Version != "dispatch@/v1" || p.Limit != 20 {
		t.Fatalf("seeded %+v %+v", p, v)
	}

	// An invalid proposal and an unknown field are refused.
	if _, err := h.store.Propose(ctx, "alice", params.Proposal{Name: "dispatch", Patch: []byte(`{"Limit": 0}`), Reason: "x"}); apperr.ReasonOf(err) != params.ReasonInvalid {
		t.Fatalf("invalid proposal: %v", err)
	}
	if _, err := h.store.Propose(ctx, "alice", params.Proposal{Name: "dispatch", Patch: []byte(`{"Limitt": 5}`), Reason: "x"}); apperr.ReasonOf(err) != params.ReasonInvalid {
		t.Fatalf("typo proposal: %v", err)
	}
	// The stamped reference is not part of the body: a proposal cannot set it.
	if _, err := h.store.Propose(ctx, "alice", params.Proposal{Name: "dispatch", Patch: []byte(`{"Ref": "dispatch@/v9"}`), Reason: "x"}); apperr.ReasonOf(err) != params.ReasonInvalid {
		t.Fatalf("ref proposal: %v", err)
	}
	if p.Ref != "dispatch@/v1" {
		t.Fatalf("ref not stamped: %+v", p)
	}

	rec, err := h.store.Propose(ctx, "alice", params.Proposal{Name: "dispatch",
		Patch: []byte(`{"timeout": "90s", "PerTier": {"car_xl": "15m"}}`), Reason: "shorter search in KUL"})
	if err != nil || rec.Version != 2 || rec.State != params.Pending || rec.BaseVersion != 1 {
		t.Fatalf("proposal %+v %v", rec, err)
	}
	// The proposer cannot approve their own four-eyes set.
	if _, err := h.store.Approve(ctx, "alice", "dispatch", "", 2); apperr.ReasonOf(err) != params.ReasonFourEyes {
		t.Fatalf("self-approval: %v", err)
	}
	if _, v := h.set.Get(); v.Number != 1 {
		t.Fatal("self-approval activated")
	}
	rec, err = h.store.Approve(ctx, "bob", "dispatch", "", 2)
	if err != nil || rec.State != params.Active || rec.DecidedBy != "bob" {
		t.Fatalf("approval %+v %v", rec, err)
	}
	p, v = h.set.Get()
	if v.Ref != "dispatch@/v2" || p.Version != "dispatch@/v2" || p.Timeout != 90*time.Second || p.Limit != 20 ||
		p.PerTier["car"] != 12*time.Minute || p.PerTier["car_xl"] != 15*time.Minute {
		t.Fatalf("active %+v %+v", p, v)
	}
	if len(h.events) != 1 || h.events[0].GetVersionRef() != "dispatch@/v2" || h.events[0].GetProposedBy() != "alice" ||
		h.events[0].GetApprovedBy() != "bob" {
		t.Fatalf("events %v", h.events)
	}
	// Replay reads the superseded version.
	if old, err := h.set.AtRef(ctx, "dispatch@/v1"); err != nil || old.Timeout != 3*time.Minute || old.Version != "dispatch@/v1" {
		t.Fatalf("replay %+v %v", old, err)
	}
	// A decided version cannot be approved again.
	if _, err := h.store.Approve(ctx, "carol", "dispatch", "", 2); apperr.ReasonOf(err) != params.ReasonNotPending {
		t.Fatalf("re-approval: %v", err)
	}
	// Versions are immutable in the database too.
	if _, err := h.store.Pool.Exec(ctx, `UPDATE param_sets SET body = '{}' WHERE version = 1`); err == nil {
		t.Fatal("body edited")
	}
	if _, err := h.store.Pool.Exec(ctx, `DELETE FROM param_sets`); err == nil {
		t.Fatal("versions deleted")
	}
}

func TestStaleAndScheduledProposals(t *testing.T) {
	h := start(t)
	ctx := context.Background()
	a, err := h.store.Propose(ctx, "alice", params.Proposal{Name: "dispatch", Patch: []byte(`{"Limit": 25}`), Reason: "a"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := h.store.Propose(ctx, "carol", params.Proposal{Name: "dispatch", Patch: []byte(`{"Limit": 30}`), Reason: "b",
		ActivateAt: h.clock.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.Approve(ctx, "bob", "dispatch", "", b.Version); err != nil {
		t.Fatal(err)
	}
	if r, _ := h.store.Get(ctx, "dispatch", "", b.Version); r.State != params.Scheduled {
		t.Fatalf("scheduled: %+v", r)
	}
	// Not due yet.
	if err := h.store.ActivateDue(ctx); err != nil {
		t.Fatal(err)
	}
	if _, v := h.set.Get(); v.Number != 1 {
		t.Fatal("activated early")
	}
	// a activates first, so b (made against v1) would undo it: rejected when due.
	if _, err := h.store.Approve(ctx, "bob", "dispatch", "", a.Version); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(2 * time.Hour)
	if err := h.store.ActivateDue(ctx); err != nil {
		t.Fatal(err)
	}
	if p, v := h.set.Get(); v.Number != a.Version || p.Limit != 25 {
		t.Fatalf("active %+v %+v", p, v)
	}
	if r, _ := h.store.Get(ctx, "dispatch", "", b.Version); r.State != params.Rejected || r.DecisionReason == "" {
		t.Fatalf("stale scheduled: %+v", r)
	}

	// A pending proposal against an old base is refused on approval.
	c, _ := h.store.Propose(ctx, "alice", params.Proposal{Name: "dispatch", Patch: []byte(`{"Limit": 40}`), Reason: "c"})
	d, _ := h.store.Propose(ctx, "alice", params.Proposal{Name: "dispatch", Patch: []byte(`{"Limit": 50}`), Reason: "d"})
	if _, err := h.store.Approve(ctx, "bob", "dispatch", "", d.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.Approve(ctx, "bob", "dispatch", "", c.Version); apperr.ReasonOf(err) != params.ReasonStale {
		t.Fatalf("stale approval: %v", err)
	}
	if _, err := h.store.Reject(ctx, "alice", "dispatch", "", c.Version, "superseded by d"); err != nil {
		t.Fatal(err)
	}
}

func TestAnotherPodPicksUpAnActivation(t *testing.T) {
	h := start(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	other := &params.Store{Pool: h.store.Pool, Service: "dispatch", Clock: h.clock, Refresh: time.Hour}
	set := params.Register(other, params.Def[testParams]{Name: "dispatch", FourEyes: true, Default: defaults, Validate: validate})
	if err := other.Start(ctx); err != nil {
		t.Fatal(err)
	}
	go func() { _ = other.Run(ctx) }()
	time.Sleep(200 * time.Millisecond) // LISTEN in place
	rec, _ := h.store.Propose(ctx, "alice", params.Proposal{Name: "dispatch", Patch: []byte(`{"Limit": 9}`), Reason: "x"})
	if _, err := h.store.Approve(ctx, "bob", "dispatch", "", rec.Version); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for set.Value().Limit != 9 {
		if time.Now().After(deadline) {
			t.Fatal("the other pod did not reload on NOTIFY")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Change refuses a proposal as a change from the active version, and never runs on
// stored versions.
func TestChangeRefusesAgainstActive(t *testing.T) {
	pool := pgtest.Pool(t, fstest.MapFS{"0001_param_sets.sql": {Data: []byte(params.Schema)}})
	store := &params.Store{Pool: pool, Service: "dispatch", Clock: clock.NewFake(time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)),
		Emit: func(context.Context, pgx.Tx, *paramsv1.ParamsActivated) error { return nil }}
	params.Register(store, params.Def[testParams]{Name: "dispatch", FourEyes: true, Default: defaults, Validate: validate,
		Change: func(active, next testParams) error {
			if next.Limit < active.Limit {
				return errors.New("Limit only grows")
			}
			return nil
		}})
	ctx := context.Background()
	if err := store.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Propose(ctx, "alice", params.Proposal{Name: "dispatch", Patch: []byte(`{"Limit": 10}`), Reason: "x"}); apperr.ReasonOf(err) != params.ReasonInvalid {
		t.Fatalf("shrinking proposal: %v", err)
	}
	if _, err := store.Propose(ctx, "alice", params.Proposal{Name: "dispatch", Patch: []byte(`{"Limit": 30}`), Reason: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Approve(ctx, "bob", "dispatch", "", 2); err != nil {
		t.Fatal(err)
	}
}
