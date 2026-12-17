//go:build integration

package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/services/trust-safety/internal/app"
	"github.com/h2a26/go/services/trust-safety/internal/domain"
	"github.com/h2a26/go/services/trust-safety/internal/store"
)

// openCases counts the open cases of a kind about the driver.
func openCases(t *testing.T, e *env, kind, driverID string) []store.Case {
	t.Helper()
	cs, err := store.ListCases(context.Background(), e.pool, false, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.Case
	for _, c := range cs {
		if c.Kind == kind && c.DriverID == driverID {
			out = append(out, c)
		}
	}
	return out
}

// SAF-BR-01: mock pings open one FRAUD case and hold the driver; CheckRisk denies going
// online until the flag is cleared; without MockSuspends only the case opens.
func TestMockLocation(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	driver := uuid.NewString()
	for range 2 {
		if err := e.svc.MockLocation(ctx, driver); err != nil {
			t.Fatal(err)
		}
	}
	cs := openCases(t, e, domain.KindFraud, driver)
	if len(cs) != 1 || cs[0].Signal != domain.SignalMock || cs[0].Priority != 3 || openFlags(t, e, driver) != 1 {
		t.Fatalf("cases %+v, flags %d", cs, openFlags(t, e, driver))
	}
	if d, reasons, err := e.svc.CheckRisk(ctx, domain.SubjectDriver, driver, "", "GO_ONLINE"); err != nil || d != "DENY" ||
		len(reasons) != 1 || reasons[0] != domain.FlagMockLocation {
		t.Fatalf("CheckRisk %s %v %v", d, reasons, err)
	}
	if count(t, e.pool, "rh.safety.v1.RiskFlagged") != 1 {
		t.Fatal("no RiskFlagged for driver-supply")
	}

	other := uuid.NewString()
	e.svc.Rules.MockSuspends = false
	if err := e.svc.MockLocation(ctx, other); err != nil {
		t.Fatal(err)
	}
	if len(openCases(t, e, domain.KindFraud, other)) != 1 || openFlags(t, e, other) != 0 {
		t.Fatal("without MockSuspends: want the case only")
	}
}

// SAF-BR-02: impossible speed opens a FRAUD case for review only, once while open.
func TestImpossibleSpeed(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	driver := uuid.NewString()
	for range 2 {
		if err := e.svc.ImpossibleSpeed(ctx, driver); err != nil {
			t.Fatal(err)
		}
	}
	cs := openCases(t, e, domain.KindFraud, driver)
	if len(cs) != 1 || cs[0].Signal != domain.SignalSpeed || openFlags(t, e, driver) != 0 {
		t.Fatalf("cases %+v, flags %d", cs, openFlags(t, e, driver))
	}
	if err := e.svc.MockLocation(ctx, driver); err != nil {
		t.Fatal(err)
	}
	if len(openCases(t, e, domain.KindFraud, driver)) != 2 {
		t.Fatal("another signal shares the speed case")
	}
}

// SAF-BR-07: trips ended far from the destination (or deviated, via ride check) count; the
// rule set's count opens one QUALITY_REVIEW about the driver.
func TestFlaggedTrips(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	dropoff := geo.Point{Lat: 3.1390, Lng: 101.6869}
	near, far := geo.Point{Lat: 3.1390 + 0.005, Lng: 101.6869}, geo.Point{Lat: 3.1390 + 0.02, Lng: 101.6869} // ~0.55, ~2.2 km
	driver := uuid.NewString()
	end := func(at geo.Point) {
		t.Helper()
		trip := uuid.NewString()
		e.trips.m[trip] = completedTrip(driver, dropoff)
		if err := e.svc.TripCompleted(ctx, trip, driver, &at); err != nil {
			t.Fatal(err)
		}
		if err := e.svc.TripCompleted(ctx, trip, driver, &at); err != nil { // a redelivery
			t.Fatal(err)
		}
	}
	end(near)
	for range 3 {
		end(far)
	}
	trip, rider := uuid.NewString(), uuid.NewString()
	if _, err := e.svc.PromptRideCheck(ctx, trip, rider, driver, domain.CheckRouteDeviation); err != nil {
		t.Fatal(err)
	}
	if len(openCases(t, e, domain.KindQuality, driver)) != 0 {
		t.Fatal("review opened at 4 trips")
	}
	end(far)
	if cs := openCases(t, e, domain.KindQuality, driver); len(cs) != 1 {
		t.Fatalf("review at 5 trips: %+v", cs)
	}
	end(far)
	if cs := openCases(t, e, domain.KindQuality, driver); len(cs) != 1 {
		t.Fatalf("a second review: %+v", cs)
	}
	e.clk.Advance(100 * 24 * time.Hour)
	if n, err := e.svc.PurgeSignals(ctx); err != nil || n != 6 {
		t.Fatalf("purged %d %v", n, err)
	}
}

// Threat model TM-10: the rule set's count of a rider's cancels after assignment with one
// driver opens a FRAUD case about both and blocks the pair.
func TestCancelToLocate(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	rider, driver := uuid.NewString(), uuid.NewString()
	cancel := func() {
		t.Helper()
		trip := uuid.NewString()
		for range 2 { // a redelivery counts once
			if err := e.svc.RiderCancelled(ctx, trip, rider, driver); err != nil {
				t.Fatal(err)
			}
		}
	}
	cancel()
	cancel()
	if err := e.svc.RiderCancelled(ctx, uuid.NewString(), rider, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if bs, _ := e.svc.GetBlocks(ctx, rider); len(bs) != 0 {
		t.Fatalf("blocked at 2: %v", bs)
	}
	cancel()
	cs := openCases(t, e, domain.KindFraud, driver)
	if len(cs) != 1 || cs[0].RiderID != rider || cs[0].Signal != domain.SignalCancel {
		t.Fatalf("cases %+v", cs)
	}
	if bs, _ := e.svc.GetBlocks(ctx, rider); len(bs) != 1 || bs[0] != driver {
		t.Fatalf("blocks %v", bs)
	}
}

func completedTrip(driver string, dropoff geo.Point) app.Trip {
	return app.Trip{RiderID: uuid.NewString(), DriverID: driver, State: "COMPLETED", Dropoff: &dropoff}
}
