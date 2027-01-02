package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/params"
	"github.com/h2a26/go/internal/pgdb/pgtest"
	"github.com/h2a26/go/services/trip/internal/adapters/devpricing"
	"github.com/h2a26/go/services/trip/internal/adapters/postgres"
	"github.com/h2a26/go/services/trip/internal/app"
	"github.com/h2a26/go/services/trip/internal/domain"
	"github.com/h2a26/go/services/trip/migrations"
)

// The owner's rule of 2027-01-02: the waiting time can change at any moment, and no trip that is
// booked by then notices. The next booking has the new time.
func TestAChangeOfTheRulesLeavesBookedTripsAlone(t *testing.T) {
	pool := pgtest.Pool(t, migrations.FS)
	ctx := context.Background()
	clk := clock.NewFake(time.Now().UTC().Truncate(time.Millisecond))
	store := &params.Store{Pool: pool, Service: "trip", Clock: clk}
	set := params.Register(store, params.Def[domain.Params]{Name: "trip", FourEyes: true, Default: domain.DefaultParams,
		Validate: params.Validator(domain.Params.Validate),
		Stamp:    func(p *domain.Params, v params.Version) { p.Version, p.Ref = int(v.Number), v.Ref }})
	if err := store.Start(ctx); err != nil {
		t.Fatal(err)
	}
	p := devpricing.Pricing{Clock: clk, Regions: 6}
	svc := app.New(app.Deps{Store: postgres.Store{Pool: pool}, Quotes: p, Fees: p, Fares: p, Clock: clk, ParamSet: set})

	waiting := func(driver string) *domain.Trip {
		t.Helper()
		tr := book(t, svc)
		if _, err := svc.AssignDriver(ctx, tr.ID, 1, "o-"+driver, driver, driver, 300); err != nil {
			t.Fatal(err)
		}
		got, err := svc.MarkArrived(ctx, tr.ID, driver)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	change := func(patch string) {
		t.Helper()
		rec, err := store.Propose(ctx, "alice", params.Proposal{Name: "trip", Patch: []byte(patch), Reason: "test"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Approve(ctx, "bob", "trip", "", rec.Version); err != nil {
			t.Fatal(err)
		}
		if err := store.Load(ctx); err != nil {
			t.Fatal(err)
		}
	}
	free := func(tr *domain.Trip) time.Duration {
		t.Helper()
		w := svc.Waiting(ctx, tr)
		if w == nil {
			t.Fatal("no waiting clock")
		}
		return w.PaidFrom.Sub(w.StartedAt)
	}

	const d1, d2 = "0190a0a0-0000-7000-8000-000000000001", "0190a0a0-0000-7000-8000-000000000002"
	before := waiting(d1)
	if before.ParamsVersion != "trip@/v1" || free(before) != 3*time.Minute {
		t.Fatalf("booked at %q with %v", before.ParamsVersion, free(before))
	}
	change(`{"WaitingGrace": "1m", "NoShowWait": "2m"}`)
	after := waiting(d2)
	if after.ParamsVersion != "trip@/v2" || free(after) != time.Minute {
		t.Fatalf("the next booking: %q with %v", after.ParamsVersion, free(after))
	}
	if got, err := svc.GetTrip(ctx, before.ID); err != nil || free(got) != 3*time.Minute {
		t.Fatalf("the clock of a waiting driver moved: %v %v", free(got), err)
	}
	// Two minutes on, the new no-show time is over and the old one is not.
	clk.Advance(2 * time.Minute)
	if _, err := svc.CancelTrip(ctx, before.ID, domain.ActorDriver, d1, domain.ReasonNoShow, nil); err == nil {
		t.Fatal("a no-show by rules the rider was not booked with")
	}
	if _, err := svc.CancelTrip(ctx, after.ID, domain.ActorDriver, d2, domain.ReasonNoShow, nil); err != nil {
		t.Fatal(err)
	}
	// Four minutes waited: one of them is paid, by the three minutes of the booking.
	clk.Advance(2 * time.Minute)
	if _, err := svc.StartTrip(ctx, before.ID, d1); err != nil {
		t.Fatal(err)
	}
	change(`{"WaitingGrace": "0s"}`)
	clk.Advance(10 * time.Minute)
	if _, err := svc.CompleteTrip(ctx, before.ID, d1, 1, domain.LatLng{}); err != nil {
		t.Fatal(err)
	}
	if err := svc.FinalizeFare(ctx, before.ID); err != nil {
		t.Fatal(err)
	}
	got, err := svc.GetTrip(ctx, before.ID)
	if err != nil || got.FareWaitingS != 60 || got.ParamsVersion != "trip@/v1" {
		t.Fatalf("billed %d s by %q: %v", got.FareWaitingS, got.ParamsVersion, err)
	}
}
