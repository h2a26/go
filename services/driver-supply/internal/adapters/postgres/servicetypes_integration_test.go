package postgres_test

import (
	"context"
	"github.com/h2a26/go/internal/svctypes"
	"testing"
	"time"

	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/services/driver-supply/internal/adapters/postgres"
	"github.com/h2a26/go/services/driver-supply/internal/app"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

func row(t *testing.T, st app.ServiceTypes, tier string) domain.Held {
	t.Helper()
	for _, h := range st.Rows {
		if h.Tier == tier {
			return h
		}
	}
	t.Fatalf("no row for %s in %+v", tier, st.Rows)
	return domain.Held{}
}

// ratedRules asks Plus drivers for a rating, as SVC-P-05..07 will once drivers are rated.
func ratedRules() domain.ServiceRules {
	r := domain.DefaultServiceRules()
	plus := r.Cities[domain.AnyCity]["car_plus"]
	plus.MinRating, plus.MinRatedTrips, plus.MaxCancelRate = 4.85, 50, 0.05
	r.Cities[domain.AnyCity]["car_plus"] = plus
	return r
}

// SVC acceptance: a new driver with a Civic holds Just Go and Plus (decision S5).
func TestNewDriverHoldsPlus(t *testing.T) {
	e := setup(t)
	id, _ := e.onboardWith(t, domain.Today(e.clock.Now()).AddDays(365),
		app.NewVehicle{ModelID: "honda-civic", ColourCode: "GREY", Year: e.clock.Now().Year() - 1})
	st := must[app.ServiceTypes](t)(e.svc.GetServiceTypes(context.Background(), id))
	if !row(t, st, "car").Held || !row(t, st, "car_plus").Held {
		t.Fatalf("types of a new driver with a new Civic: %+v", st.Rows)
	}
}

// With driver rules, a Civic holds Just Go at first and Plus once the driver qualifies; the
// weekly run moves the driver in and out on quality; the online mask follows at once.
func TestServiceTypesLifecycle(t *testing.T) {
	e := setup(t)
	e.svc.Rules = ratedRules()
	ctx := context.Background()
	store := postgres.Store{Pool: e.pool}
	// Thursday 2026-12-10 12:00 MYT: the next run is Friday 04:00.
	e.clock.Advance(time.Date(2026, 12, 10, 12, 0, 0, 0, domain.MYT).Sub(e.clock.Now()))
	id, vid := e.onboardWith(t, domain.Today(e.clock.Now()).AddDays(365),
		app.NewVehicle{ModelID: "honda-civic", ColourCode: "GREY", Year: 2020})
	e.passLiveness(t, id, domain.LivenessPeriodic, "")

	vs := must[[]domain.Vehicle](t)(e.svc.ListVehicles(ctx, id))
	if v := vs[0]; v.Make != "Honda" || v.Seats != 4 || v.Colour != "Grey" || v.PictureKey != "honda-civic" ||
		len(v.Tiers) != 2 || v.Tiers[1] != "car_plus" {
		t.Fatalf("Civic from the catalog: %+v", v)
	}
	st := must[app.ServiceTypes](t)(e.svc.GetServiceTypes(ctx, id))
	if !row(t, st, "car").Held || row(t, st, "car_plus").Held {
		t.Fatalf("a new driver holds Just Go only: %+v", st.Rows)
	}
	if f := row(t, st, "car_plus").Failing; len(f) != 1 || f[0].Rule != domain.RuleRatedTrips {
		t.Fatalf("Plus reason: %+v", f)
	}
	if f := row(t, st, "car_xl").Failing; len(f) != 2 || f[0].Rule != domain.RuleSeats || f[1].Rule != domain.RuleModel {
		t.Fatalf("6 Seats reason: %+v", f)
	}
	if want := time.Date(2026, 12, 11, 4, 0, 0, 0, domain.MYT); !st.NextCheckAt.Equal(want) {
		t.Fatalf("next check %v", st.NextCheckAt)
	}

	o := must[app.Online](t)(e.goOnline(id, vid))
	snap := must[driverstate.Snapshot](t)(e.state.Get(ctx, id))
	if snap.TierMask != svctypes.Default().Mask("car") {
		t.Fatalf("online mask %b", snap.TierMask)
	}

	// Ratings arrive; nothing moves before the weekly run (SVC-BR-05).
	if err := store.SetQuality(ctx, id, domain.Quality{RatingAvg: 4.92, RatedTrips: 80, CancelRate: 0.01}, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if row(t, must[app.ServiceTypes](t)(e.svc.GetServiceTypes(ctx, id)), "car_plus").Held {
		t.Fatal("quality applied before the weekly run")
	}
	if r := must[app.WeeklyRunResult](t)(e.svc.RunServiceTypes(ctx)); !r.Ran {
		// Last due time (Friday 2026-12-04) has no run yet, so the first call runs it.
		t.Fatalf("first run: %+v", r)
	}
	if r := must[app.WeeklyRunResult](t)(e.svc.RunServiceTypes(ctx)); r.Ran {
		t.Fatal("ran twice for one due time")
	}
	st = must[app.ServiceTypes](t)(e.svc.GetServiceTypes(ctx, id))
	if !row(t, st, "car_plus").Held {
		t.Fatalf("Plus after the run: %+v", st.Rows)
	}
	snap = must[driverstate.Snapshot](t)(e.state.Get(ctx, id))
	if snap.TierMask != svctypes.Default().Mask("car", "car_plus") {
		t.Fatalf("mask did not follow: %b", snap.TierMask)
	}
	if e.count(t, `SELECT count(*) FROM outbox WHERE ce_type = 'rh.driversupply.v1.ServiceTypesChanged'`) < 1 ||
		e.count(t, `SELECT count(*) FROM online_sessions WHERE id = $1 AND tier_mask = 3`, o.SessionID) != 1 {
		t.Fatal("no ServiceTypesChanged event or session mask")
	}

	// The driver switches Plus off, then on.
	st = must[app.ServiceTypes](t)(e.svc.SetServiceTypeOff(ctx, id, "car_plus", true))
	if !row(t, st, "car_plus").SwitchedOff {
		t.Fatal("not switched off")
	}
	if snap = must[driverstate.Snapshot](t)(e.state.Get(ctx, id)); snap.TierMask != svctypes.Default().Mask("car") {
		t.Fatalf("mask after switching off: %b", snap.TierMask)
	}
	must[app.ServiceTypes](t)(e.svc.SetServiceTypeOff(ctx, id, "car_plus", false))

	// Just Go may be switched off too, as at Grab (decision S2, SVC-P-10)...
	st = must[app.ServiceTypes](t)(e.svc.SetServiceTypeOff(ctx, id, "car", true))
	if !row(t, st, "car").SwitchedOff || !st.CanSwitchOff["car"] {
		t.Fatalf("Just Go not switched off: %+v", st)
	}
	if snap = must[driverstate.Snapshot](t)(e.state.Get(ctx, id)); snap.TierMask != svctypes.Default().Mask("car_plus") {
		t.Fatalf("mask with Just Go off: %b", snap.TierMask)
	}
	// ...until ops lock it on in the driver's city: the switch is refused, and the driver
	// is switched back on at the next assessment.
	locked := ratedRules()
	kul := map[string]domain.TypeRule{}
	for k, v := range locked.For("KUL") {
		kul[k] = v
	}
	jg := kul["car"]
	jg.NoSwitchOff = true
	kul["car"] = jg
	locked.Cities["KUL"] = kul
	e.svc.Rules = locked
	if _, err := e.svc.SetServiceTypeOff(ctx, id, "car", true); reason(err) != app.ReasonCannotSwitchOff {
		t.Fatalf("switching off a locked type: %v", err)
	}
	st = must[app.ServiceTypes](t)(e.svc.GetServiceTypes(ctx, id))
	if row(t, st, "car").SwitchedOff || st.CanSwitchOff["car"] {
		t.Fatalf("locked type still off: %+v", st)
	}
	if snap = must[driverstate.Snapshot](t)(e.state.Get(ctx, id)); snap.TierMask != svctypes.Default().Mask("car", "car_plus") {
		t.Fatalf("mask after the lock: %b", snap.TierMask)
	}
	e.svc.Rules = ratedRules()

	// Rating falls below 4.85: out at the next weekly run, with the reason.
	if err := store.SetQuality(ctx, id, domain.Quality{RatingAvg: 4.81, RatedTrips: 90}, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Date(2026, 12, 11, 4, 5, 0, 0, domain.MYT).Sub(e.clock.Now()))
	if r := must[app.WeeklyRunResult](t)(e.svc.RunServiceTypes(ctx)); !r.Ran || r.Changed < 1 {
		t.Fatalf("second run: %+v", r)
	}
	f := row(t, must[app.ServiceTypes](t)(e.svc.GetServiceTypes(ctx, id)), "car_plus").Failing
	if len(f) != 1 || f[0].Rule != domain.RuleRating || f[0].Actual != "4.81" {
		t.Fatalf("reason shown: %+v", f)
	}
	if snap = must[driverstate.Snapshot](t)(e.state.Get(ctx, id)); snap.TierMask != svctypes.Default().Mask("car") {
		t.Fatalf("mask after losing Plus: %b", snap.TierMask)
	}
}

func TestVehicleCatalog(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	ms := must[[]domain.VehicleModel](t)(e.svc.SearchVehicleModels(ctx, "toyota v", 10))
	if len(ms) != 2 || ms[0].ID != "toyota-veloz" || ms[1].ID != "toyota-vios" {
		t.Fatalf("search: %+v", ms)
	}
	if all := must[[]domain.VehicleModel](t)(e.svc.SearchVehicleModels(ctx, "", 50)); len(all) < 20 {
		t.Fatalf("catalog has %d models", len(all))
	}
	id, _ := e.onboard(t, domain.Today(e.clock.Now()).AddDays(365))
	for name, nv := range map[string]app.NewVehicle{
		"unknown model":            {ModelID: "lambo", ColourCode: "RED", Year: 2024},
		"wrong seats":              {ModelID: "perodua-alza", ColourCode: "RED", Year: 2024, Seats: 4},
		"bad colour":               {ModelID: "perodua-alza", ColourCode: "PINK", Year: 2024},
		"not listed without seats": {Make: "Chery", Model: "Omoda 5", ColourCode: "RED", Year: 2024},
	} {
		nv.DriverID, nv.Plate = id, "W 1"+name[:1]
		if _, err := e.svc.AddVehicle(ctx, nv); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Not listed: the driver's text is kept and the car gets Just Go only.
	v := must[domain.Vehicle](t)(e.svc.AddVehicle(ctx, app.NewVehicle{DriverID: id, Plate: "WNL 1", Make: "Chery",
		Model: "Omoda 5", ColourCode: "RED", Year: 2024, Seats: 4}))
	if v.ModelID != "" || v.Colour != "Red" || len(v.Tiers) != 1 || v.PictureKey != "" {
		t.Fatalf("not listed: %+v", v)
	}
	// Colour Other: no picture (SVC-FR-08).
	v = must[domain.Vehicle](t)(e.svc.AddVehicle(ctx, app.NewVehicle{DriverID: id, Plate: "WOT 1", ModelID: "honda-city",
		ColourCode: domain.ColourOther, Colour: "Gold", Year: 2024}))
	if v.PictureKey != "" || v.Colour != "Gold" {
		t.Fatalf("colour other: %+v", v)
	}
	v = must[domain.Vehicle](t)(e.svc.AddVehicle(ctx, app.NewVehicle{DriverID: id, Plate: "WCT 1", ModelID: "honda-city",
		ColourCode: "BLUE", Year: 2024}))
	if v.PictureKey != "generic-sedan" {
		t.Fatalf("body fallback: %+v", v)
	}
}
