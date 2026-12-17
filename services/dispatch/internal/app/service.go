// Package app is dispatch's use cases: the any-pod operations (accept, decline, delivery
// acks, drivers leaving, job intake) and the region actor that matches and times offers
// (dispatch TSD §2, §5).
package app

import (
	"context"
	"github.com/h2a26/go/internal/params"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/dispatch/internal/domain"
)

// Topics (ADR-0003 names).
const (
	TopicJobs      = "dispatch.job.requested.v1"
	TopicOffers    = "dispatch.offer.lifecycle.v1"
	TopicDecisions = "dispatch.decision.logged.v1"
	TopicDevice    = "device.outbound.v1"
)

// Deps are the service's collaborators. Maps may be nil (straight-line ETAs).
type Deps struct {
	Store     Store
	Supply    Supply
	Maps      Maps
	Locks     Locks
	Timeouts  Timeouts
	Trips     Trips
	Drivers   Drivers
	Decisions Decisions
	// Blocks may be nil: no block filtering (tests).
	Blocks Blocks
	Clock  clock.Clock
	Params domain.Params
	// ParamSet, when set, is the parameter store (ADR-0018); Params is then unused.
	ParamSet *params.Set[domain.Params]
}

// Service is dispatch.
type Service struct {
	Deps
	m      metrics
	blocks blockCopies
}

type metrics struct {
	firstOffer, candidates      metric.Float64Histogram
	offers, fallback, repairs   metric.Int64Counter
	autoOffline, staleOwnership metric.Int64Counter
	blocksDown                  metric.Int64Counter
}

// New wires a service.
func New(d Deps) *Service {
	m := otel.Meter("github.com/h2a26/go/services/dispatch")
	s := &Service{Deps: d}
	s.m.firstOffer, _ = m.Float64Histogram("rh_dispatch_time_to_first_offer_seconds", metric.WithUnit("s"),
		metric.WithDescription("From the round's request to its first offer"),
		metric.WithExplicitBucketBoundaries(0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30, 60))
	s.m.candidates, _ = m.Float64Histogram("rh_dispatch_candidates_count", metric.WithDescription("Drivers found per search"),
		metric.WithExplicitBucketBoundaries(0, 1, 2, 5, 10, 20, 50))
	s.m.offers, _ = m.Int64Counter("rh_dispatch_offers_total", metric.WithDescription("Offers by outcome"))
	s.m.fallback, _ = m.Int64Counter("rh_dispatch_matrix_fallback_total", metric.WithDescription("Searches ranked on straight-line ETAs"))
	s.m.repairs, _ = m.Int64Counter("rh_dispatch_accepting_stuck_total", metric.WithDescription("ACCEPTING offers repaired from trip"))
	s.m.autoOffline, _ = m.Int64Counter("rh_dispatch_auto_offline_total", metric.WithDescription("Drivers set offline after consecutive timeouts"))
	s.m.staleOwnership, _ = m.Int64Counter("rh_dispatch_job_changed_under_actor_total",
		metric.WithDescription("Offers abandoned because the job changed between search and offer"))
	s.m.blocksDown, _ = m.Int64Counter("rh_dispatch_blocks_unavailable_total",
		metric.WithDescription("Searches by source of blocks when trust-safety did not answer in time: copy or none"))
	s.blocks.m = map[string]blockCopy{}
	return s
}

func (s *Service) now() time.Time { return s.Clock.Now().UTC() }

func (s *Service) outcome(ctx context.Context, o string) {
	s.m.offers.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", o)))
}

// lifecycle is an event on dispatch.offer.lifecycle.v1, keyed by job.
func lifecycle(jobID string, m proto.Message) Event {
	return Event{Topic: TopicOffers, Key: jobID, Payload: m}
}

// mailbox tells the job's region owner that an offer closed or was delivered: the job
// topic in the region's partition is the owner's mailbox, ordered with trip's job events.
func mailbox(o *domain.Offer, m proto.Message) Event {
	region := o.RegionID
	return Event{Topic: TopicJobs, Key: o.JobID, Partition: &region, Payload: m}
}

func closed(o *domain.Offer, outcome string) Event {
	return mailbox(o, &dispatchv1.OfferClosed{JobId: o.JobID, SearchRound: o.Round, OfferId: o.ID, DriverId: o.DriverID,
		Outcome: outcome, RegionId: o.RegionID})
}

// toDriver is a must-see frame for the driver's app (gateway TSD §4.1), carrying the
// trace context so the driver's answer continues the booking trace.
func toDriver(ctx context.Context, driverID, typ string, payload proto.Message, now, expires time.Time) Event {
	return toDriverRaw(ctx, driverID, typ, mustMarshal(payload), now, expires)
}

func toDriverRaw(ctx context.Context, driverID, typ string, b []byte, now, expires time.Time) Event {
	id, _ := uuid.NewV7()
	return Event{Topic: TopicDevice, Key: driverID, Payload: &devicev1.OutboundMessage{
		UserId: driverID, MustSee: true,
		Envelope: &devicev1.DeviceEnvelope{MsgId: id.String(), Type: typ, ServerTimeMs: now.UnixMilli(),
			ExpiresAtMs: expires.UnixMilli(), RequiresAck: true, Payload: b, Traceparent: obs.Traceparent(ctx)},
	}}
}

// withdrawn closes an open offer on the driver's screen and in the lifecycle.
func (s *Service) withdrawn(ctx context.Context, o *domain.Offer, reason string, now time.Time) []Event {
	return []Event{
		lifecycle(o.JobID, &dispatchv1.OfferWithdrawn{OfferId: o.ID, JobId: o.JobID, SearchRound: o.Round, DriverId: o.DriverID,
			Reason: reason, AtMs: now.UnixMilli()}),
		toDriver(ctx, o.DriverID, "OfferWithdrawn", &devicev1.OfferWithdrawn{OfferId: o.ID, Reason: reason}, now, now.Add(time.Minute)),
	}
}

// release frees the driver's offered lock after the offer closed; a failure is harmless
// (the lock lapses after LockTTL), so it is logged, not returned.
func (s *Service) release(ctx context.Context, o *domain.Offer) {
	if err := s.Locks.Release(ctx, o.DriverID, o.LockVer); err != nil {
		slogWarn(ctx, "offer lock not released; it lapses by itself", o, err)
	}
}

// mustMarshal marshals a message built here; it cannot fail for these types.
func mustMarshal(m proto.Message) []byte {
	b, err := proto.Marshal(m)
	if err != nil {
		panic(err)
	}
	return b
}

// params is the active parameter set: the store's when there is one, else Params. Read
// it once per decision so the decision and the version it records agree.
func (s *Service) params() domain.Params {
	if s.ParamSet != nil {
		return s.ParamSet.Value()
	}
	return s.Params
}
