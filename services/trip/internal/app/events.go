package app

import (
	"context"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/trip/internal/domain"
)

// Topics (ADR-0003 names).
const (
	TopicLifecycle = "trip.trip.lifecycle.v1"
	TopicJobs      = "dispatch.job.requested.v1"
	TopicDevice    = "device.outbound.v1"
)

func ll(p domain.LatLng) *commonv1.LatLng { return &commonv1.LatLng{LatE7: p.LatE7, LngE7: p.LngE7} }

func lifecycle(t *domain.Trip, m proto.Message) Event {
	return Event{Topic: TopicLifecycle, Key: t.ID, Payload: m}
}

// jobRequested asks dispatch for a driver. The explicit partition is the dispatch region,
// so one dispatch pod owns all of a region's jobs (dispatch TSD §3).
func jobRequested(t *domain.Trip, priority bool, excluded []string, now time.Time) Event {
	region := t.Quote.RegionID
	return Event{Topic: TopicJobs, Key: t.ID, Partition: &region, Payload: &dispatchv1.JobRequested{
		JobId: t.ID, JobType: "RIDE", SearchRound: int32(t.SearchRound), RegionId: region,
		City: t.Quote.City, Tier: t.Quote.Tier, Pickup: ll(t.Quote.Pickup), Dropoff: ll(t.Quote.Dropoff),
		PaymentIsCash: t.PaymentMethod == "CASH", RiderId: t.RiderID, Priority: priority,
		ExcludedDriverIds: excluded, RequestedAtMs: now.UnixMilli(),
		EstDriverEarningsSen: t.Quote.EstDriverNetSen, TripDistanceM: t.Quote.DistanceM, TripDurationS: t.Quote.DurationS,
		SurgeMultiplier: float64(max(t.Quote.SurgeX10, 10)) / 10,
		// Only the parts of town: a driver sees them before accepting (DSP-FR-04).
		PickupAreaName: t.PickupPlace.Area, DropoffAreaName: t.DropoffPlace.Area,
	}}
}

func jobCancelled(t *domain.Trip, reason string) Event {
	region := t.Quote.RegionID
	return Event{Topic: TopicJobs, Key: t.ID, Partition: &region, Payload: &dispatchv1.JobCancelled{
		JobId: t.ID, SearchRound: int32(t.SearchRound), Reason: reason, RegionId: region}}
}

// deviceState is the state an app shows; a driver taken off a trip sees CANCELLED.
func deviceState(s domain.State) string {
	switch s {
	case domain.CancelledByRider, domain.CancelledByOps, domain.NoShow:
		return "CANCELLED"
	case domain.NoDriverFound:
		return "NO_DRIVER"
	}
	return string(s)
}

// tripUpdated tells one user's app about the change (gateway TSD §4.1). The envelope
// carries the trace context, so an app's next call can continue the trip's trace.
func tripUpdated(ctx context.Context, t *domain.Trip, userID, state string, now time.Time) Event {
	payload, _ := proto.Marshal(&tripv1.TripUpdated{TripId: t.ID, State: state, DriverId: t.DriverID, Version: uint64(t.Version)})
	id, _ := uuid.NewV7()
	return Event{Topic: TopicDevice, Key: userID, Payload: &devicev1.OutboundMessage{
		UserId: userID, MustSee: true,
		Envelope: &devicev1.DeviceEnvelope{
			MsgId: id.String(), Type: "TripUpdated", ServerTimeMs: now.UnixMilli(),
			ExpiresAtMs: now.Add(10 * time.Minute).UnixMilli(), RequiresAck: true,
			Payload: payload, Traceparent: obs.Traceparent(ctx),
		},
	}}
}

// updates tells the rider and, when there is one, the driver.
func updates(ctx context.Context, t *domain.Trip, driverID string, now time.Time) []Event {
	ev := []Event{tripUpdated(ctx, t, t.RiderID, deviceState(t.State), now)}
	if driverID != "" {
		ev = append(ev, tripUpdated(ctx, t, driverID, deviceState(t.State), now))
	}
	return ev
}
