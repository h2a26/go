package domain

import (
	"slices"
	"testing"
	"time"

	"github.com/h2a26/go/internal/svctypes"
)

var reg = svctypes.Default()

func TestCarTiers(t *testing.T) {
	rules := DefaultServiceRules().For("KUL")
	today := date("2026-12-09")
	cases := []struct {
		name string
		v    VehicleFacts
		want []string
	}{
		{"new Bezza", VehicleFacts{"perodua-bezza", BodySedan, 2024, 4}, []string{"car"}},
		{"new Civic", VehicleFacts{"honda-civic", BodySedan, 2019, 4}, []string{"car", "car_plus"}},
		{"old Civic", VehicleFacts{"honda-civic", BodySedan, 2015, 4}, []string{"car"}},
		{"2021 Alza, 6 seats: on the 6 Seats list, which Plus includes", VehicleFacts{"perodua-alza", BodyMPV, 2021, 6}, []string{"car", "car_plus", "car_xl"}},
		{"2012 Alza (SVC acceptance)", VehicleFacts{"perodua-alza", BodyMPV, 2012, 6}, []string{"car", "car_xl"}},
		{"6 seats but not on the list", VehicleFacts{"generic-thing", BodySUV, 2022, 6}, []string{"car"}},
		{"model not in the catalog", VehicleFacts{"", "", 2022, 4}, []string{"car"}},
		{"pickup", VehicleFacts{"some-pickup", BodyPickup, 2022, 4}, nil},
		{"too old", VehicleFacts{"perodua-bezza", BodySedan, 2010, 4}, nil},
		{"two seats", VehicleFacts{"", "", 2024, 2}, nil},
	}
	for _, c := range cases {
		if got := CarTiers(rules, reg, c.v, today); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// Until drivers are rated, the car alone decides Plus (decision S5).
func TestPlusNeedsNoRatingYet(t *testing.T) {
	for id, r := range DefaultServiceRules().For("KUL") {
		if f := DriverFailures(r, Quality{}); len(f) != 0 {
			t.Errorf("%s refuses a driver without ratings: %+v", id, f)
		}
	}
}

func TestDriverRulesAndAssess(t *testing.T) {
	rules := DefaultServiceRules().For("KUL")
	plus := rules["car_plus"]
	plus.MinRating, plus.MinRatedTrips, plus.MaxCancelRate = 4.85, 50, 0.05
	rules["car_plus"] = plus
	today := date("2026-12-09")
	civic := &VehicleFacts{"honda-civic", BodySedan, 2019, 4}
	good := Quality{RatingAvg: 4.90, RatedTrips: 120}
	rows := Assess(rules, reg, civic, good, nil, true, today, "v1")
	if mask := HeldMask(rows, CarTiers(rules, reg, *civic, today), reg); mask != 3 { // car + car_plus
		t.Fatalf("mask %b, rows %+v", mask, rows)
	}
	// Rating drops: no change until the weekly run (SVC-BR-05).
	low := Quality{RatingAvg: 4.81, RatedTrips: 130}
	same := Assess(rules, reg, civic, low, rows, false, today, "v1")
	if !held(same, "car_plus") {
		t.Fatal("quality must not move a driver outside the weekly run")
	}
	weekly := Assess(rules, reg, civic, low, same, true, today, "v1")
	if held(weekly, "car_plus") || !held(weekly, "car") {
		t.Fatalf("weekly run must drop Plus only: %+v", weekly)
	}
	f := failing(weekly, "car_plus")
	if len(f) != 1 || f[0].Rule != RuleRating || f[0].Needed != "4.85" || f[0].Actual != "4.81" {
		t.Fatalf("reason shown to the driver: %+v", f)
	}
	// New drivers need rated trips before the rating rule can pass.
	if f := DriverFailures(rules["car_plus"], Quality{RatingAvg: 5, RatedTrips: 3}); len(f) != 1 || f[0].Rule != RuleRatedTrips {
		t.Fatalf("rated trips: %+v", f)
	}
	// Switching off Plus removes it from the mask (SVC-FR-06).
	for i := range rows {
		rows[i].SwitchedOff = rows[i].Tier == "car_plus"
	}
	if mask := HeldMask(rows, []string{"car", "car_plus"}, reg); mask != 1 {
		t.Fatalf("mask after switching off Plus: %b", mask)
	}
	// No vehicle: nothing held.
	if r := Assess(rules, reg, nil, good, nil, true, today, "v1"); held(r, "car") {
		t.Fatal("held a type with no vehicle")
	}
}

// Decision S2: every type may be switched off by default, Just Go included; ops can lock a
// type on per city, and a driver who had switched it off is switched back on.
func TestSwitchOffIsAParameter(t *testing.T) {
	r := DefaultServiceRules()
	for _, id := range reg.IDs() {
		if !CanSwitchOff(r.For("KUL"), id) {
			t.Fatalf("%s cannot be switched off by default", id)
		}
	}
	locked := DefaultServiceRules()
	kul := map[string]TypeRule{}
	for id, tr := range locked.For("KUL") {
		kul[id] = tr
	}
	jg := kul["car"]
	jg.NoSwitchOff = true
	kul["car"] = jg
	locked.Cities["KUL"] = kul
	if CanSwitchOff(locked.For("KUL"), "car") || !CanSwitchOff(locked.For("PEN"), "car") || CanSwitchOff(kul, "boat") {
		t.Fatal("NoSwitchOff not per city")
	}
	today := date("2026-12-09")
	bezza := &VehicleFacts{"perodua-bezza", BodySedan, 2024, 4}
	rows := Assess(r.For("KUL"), reg, bezza, Quality{}, nil, true, today, "v1")
	rows[0].SwitchedOff = true
	if HeldMask(rows, []string{"car"}, reg) != 0 {
		t.Fatal("Just Go switched off is still in the mask")
	}
	again := Assess(kul, reg, bezza, Quality{}, rows, false, today, "v2")
	if again[0].SwitchedOff || HeldMask(again, []string{"car"}, reg) != 1 {
		t.Fatal("a locked type stays switched off")
	}
}

// A type the registry adds needs only configuration; one it retires drops out (SVC-BR-09).
func TestTypesComeFromTheRegistry(t *testing.T) {
	next := svctypes.Default()
	next.Families = append(next.Families, "premium")
	next.Types = append(next.Types, svctypes.Type{ID: "car_premium", Bit: 3, Class: "car", Family: "premium"})
	r := DefaultServiceRules()
	r.Cities[AnyCity]["car_premium"] = TypeRule{MaxAgeYears: 5, MinSeats: 4, Models: []string{"toyota-camry"}}
	if r.CheckTypes(reg) == nil || r.CheckTypes(next) != nil || r.Validate() != nil {
		t.Fatal("registry check")
	}
	camry := VehicleFacts{"toyota-camry", BodySedan, 2025, 4}
	today := date("2026-12-09")
	if got := CarTiers(r.For("KUL"), next, camry, today); !slices.Equal(got, []string{"car", "car_plus", "car_premium"}) {
		t.Fatal(got)
	}
	rows := Assess(r.For("KUL"), next, &camry, Quality{RatingAvg: 4.9, RatedTrips: 100}, nil, true, today, "v1")
	if HeldMask(rows, CarTiers(r.For("KUL"), next, camry, today), next) != 1|2|8 {
		t.Fatal("premium not in the mask")
	}
	// Rules naming a type this process's registry lacks still load; the type is skipped.
	if got := CarTiers(r.For("KUL"), reg, camry, today); slices.Contains(got, "car_premium") {
		t.Fatal(got)
	}
	retired := next
	retired.Types = slices.Clone(next.Types)
	retired.Types[3].Retired = true
	if HeldMask(rows, []string{"car", "car_plus", "car_premium"}, retired) != 3 {
		t.Fatal("retired type still in the mask")
	}
}

func TestWeeklySchedule(t *testing.T) {
	w := DefaultServiceRules().Weekly
	// 2026-12-09 is a Wednesday.
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, MYT)
	if got := w.LastRun(now); !got.Equal(time.Date(2026, 12, 4, 4, 0, 0, 0, MYT)) {
		t.Fatal(got)
	}
	if got := w.NextRun(now); !got.Equal(time.Date(2026, 12, 11, 4, 0, 0, 0, MYT)) {
		t.Fatal(got)
	}
	tue := Weekly{Day: "TUESDAY", Time: "23:30"}
	if got := tue.LastRun(now); !got.Equal(time.Date(2026, 12, 8, 23, 30, 0, 0, MYT)) {
		t.Fatal(got)
	}
	for _, bad := range []Weekly{{"FRI", "04:00"}, {"FRIDAY", "4am"}, {"FRIDAY", "25:00"}} {
		r := DefaultServiceRules()
		r.Weekly = bad
		if r.Validate() == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestPictureKey(t *testing.T) {
	bezza := &VehicleModel{ID: "perodua-bezza", Body: BodySedan, HasPicture: true}
	city := &VehicleModel{ID: "honda-city", Body: BodySedan}
	for _, c := range []struct {
		m      *VehicleModel
		colour string
		want   string
	}{{bezza, "WHITE", "perodua-bezza"}, {city, "GREY", "generic-sedan"}, {city, ColourOther, ""}, {nil, "RED", ""}, {bezza, "", ""}} {
		if got := PictureKey(c.m, c.colour); got != c.want {
			t.Errorf("%v %q: %q want %q", c.m, c.colour, got, c.want)
		}
	}
}

func TestServiceRulesValidate(t *testing.T) {
	if err := DefaultServiceRules().Validate(); err != nil {
		t.Fatal(err)
	}
	bad := DefaultServiceRules()
	bad.Cities["KUL"] = map[string]TypeRule{"car": {MaxAgeYears: 14, MinSeats: 4}, "car_vip": {MaxAgeYears: 5, MinSeats: 4}}
	if bad.CheckTypes(reg) == nil {
		t.Fatal("accepted an unknown service type")
	}
	bad = DefaultServiceRules()
	bad.Cities["KUL"] = map[string]TypeRule{}
	if bad.Validate() == nil {
		t.Fatal("accepted a city with no types")
	}
	bad = DefaultServiceRules()
	bad.Cities["KUL"] = map[string]TypeRule{"car": {MaxAgeYears: 14, MinSeats: 4, ExcludedBodies: []string{"BOAT"}}}
	if bad.Validate() == nil {
		t.Fatal("accepted an unknown body")
	}
}

func held(rows []Held, tier string) bool {
	for _, h := range rows {
		if h.Tier == tier {
			return h.Held
		}
	}
	return false
}

func failing(rows []Held, tier string) []Failure {
	for _, h := range rows {
		if h.Tier == tier {
			return h.Failing
		}
	}
	return nil
}
