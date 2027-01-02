// Package events handles the Kafka topics dispatch consumes (dispatch TSD §2): the job
// topic, which is also each region's mailbox, the devices' delivery acks and drivers'
// status. It also publishes decision logs.
package events

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/dispatch/internal/app"
	"github.com/h2a26/go/services/dispatch/internal/domain"
	"github.com/h2a26/go/services/dispatch/internal/geo"
)

// Topics consumed.
const (
	TopicAcks         = "device.delivery.acked.v1"
	TopicSupplyStatus = "supply.driver.status.v1"
)

func typeOf(m proto.Message) string { return string(m.ProtoReflect().Descriptor().FullName()) }

var (
	jobRequested      = typeOf(&dispatchv1.JobRequested{})
	jobCancelled      = typeOf(&dispatchv1.JobCancelled{})
	offerClosed       = typeOf(&dispatchv1.OfferClosed{})
	offerDelivered    = typeOf(&dispatchv1.OfferDelivered{})
	deliveryAcked     = typeOf(&devicev1.DeliveryAcked{})
	driverWentOffline = typeOf(&supplyv1.DriverWentOffline{})
	driverSuspended   = typeOf(&supplyv1.DriverSuspended{})
	driverDeactivated = typeOf(&supplyv1.DriverDeactivated{})
)

func decode(r *kgo.Record, m proto.Message) error {
	if err := proto.Unmarshal(r.Value, m); err != nil {
		return apperr.Wrap(apperr.Invalid, "", err) // poison: straight to the DLQ
	}
	return nil
}

// Job maps a JobRequested to the domain.
func Job(e *dispatchv1.JobRequested) domain.Job {
	j := domain.Job{ID: e.GetJobId(), Type: e.GetJobType(), Round: e.GetSearchRound(), RegionID: e.GetRegionId(),
		Priority: e.GetPriority(), City: e.GetCity(), Tier: e.GetTier(), PaymentIsCash: e.GetPaymentIsCash(),
		RiderID: e.GetRiderId(), Excluded: e.GetExcludedDriverIds(),
		Pickup:      geo.Point{LatE7: e.GetPickup().GetLatE7(), LngE7: e.GetPickup().GetLngE7()},
		Dropoff:     geo.Point{LatE7: e.GetDropoff().GetLatE7(), LngE7: e.GetDropoff().GetLngE7()},
		RequestedAt: time.UnixMilli(e.GetRequestedAtMs()).UTC(), EstEarningsSen: e.GetEstDriverEarningsSen(),
		DistanceM: e.GetTripDistanceM(), DurationS: e.GetTripDurationS(), SurgeX10: int32(e.GetSurgeMultiplier()*10 + 0.5),
		PickupAreaName: e.GetPickupAreaName(), DropoffAreaName: e.GetDropoffAreaName()}
	if j.Type == "" {
		j.Type = "RIDE"
	}
	if e.GetRequestedAtMs() == 0 {
		j.RequestedAt = time.Now().UTC()
	}
	return j
}

// Jobs (group dispatch-jobs) handles dispatch.job.requested.v1. Its partitions are the
// dispatch regions: the job's state goes to the database, then the region's actor is
// told to reload it. The topic is also the region mailbox for offers closed or delivered
// on other pods. Every step is idempotent: rounds and states are checked.
func Jobs(svc *app.Service, regions *app.Regions) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		var jobID string
		switch kafkax.Header(r, kafkax.HeaderType) {
		case jobRequested:
			var e dispatchv1.JobRequested
			if err := decode(r, &e); err != nil {
				return err
			}
			if _, err := svc.JobRequested(ctx, Job(&e)); err != nil {
				return err
			}
			jobID = e.GetJobId()
		case jobCancelled:
			var e dispatchv1.JobCancelled
			if err := decode(r, &e); err != nil {
				return err
			}
			if _, err := svc.JobCancelled(ctx, e.GetJobId(), e.GetSearchRound()); err != nil {
				return err
			}
			jobID = e.GetJobId()
		case offerClosed:
			var e dispatchv1.OfferClosed
			if err := decode(r, &e); err != nil {
				return err
			}
			jobID = e.GetJobId()
		case offerDelivered:
			var e dispatchv1.OfferDelivered
			if err := decode(r, &e); err != nil {
				return err
			}
			jobID = e.GetJobId()
		default:
			return nil
		}
		return regions.Deliver(ctx, r.Partition, jobID)
	}
}

// Assignment keeps the region actors in step with the jobs consumer's partitions:
// pass its options to kafkax.NewConsumer. A revoked region's actor stops before the
// partition is released, so two pods never run one region.
func Assignment(ctx context.Context, regions *app.Regions) []kgo.Opt {
	parts := func(m map[string][]int32) []int32 { return m[app.TopicJobs] }
	return []kgo.Opt{
		kgo.OnPartitionsAssigned(func(_ context.Context, _ *kgo.Client, m map[string][]int32) {
			regions.Assigned(ctx, parts(m))
		}),
		kgo.OnPartitionsRevoked(func(rctx context.Context, _ *kgo.Client, m map[string][]int32) {
			regions.Revoked(rctx, parts(m))
		}),
		kgo.OnPartitionsLost(func(rctx context.Context, _ *kgo.Client, m map[string][]int32) {
			regions.Revoked(rctx, parts(m))
		}),
	}
}

// Acks (group dispatch-acks) handles device.delivery.acked.v1: an offer frame reached
// the driver's app, so its countdown starts (TSD §5.4).
func Acks(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		if kafkax.Header(r, kafkax.HeaderType) != deliveryAcked {
			return nil
		}
		var e devicev1.DeliveryAcked
		if err := decode(r, &e); err != nil {
			return err
		}
		if e.GetOfferId() == "" {
			return nil // not an offer frame
		}
		at := time.UnixMilli(e.GetDeliveredAtMs())
		if e.GetDeliveredAtMs() == 0 {
			at = r.Timestamp
		}
		err := svc.Delivered(ctx, e.GetOfferId(), e.GetUserId(), at)
		if apperr.KindOf(err) == apperr.Invalid {
			return nil // not an offer ID this service issued
		}
		return err
	}
}

// Drivers (group dispatch-drivers) handles supply.driver.status.v1: a driver who went
// offline or was suspended loses their open offer (TSD §5.5).
func Drivers(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		var driverID string
		typ := kafkax.Header(r, kafkax.HeaderType)
		switch typ {
		case driverWentOffline:
			var e supplyv1.DriverWentOffline
			if err := decode(r, &e); err != nil {
				return err
			}
			driverID = e.GetDriverId()
		case driverSuspended:
			var e supplyv1.DriverSuspended
			if err := decode(r, &e); err != nil {
				return err
			}
			driverID = e.GetDriverId()
		case driverDeactivated:
			var e supplyv1.DriverDeactivated
			if err := decode(r, &e); err != nil {
				return err
			}
			driverID = e.GetDriverId()
		default:
			return nil
		}
		if uuid.Validate(driverID) != nil {
			return nil //nolint:nilerr // not a driver this platform issued: nothing to clean up
		}
		return svc.DriverGone(ctx, driverID, typ)
	}
}

// Decisions publishes decision logs straight to Kafka, best-effort: the database copy
// serves ExplainJob, and a lost lake record costs analysis, not correctness (DSP-NFR-04).
type Decisions struct {
	Producer *kgo.Client
	Source   string
}

var _ app.Decisions = Decisions{}

var decisionType = typeOf(&dispatchv1.DecisionLogged{})

// Log implements app.Decisions.
func (d Decisions) Log(ctx context.Context, m *dispatchv1.DecisionLogged) {
	b, err := proto.Marshal(m)
	if err != nil {
		return
	}
	id, _ := uuid.NewV7()
	rec := &kgo.Record{Topic: app.TopicDecisions, Key: []byte(m.GetJobId()), Value: b, Partition: kafkax.AutoPartition}
	kafkax.SetCloudEvent(rec, id.String(), decisionType, d.Source, time.UnixMilli(m.GetAtMs()))
	kafkax.Inject(ctx, rec)
	d.Producer.Produce(context.WithoutCancel(ctx), rec, func(_ *kgo.Record, err error) {
		if err != nil {
			slog.WarnContext(ctx, "decision log not published", obs.TripID(m.GetJobId()), obs.Err(err))
		}
	})
}
