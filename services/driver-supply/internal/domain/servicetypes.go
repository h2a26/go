package domain

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/h2a26/go/internal/carpics"
	"github.com/h2a26/go/internal/svctypes"
)

// Service types (SVC FSD, ADR-0020). A service type is a tier on the wire. A driver holds
// one when their vehicle passes its car rules and they pass its driver rules. No type ID
// appears in code (SVC-FR-11): which types exist is the registry's (internal/svctypes),
// and what each needs is the rules set's.

// Bodies of a vehicle model.
const (
	BodySedan  = "SEDAN"
	BodyHatch  = "HATCH"
	BodyMPV    = "MPV"
	BodySUV    = "SUV"
	BodyPickup = "PICKUP"
	BodyVan    = "VAN"
)

// Bodies is every body a catalog model may have.
var Bodies = []string{BodySedan, BodyHatch, BodyMPV, BodySUV, BodyPickup, BodyVan}

// ColourOther has no picture (SVC-FR-08).
const ColourOther = "OTHER"

// Colours is the driver's colour list (SVC-FR-04): the picture manifest's colours, then
// "Other".
var Colours = func() []string {
	var out []string
	for _, c := range carpics.Colours {
		out = append(out, strings.ToUpper(c))
	}
	return append(out, ColourOther)
}()

// ValidColour reports whether c is on the list.
func ValidColour(c string) bool { return slices.Contains(Colours, c) }

// ColourName is the colour as a rider reads it ("SILVER" → "Silver").
func ColourName(c string) string {
	if c == "" {
		return ""
	}
	return c[:1] + strings.ToLower(c[1:])
}

// VehicleModel is one row of the vehicle model catalog; its ID is also the picture key
// (design/cars/models.json).
type VehicleModel struct {
	ID, Make, Model, Body, Segment string
	SeatOptions                    []int
	HasPicture                     bool
}

// Name is "Perodua Bezza".
func (m VehicleModel) Name() string { return m.Make + " " + m.Model }

// PictureKey picks the car picture (SVC-FR-08): the model's own, else its body's
// fallback; none for a colour of "Other", an unknown colour, or an unknown model.
func PictureKey(m *VehicleModel, colour string) string {
	if m == nil || colour == "" || colour == ColourOther || !ValidColour(colour) {
		return ""
	}
	return carpics.For(m.ID, m.HasPicture, m.Body)
}

// TypeRule is one service type's rules in a city (SVC-P-01..07, 10).
type TypeRule struct {
	MaxAgeYears    int      // SVC-P-01
	MinSeats       int      // SVC-P-02, passenger seats with belts
	ExcludedBodies []string // SVC-P-03
	// Models lists catalog IDs (SVC-P-04); empty means any model, including one not yet
	// in the catalog. IncludeModelsOf adds the lists of other types (Plus takes 6 Seats').
	Models          []string
	IncludeModelsOf []string
	MinRating       float64 // SVC-P-05; 0 = no rule
	MinRatedTrips   int     // SVC-P-06; the rating rule counts once a driver has this many
	MaxCancelRate   float64 // SVC-P-07, a fraction; 0 = no rule
	// NoSwitchOff is SVC-P-10 the other way round, so a type added without it gets the
	// FSD's default: drivers may switch it off (decision S2).
	NoSwitchOff bool
}

// Weekly is when the weekly re-assessment is due (SVC-P-08), in MYT.
type Weekly struct {
	Day  string // MONDAY..SUNDAY
	Time string // HH:MM
}

// ServiceRules is the set driver-supply.service_rules (ADR-0018): per city, per type.
// City "*" applies to a city with no entry of its own.
type ServiceRules struct {
	Cities     map[string]map[string]TypeRule
	Weekly     Weekly // SVC-P-08
	NoticeDays int    // SVC-P-09: notice before a rule change removes a type
	Ref        string `json:"-"`
}

// AnyCity is the fallback key of ServiceRules.Cities.
const AnyCity = "*"

// SixSeatsModels and PlusModels are the launch lists (SVC FSD §2.1, Grab's lists cut to the
// catalog we seed). Plus also takes every 6 Seats model.
var (
	SixSeatsModels = []string{"perodua-alza", "toyota-veloz", "mitsubishi-xpander", "proton-exora", "toyota-innova", "perodua-aruz"}
	PlusModels     = []string{"honda-civic", "toyota-corolla", "mazda-3", "honda-city", "toyota-vios", "proton-x50", "proton-x70", "honda-cr-v", "toyota-camry"}
)

// DefaultServiceRules are SVC-P-01..10's values (FSD §5). Just Go has no model list and
// no driver rules, so every eligible driver with a roadworthy car holds it (SVC-BR-01).
// Plus has none either until drivers are rated (decision S5): with the rating feed it gets
// SVC-P-05..07 back, 4.85 over 50 rated trips and at most 5 % cancelled.
func DefaultServiceRules() ServiceRules {
	excl := []string{BodyPickup, BodyVan}
	return ServiceRules{Weekly: Weekly{Day: "FRIDAY", Time: "04:00"}, NoticeDays: 14, Cities: map[string]map[string]TypeRule{AnyCity: {
		"car":      {MaxAgeYears: 14, MinSeats: 4, ExcludedBodies: excl},
		"car_xl":   {MaxAgeYears: 14, MinSeats: 6, ExcludedBodies: excl, Models: SixSeatsModels},
		"car_plus": {MaxAgeYears: 10, MinSeats: 4, ExcludedBodies: excl, Models: PlusModels, IncludeModelsOf: []string{"car_xl"}},
	}}}
}

// For returns a city's rules.
func (r ServiceRules) For(city string) map[string]TypeRule {
	if c, ok := r.Cities[city]; ok {
		return c
	}
	return r.Cities[AnyCity]
}

// CheckTypes refuses a proposal that names a type the registry does not have active. It
// runs on proposals only: a stored version naming a type since retired, or added while
// this process could not read the registry, still loads, and the type is skipped.
func (r ServiceRules) CheckTypes(reg svctypes.Registry) error {
	for city, types := range r.Cities {
		for id := range types {
			if !reg.Active(id) {
				return fmt.Errorf("%s: %q is not an active service type in the registry", city, id)
			}
		}
	}
	return nil
}

// Validate refuses an unknown body, a city with no types, or a schedule that cannot be
// read (ADR-0018).
func (r ServiceRules) Validate() error {
	if len(r.Cities[AnyCity]) == 0 {
		return errors.New(`city "*" must have rules`)
	}
	if _, _, err := r.Weekly.parse(); err != nil {
		return err
	}
	for city, types := range r.Cities {
		if len(types) == 0 {
			return fmt.Errorf("%s: no service types", city)
		}
		for id, t := range types {
			switch {
			case t.MaxAgeYears <= 0 || t.MinSeats <= 0:
				return fmt.Errorf("%s/%s: MaxAgeYears and MinSeats must be positive", city, id)
			case t.MinRating < 0 || t.MinRating > 5 || t.MaxCancelRate < 0 || t.MaxCancelRate > 1:
				return fmt.Errorf("%s/%s: MinRating is 0..5 and MaxCancelRate 0..1", city, id)
			}
			for _, b := range t.ExcludedBodies {
				if !slices.Contains(Bodies, b) {
					return fmt.Errorf("%s/%s: unknown body %q", city, id, b)
				}
			}
			for _, o := range t.IncludeModelsOf {
				if inc, ok := types[o]; !ok || len(inc.Models) == 0 || o == id {
					return fmt.Errorf("%s/%s: IncludeModelsOf %q must be another type with a model list", city, id, o)
				}
			}
		}
	}
	return nil
}

// Failure is one rule a car or driver misses, with the needed and actual values shown
// to the driver (SVC-FR-05).
type Failure struct {
	Rule   string `json:"rule"`
	Needed string `json:"needed"`
	Actual string `json:"actual"`
}

// Rules a failure can name. The first group is about the car, the second the driver.
const (
	RuleNoVehicle  = "NO_VEHICLE"
	RuleAge        = "VEHICLE_AGE"
	RuleSeats      = "SEATS"
	RuleBody       = "BODY"
	RuleModel      = "MODEL"
	RuleRatedTrips = "RATED_TRIPS"
	RuleRating     = "RATING"
	RuleCancelRate = "CANCEL_RATE"
)

// DriverRule reports whether a failure is about the driver (re-assessed weekly) rather
// than the car (applied at once), SVC-BR-05.
func (f Failure) DriverRule() bool {
	return f.Rule == RuleRatedTrips || f.Rule == RuleRating || f.Rule == RuleCancelRate
}

// VehicleFacts are what car rules read.
type VehicleFacts struct {
	ModelID, Body string // empty when the model is not in the catalog
	Year, Seats   int
}

// Facts returns a vehicle's facts, with the body from its catalog model when known.
func (v Vehicle) Facts(m *VehicleModel) VehicleFacts {
	f := VehicleFacts{ModelID: v.ModelID, Year: v.Year, Seats: v.Seats}
	if m != nil {
		f.Body = m.Body
	}
	return f
}

// CarFailures checks a vehicle against one type's car rules (SVC-BR-02).
func CarFailures(rules map[string]TypeRule, id string, v VehicleFacts, today Date) []Failure {
	t := rules[id]
	var f []Failure
	if age := today.Y - v.Year; age > t.MaxAgeYears || age < -1 {
		f = append(f, Failure{RuleAge, "at most " + strconv.Itoa(t.MaxAgeYears) + " years", strconv.Itoa(age) + " years"})
	}
	if v.Seats < t.MinSeats {
		f = append(f, Failure{RuleSeats, "at least " + strconv.Itoa(t.MinSeats), strconv.Itoa(v.Seats)})
	}
	if v.Body != "" && slices.Contains(t.ExcludedBodies, v.Body) {
		f = append(f, Failure{RuleBody, "not " + strings.ToLower(v.Body), strings.ToLower(v.Body)})
	}
	if list := modelList(rules, t); len(list) > 0 && !slices.Contains(list, v.ModelID) {
		actual := v.ModelID
		if actual == "" {
			actual = "not in the catalog"
		}
		f = append(f, Failure{RuleModel, "a model on the list", actual})
	}
	return f
}

func modelList(rules map[string]TypeRule, t TypeRule) []string {
	if len(t.Models) == 0 {
		return nil
	}
	out := slices.Clone(t.Models)
	for _, o := range t.IncludeModelsOf {
		out = append(out, rules[o].Models...)
	}
	return out
}

// CarTiers returns the types a vehicle qualifies for in a city, in tier-bit order.
func CarTiers(rules map[string]TypeRule, reg svctypes.Registry, v VehicleFacts, today Date) []string {
	var out []string
	for _, id := range reg.IDs() {
		if _, ok := rules[id]; ok && len(CarFailures(rules, id, v, today)) == 0 {
			out = append(out, id)
		}
	}
	return out
}

// Quality is what driver rules read (driver_quality, fed by trip ratings and cancellations).
type Quality struct {
	RatingAvg  float64
	RatedTrips int
	CancelRate float64 // driver cancellations after accept, last 7 days
}

// DriverFailures checks a driver against one type's driver rules (SVC-BR-03).
func DriverFailures(t TypeRule, q Quality) []Failure {
	var f []Failure
	if t.MinRating > 0 {
		switch {
		case q.RatedTrips < t.MinRatedTrips:
			f = append(f, Failure{RuleRatedTrips, "at least " + strconv.Itoa(t.MinRatedTrips), strconv.Itoa(q.RatedTrips)})
		case q.RatingAvg < t.MinRating:
			f = append(f, Failure{RuleRating, strconv.FormatFloat(t.MinRating, 'f', 2, 64), strconv.FormatFloat(q.RatingAvg, 'f', 2, 64)})
		}
	}
	if t.MaxCancelRate > 0 && q.CancelRate > t.MaxCancelRate {
		f = append(f, Failure{RuleCancelRate, "at most " + pct(t.MaxCancelRate), pct(q.CancelRate)})
	}
	return f
}

func pct(x float64) string { return strconv.FormatFloat(x*100, 'f', 0, 64) + "%" }

// Held is one row of driver_service_types: whether the driver holds a type with their
// active vehicle, and why not.
type Held struct {
	Tier         string
	Held         bool
	SwitchedOff  bool
	Failing      []Failure
	RulesVersion string
}

// CanSwitchOff reports whether a driver in a city with rules may switch tier off
// (SVC-FR-06, SVC-P-10, decision S2).
func CanSwitchOff(rules map[string]TypeRule, tier string) bool {
	t, ok := rules[tier]
	return ok && !t.NoSwitchOff
}

// Assess computes a driver's rows (SVC-BR-04): car rules for the vehicle (nil when the
// driver has no active vehicle) and driver rules from q. When weekly is false, driver-rule
// results are taken from prev where it has a row (SVC-BR-05), so only the weekly run
// moves drivers in or out on quality.
// A type the registry no longer has active gets no row, so it drops out of the mask.
func Assess(rules map[string]TypeRule, reg svctypes.Registry, v *VehicleFacts, q Quality, prev []Held, weekly bool, today Date, ref string) []Held {
	old := map[string]Held{}
	for _, h := range prev {
		old[h.Tier] = h
	}
	var out []Held
	for _, id := range reg.IDs() {
		t, ok := rules[id]
		if !ok {
			continue
		}
		var f []Failure
		if v == nil {
			f = append(f, Failure{RuleNoVehicle, "an approved vehicle", "none"})
		} else {
			f = append(f, CarFailures(rules, id, *v, today)...)
		}
		if p, had := old[id]; had && !weekly {
			for _, x := range p.Failing {
				if x.DriverRule() {
					f = append(f, x)
				}
			}
		} else {
			f = append(f, DriverFailures(t, q)...)
		}
		out = append(out, Held{Tier: id, Held: len(f) == 0, SwitchedOff: old[id].SwitchedOff && CanSwitchOff(rules, id), Failing: f, RulesVersion: ref})
	}
	return out
}

// HeldMask is the tier_mask for a session on vehicle tiers: types the driver holds,
// switched on, and that the session's vehicle qualifies for. Types the registry does not
// have active are skipped.
func HeldMask(rows []Held, vehicleTiers []string, reg svctypes.Registry) uint32 {
	var names []string
	for _, h := range rows {
		if h.SwitchedOff || !slices.Contains(vehicleTiers, h.Tier) {
			continue
		}
		driverOK := true
		for _, f := range h.Failing {
			if f.DriverRule() {
				driverOK = false
			}
		}
		if driverOK {
			names = append(names, h.Tier)
		}
	}
	return reg.Mask(names...)
}

var weekdays = map[string]time.Weekday{"SUNDAY": time.Sunday, "MONDAY": time.Monday, "TUESDAY": time.Tuesday,
	"WEDNESDAY": time.Wednesday, "THURSDAY": time.Thursday, "FRIDAY": time.Friday, "SATURDAY": time.Saturday}

func (w Weekly) parse() (time.Weekday, time.Duration, error) {
	day, ok := weekdays[w.Day]
	at, err := time.Parse("15:04", w.Time)
	if !ok || err != nil {
		return 0, 0, fmt.Errorf("Weekly: Day is MONDAY..SUNDAY and Time HH:MM, got %q %q", w.Day, w.Time)
	}
	return day, time.Duration(at.Hour())*time.Hour + time.Duration(at.Minute())*time.Minute, nil
}

// LastRun is the latest due time at or before now (a schedule that cannot be read, which
// Validate refuses, falls back to Friday 04:00).
func (w Weekly) LastRun(now time.Time) time.Time {
	day, at, err := w.parse()
	if err != nil {
		day, at = time.Friday, 4*time.Hour
	}
	t := now.In(MYT)
	d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, MYT).Add(at)
	for d.Weekday() != day || d.After(t) {
		d = d.AddDate(0, 0, -1)
	}
	return d
}

// NextRun is the first due time after now.
func (w Weekly) NextRun(now time.Time) time.Time { return w.LastRun(now).AddDate(0, 0, 7) }
