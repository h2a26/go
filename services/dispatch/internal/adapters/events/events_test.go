package events

import (
	"testing"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
)

func TestJobFromEvent(t *testing.T) {
	j := Job(&dispatchv1.JobRequested{JobId: "j", SearchRound: 2, RegionId: 4, Tier: "car", Priority: true,
		Pickup: &commonv1.LatLng{LatE7: 31390000, LngE7: 1016869000}, ExcludedDriverIds: []string{"d"},
		RequestedAtMs: 1_765_000_000_000, EstDriverEarningsSen: 1400, SurgeMultiplier: 1.3, TripDistanceM: 3500,
		PickupAreaName: "Bangsar", DropoffAreaName: "Seputeh"})
	if j.Type != "RIDE" || j.Round != 2 || j.RegionID != 4 || !j.Priority || j.Pickup.LatE7 != 31390000 ||
		len(j.Excluded) != 1 || j.RequestedAt.UnixMilli() != 1_765_000_000_000 || j.EstEarningsSen != 1400 ||
		j.SurgeX10 != 13 || j.DistanceM != 3500 || j.PickupAreaName != "Bangsar" || j.DropoffAreaName != "Seputeh" {
		t.Fatalf("%+v", j)
	}
	if Job(&dispatchv1.JobRequested{}).RequestedAt.IsZero() {
		t.Fatal("a missing request time must not be the epoch")
	}
}
