package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/services/trust-safety/internal/app"
	"github.com/h2a26/go/services/trust-safety/internal/domain"
	"github.com/h2a26/go/services/trust-safety/internal/store"
)

type routes struct{ poly string }

func (r routes) Planned(context.Context, string) (string, error) { return r.poly, nil }

func caseOf(t *testing.T, e *env, id string) store.Case {
	t.Helper()
	c, err := store.GetCase(context.Background(), e.pool, id, false)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TSD §13.6: a started trip is put under ride check once, re-keyed by driver, and taken off
// when it ends.
func TestRideTrips(t *testing.T) {
	e := setup(t)
	e.svc.Routes = routes{poly: "_p~iF~ps|U_ulLnnqC"}
	ctx := context.Background()
	trip, rider, driver := e.trip("IN_PROGRESS")
	for range 2 {
		if err := e.svc.TripStarted(ctx, trip, driver, e.clk.Now()); err != nil {
			t.Fatal(err)
		}
	}
	got, err := e.svc.RideTrips(ctx)
	if err != nil || len(got) != 1 || got[0].RiderID != rider || got[0].Polyline == "" {
		t.Fatalf("ride trips %+v, %v", got, err)
	}
	if n := count(t, e.pool, "rh.safety.v1.RideTripStarted"); n != 1 {
		t.Fatalf("%d RideTripStarted", n)
	}
	for range 2 {
		if err := e.svc.TripFinished(ctx, trip, e.clk.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := e.svc.RideTrips(ctx); len(got) != 0 || count(t, e.pool, "rh.safety.v1.RideTripEnded") != 1 {
		t.Fatalf("not ended once: %+v", got)
	}
}

// SAF-FR-05, §5.3: both parties are asked; one prompt per kind and trip in 10 min; OK closes
// the check, NEED_HELP opens a P1 case at once; only the trip's parties may answer.
func TestRideCheckAnswers(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	trip, rider, driver := e.trip("IN_PROGRESS")
	sent, err := e.svc.PromptRideCheck(ctx, trip, rider, driver, domain.CheckLongStop)
	if err != nil || !sent {
		t.Fatalf("prompt: %v %v", sent, err)
	}
	if n := count(t, e.pool, "rh.device.v1.OutboundMessage"); n != 2 {
		t.Fatalf("%d prompts, want one per party", n)
	}
	e.clk.Advance(9 * time.Minute)
	if sent, _ := e.svc.PromptRideCheck(ctx, trip, rider, driver, domain.CheckLongStop); sent {
		t.Fatal("a second long-stop prompt within 10 min")
	}
	if sent, _ := e.svc.PromptRideCheck(ctx, trip, rider, driver, domain.CheckRouteDeviation); !sent {
		t.Fatal("a deviation prompt was held back by the long stop's")
	}
	var stop, dev string
	if err := e.pool.QueryRow(ctx, `SELECT
		(SELECT id::text FROM ride_checks WHERE trip_id = $1 AND kind = 'LONG_STOP'),
		(SELECT id::text FROM ride_checks WHERE trip_id = $1 AND kind = 'ROUTE_DEVIATION')`, trip).Scan(&stop, &dev); err != nil {
		t.Fatal(err)
	}

	if _, err := e.svc.RespondRideCheck(ctx, stop, rider, "MAYBE"); apperr.KindOf(err) != apperr.Invalid {
		t.Fatalf("bad answer: %v", err)
	}
	if _, err := e.svc.RespondRideCheck(ctx, stop, uuid.NewString(), domain.AnswerOK); apperr.ReasonOf(err) != domain.ReasonCheckNotFound {
		t.Fatalf("a stranger answered: %v", err)
	}
	if id, err := e.svc.RespondRideCheck(ctx, stop, rider, domain.AnswerOK); err != nil || id != "" {
		t.Fatalf("OK: %q %v", id, err)
	}
	if c, _ := store.GetCheck(ctx, e.pool, stop, false); c.Closed == nil || c.RiderAnswer != domain.AnswerOK {
		t.Fatalf("OK did not close the check: %+v", c)
	}

	caseID, err := e.svc.RespondRideCheck(ctx, dev, rider, domain.AnswerNeedHelp)
	if err != nil || caseID == "" {
		t.Fatalf("NEED_HELP: %q %v", caseID, err)
	}
	if c := caseOf(t, e, caseID); c.Kind != domain.KindRideCheck || c.Priority != 1 || c.TripID != trip {
		t.Fatalf("case %+v", c)
	}
	again, err := e.svc.RespondRideCheck(ctx, dev, driver, domain.AnswerOK)
	if err != nil || again != caseID || timeline(t, e, caseID, "RIDE_CHECK_ANSWER") != 1 {
		t.Fatalf("a later answer: %q %v", again, err)
	}
	if count(t, e.pool, "rh.safety.v1.RideCheckEscalated") != 1 || count(t, e.pool, "rh.safety.v1.RiskFlagged") != 0 {
		t.Fatal("escalation events wrong: one RideCheckEscalated and no risk flag expected")
	}
	if len(e.pages.got) != 2 {
		t.Fatalf("a P1 pages on-call and the lead, got %v", e.pages.got)
	}
}

// SAF-FR-05: no answer from either party within 60 s escalates: P2 by day, P1 at night.
func TestRideCheckSilence(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		at   time.Time
		want int
	}{
		{"day", time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC), 2},    // 14:00 in Malaysia
		{"night", time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC), 1}, // 23:00 in Malaysia
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			e.clk = clock.NewFake(tc.at)
			e.svc.Clock = e.clk
			trip, rider, driver := e.trip("IN_PROGRESS")
			if _, err := e.svc.PromptRideCheck(ctx, trip, rider, driver, domain.CheckRouteDeviation); err != nil {
				t.Fatal(err)
			}
			e.clk.Advance(domain.RideCheckAnswer)
			if n, err := e.svc.SweepRideChecks(ctx); err != nil || n != 0 {
				t.Fatalf("escalated at the deadline: %d %v", n, err)
			}
			e.clk.Advance(time.Second)
			if n, err := e.svc.SweepRideChecks(ctx); err != nil || n != 1 {
				t.Fatalf("not escalated: %d %v", n, err)
			}
			var caseID string
			if err := e.pool.QueryRow(ctx, `SELECT escalated_case_id::text FROM ride_checks WHERE trip_id = $1`, trip).Scan(&caseID); err != nil {
				t.Fatal(err)
			}
			if c := caseOf(t, e, caseID); c.Priority != tc.want {
				t.Fatalf("priority %d, want %d", c.Priority, tc.want)
			}
			if n, _ := e.svc.SweepRideChecks(ctx); n != 0 {
				t.Fatal("escalated twice")
			}
		})
	}
}

var _ app.Routes = routes{}

// SAF-BR-18: at night or off the planned road, a driver's OK does not answer for the rider.
func TestDriverDoesNotAnswerForTheRider(t *testing.T) {
	ctx := context.Background()
	day := time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)    // 14:00 in Malaysia
	night := time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC) // 23:00 in Malaysia
	for _, tc := range []struct {
		name, kind string
		at         time.Time
		rider      string
		want       int // cases
	}{
		{"day stop", domain.CheckLongStop, day, "", 0},
		{"night stop", domain.CheckLongStop, night, "", 1},
		{"day, off the road", domain.CheckRouteDeviation, day, "", 1},
		{"night stop, the rider answers", domain.CheckLongStop, night, domain.AnswerOK, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			e.clk = clock.NewFake(tc.at)
			e.svc.Clock = e.clk
			trip, rider, driver := e.trip("ON_TRIP")
			if sent, err := e.svc.PromptRideCheck(ctx, trip, rider, driver, tc.kind); err != nil || !sent {
				t.Fatalf("prompt %v %v", sent, err)
			}
			var id string
			if err := e.pool.QueryRow(ctx, `SELECT id::text FROM ride_checks WHERE trip_id = $1`, trip).Scan(&id); err != nil {
				t.Fatal(err)
			}
			if _, err := e.svc.RespondRideCheck(ctx, id, driver, domain.AnswerOK); err != nil {
				t.Fatal(err)
			}
			if tc.rider != "" {
				if _, err := e.svc.RespondRideCheck(ctx, id, rider, tc.rider); err != nil {
					t.Fatal(err)
				}
			}
			e.clk.Advance(61 * time.Second)
			if n, err := e.svc.SweepRideChecks(ctx); err != nil || n != tc.want {
				t.Fatalf("%d cases, %v; want %d", n, err, tc.want)
			}
			if c, _ := store.GetCheck(ctx, e.pool, id, false); tc.want == 1 && timeline(t, e, c.CaseID, "RIDE_CHECK_ANSWER") != 1 {
				t.Fatal("the team does not see that the driver answered")
			}
		})
	}
}

// SAF-BR-19: help after the time is up raises the open case to P1 and pages once; help on a
// case the team has closed opens a new one; help counts after an OK.
func TestLateHelp(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.clk = clock.NewFake(time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)) // 14:00 in Malaysia
	e.svc.Clock = e.clk
	trip, rider, driver := e.trip("ON_TRIP")
	if sent, err := e.svc.PromptRideCheck(ctx, trip, rider, driver, domain.CheckLongStop); err != nil || !sent {
		t.Fatalf("prompt %v %v", sent, err)
	}
	var id string
	if err := e.pool.QueryRow(ctx, `SELECT id::text FROM ride_checks WHERE trip_id = $1`, trip).Scan(&id); err != nil {
		t.Fatal(err)
	}
	e.clk.Advance(61 * time.Second)
	if n, err := e.svc.SweepRideChecks(ctx); err != nil || n != 1 {
		t.Fatalf("sweep %d %v", n, err)
	}
	paged := len(e.pages.got)
	if _, err := e.svc.RespondRideCheck(ctx, id, rider, domain.AnswerOK); err != nil {
		t.Fatal(err)
	}
	var first string
	for range 2 { // the app retries
		var err error
		if first, err = e.svc.RespondRideCheck(ctx, id, rider, domain.AnswerNeedHelp); err != nil {
			t.Fatal(err)
		}
	}
	c := caseOf(t, e, first)
	if c.Priority != 1 || !c.AckBy.After(e.clk.Now()) || timeline(t, e, first, "PRIORITY_RAISED") != 1 {
		t.Fatalf("not raised to P1 once: %+v", c)
	}
	if n := len(e.pages.got) - paged; n != 2 {
		t.Fatalf("%d pages, want the on-call queue and the lead once", n)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE cases SET state = 'RESOLVED', resolved_at = now(), resolution_code = 'FALSE_ALARM' WHERE id = $1`, first); err != nil {
		t.Fatal(err)
	}
	second, err := e.svc.RespondRideCheck(ctx, id, driver, domain.AnswerNeedHelp)
	if err != nil || second == first || caseOf(t, e, second).Priority != 1 {
		t.Fatalf("help on a closed case: %q %v", second, err)
	}
}
