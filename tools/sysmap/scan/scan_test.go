package scan

import (
	"slices"
	"testing"
)

// The scanner finds what we know is there, through the indirections the services use.
func TestLoad(t *testing.T) {
	s, err := Load("../../..")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Services) != 15 {
		t.Errorf("services: %v", s.Services)
	}
	if !slices.Contains(s.Calls["trip"], "/rh.pricing.v1.PricingService/ClaimQuote") {
		t.Errorf("trip calls %v", s.Calls["trip"])
	}
	if !slices.Contains(s.Writes["trip"], "rh.trip.v1.TripCompleted") {
		t.Errorf("trip writes %v", s.Writes["trip"])
	}
	i := slices.IndexFunc(s.Groups, func(g Group) bool { return g.Name == "pay-trip" })
	if i < 0 || s.Groups[i].DLQ != "payments" || !slices.Equal(s.Groups[i].Topics, []string{"trip.trip.lifecycle.v1"}) ||
		!slices.Contains(s.Groups[i].Events, "rh.trip.v1.TripCancelled") {
		t.Errorf("groups: %+v", s.Groups)
	}
	for _, j := range []Job{{"payments", "payments:recon", "15 min"}, {"driver-supply", "sweeper", "1 min"}} {
		if !slices.Contains(s.Jobs, j) {
			t.Errorf("no job %+v in %+v", j, s.Jobs)
		}
	}
	i = slices.IndexFunc(s.Endpoints, func(e Endpoint) bool { return e.Key() == "POST /v1/trips" && e.Service == "rider-bff" })
	if i < 0 || !slices.Contains(s.Endpoints[i].RPCs, "/rh.trip.v1.TripService/CreateTrip") {
		t.Errorf("endpoints: %d", len(s.Endpoints))
	}
}

// The source and the permission tables agree.
func TestProblems(t *testing.T) {
	s, err := Load("../../..")
	if err != nil {
		t.Fatal(err)
	}
	bad, err := s.Problems("../../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range bad {
		t.Error(p)
	}
}
