package engine

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/h2a26/go/tools/internal/geo"
)

// Stage volumes for the Klang Valley. Launch and Year 1 are from the capacity model;
// Year 3 assumes the Klang Valley carries 60% of the 5-city design point (an assumption
// to revisit, not a capacity-model figure).
var stages = map[string]struct {
	PeakDrivers int
	TripsPerDay float64
}{
	"launch": {5000, 50000},
	"y1":     {20000, 300000},
	"y3":     {30000, 600000},
}

// weekdayShare is the share of daily trips per hour (MYT), summing to 100, with the
// busiest hour at 9% (capacity model A1).
var weekdayShare = [24]float64{1, 0.6, 0.4, 0.3, 0.4, 1.2, 3.5, 6.5, 8, 6, 4.5, 4.5, 5, 4.8, 4.3, 4.5, 5.5, 8, 9, 7.5, 5.5, 4, 3, 2}

// Event changes the world for part of a run. Times are minutes from the start.
type Event struct {
	Kind    string    `json:"kind"` // demand, speed, supply_drop, supply_return, burst, airport_queue
	FromMin float64   `json:"from_min"`
	ToMin   float64   `json:"to_min"`
	Mult    float64   `json:"mult,omitempty"`  // demand, speed
	Share   float64   `json:"share,omitempty"` // supply_drop: share of online drivers that leave
	Centre  geo.Point `json:"centre,omitzero"` // burst origin area; airport_queue pickup zone
	RadiusM float64   `json:"radius_m,omitempty"`
	Count   int       `json:"count,omitempty"` // burst: extra requests spread over the window

	// airport_queue (DSP-FR-07): the holding geofence and how drivers use it.
	HoldCentre       geo.Point `json:"hold_centre,omitzero"`
	HoldRadiusM      float64   `json:"hold_radius_m,omitempty"`
	Drivers          int       `json:"drivers,omitempty"`            // already waiting at the start
	InflowPerMin     float64   `json:"inflow_per_min,omitempty"`     // drivers arriving to wait
	StepOutPerHour   float64   `json:"step_out_per_hour,omitempty"`  // chance a queued driver leaves the geofence for a while
	ExitToleranceMin float64   `json:"exit_tolerance_min,omitempty"` // DSP-P-09, default 5
	ShortTripKm      float64   `json:"short_trip_km,omitempty"`      // DSP-P-10, default 8
	ShortTripShare   float64   `json:"short_trip_share,omitempty"`   // share of airport pickups going 2–4.5 km away
}

// Scenario is a run definition (spike S-04 §3).
type Scenario struct {
	Name        string  `json:"name"`
	Stage       string  `json:"stage"`        // launch, y1, y3
	StartHour   float64 `json:"start_hour"`   // MYT, e.g. 17 for the evening peak
	Minutes     float64 `json:"minutes"`      // length of the run
	DemandScale float64 `json:"demand_scale"` // ×, e.g. 2 for headroom (default 1)
	SupplyScale float64 `json:"supply_scale"` // × online drivers (default 1)
	Events      []Event `json:"events"`
}

// LoadScenario reads a JSON scenario.
func LoadScenario(path string) (*Scenario, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Scenario
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &s, s.validate()
}

func (s *Scenario) validate() error {
	if _, ok := stages[s.Stage]; !ok {
		return fmt.Errorf("scenario %q: stage must be launch, y1 or y3", s.Name)
	}
	if s.Minutes <= 0 || s.StartHour < 0 || s.StartHour >= 24 {
		return fmt.Errorf("scenario %q: need minutes > 0 and start_hour in [0,24)", s.Name)
	}
	if s.DemandScale == 0 {
		s.DemandScale = 1
	}
	if s.SupplyScale == 0 {
		s.SupplyScale = 1
	}
	queues := 0
	for _, e := range s.Events {
		switch e.Kind {
		case "demand", "speed", "supply_drop", "supply_return", "burst":
		case "airport_queue":
			queues++
			if queues > 1 {
				return fmt.Errorf("scenario %q: one airport_queue per scenario", s.Name)
			}
			if e.RadiusM <= 0 || e.HoldRadiusM <= 0 || e.Centre == (geo.Point{}) || e.HoldCentre == (geo.Point{}) {
				return fmt.Errorf("scenario %q: airport_queue needs centre, radius_m, hold_centre and hold_radius_m", s.Name)
			}
		default:
			return fmt.Errorf("scenario %q: unknown event kind %q", s.Name, e.Kind)
		}
		if e.ToMin < e.FromMin {
			return fmt.Errorf("scenario %q: event %s ends before it starts", s.Name, e.Kind)
		}
	}
	return nil
}

func (s *Scenario) active(kind string, min float64) []Event {
	var out []Event
	for _, e := range s.Events {
		if e.Kind == kind && min >= e.FromMin && min < e.ToMin {
			out = append(out, e)
		}
	}
	return out
}

// speedFactor is the city traffic factor by hour: peaks are slower.
func speedFactor(hour int) float64 {
	switch {
	case hour >= 7 && hour < 10, hour >= 17 && hour < 20:
		return 0.65
	case hour >= 10 && hour < 17:
		return 0.85
	default:
		return 1
	}
}
