// Package events handles the Kafka topics location consumes (TSD §4) and produces
// DriverPosition to riders.
package events

import (
	"context"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/driverstate"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/location/internal/app"
	"github.com/h2a26/go/services/location/internal/domain"
)

// Topics.
const (
	TopicPings         = "location.driver.ping.v1"
	TopicTripLifecycle = "trip.trip.lifecycle.v1"
	TopicSupplyStatus  = "supply.driver.status.v1"
	TopicDevice        = "device.outbound.v1"
)

func typeOf(m proto.Message) string { return string(m.ProtoReflect().Descriptor().FullName()) }

var (
	driverAssigned    = typeOf(&tripv1.DriverAssigned{})
	driverArrived     = typeOf(&tripv1.DriverArrived{})
	tripStarted       = typeOf(&tripv1.TripStarted{})
	tripCompleted     = typeOf(&tripv1.TripCompleted{})
	tripCancelled     = typeOf(&tripv1.TripCancelled{})
	driverUnassigned  = typeOf(&tripv1.DriverUnassigned{})
	driverWentOffline = typeOf(&supplyv1.DriverWentOffline{})
	outboundType      = typeOf(&devicev1.OutboundMessage{})
)

func decode(r *kgo.Record, m proto.Message) error {
	if err := proto.Unmarshal(r.Value, m); err != nil {
		return apperr.Wrap(apperr.Invalid, "", err) // poison: straight to the DLQ
	}
	return nil
}

// Ping decodes a LocationPing record. The gateway's receive time comes from the payload,
// or the gw_received_at header (gateway TSD §3.4).
func Ping(r *kgo.Record) (driverstate.Ping, error) {
	var m locationv1.LocationPing
	if err := decode(r, &m); err != nil {
		return driverstate.Ping{}, err
	}
	pt := m.GetPoint()
	rcv := m.GetGwReceivedAtMs()
	if rcv == 0 {
		rcv, _ = strconv.ParseInt(kafkax.Header(r, "gw_received_at"), 10, 64)
	}
	p := driverstate.Ping{DriverID: m.GetDriverId(), DeviceID: m.GetDeviceId(), Seq: pt.GetSeq(), LatE7: pt.GetLatE7(), LngE7: pt.GetLngE7(),
		AccuracyM: pt.GetAccuracyM(), HeadingDeg: pt.GetHeadingDeg(), SpeedDmps: pt.GetSpeedDmps(), Mock: pt.GetIsMock()}
	if rcv > 0 {
		p.Received = time.UnixMilli(rcv)
	}
	if ms := pt.GetRecordedAtMs(); ms > 0 {
		p.Recorded = time.UnixMilli(ms)
	}
	return p, nil
}

// Indexer (group loc-indexer) indexes each ping.
func Indexer(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		p, err := Ping(r)
		if err != nil {
			return err
		}
		return svc.IndexPing(ctx, p)
	}
}

// Tracer (group loc-trace) records traces and sends riders the driver's position.
func Tracer(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		p, err := Ping(r)
		if err != nil {
			return err
		}
		return svc.RecordTrace(ctx, p)
	}
}

// State (group loc-state) applies trip lifecycle and supply status events to driver
// state (TSD §5.4).
func State(svc *app.Service) kafkax.Handler {
	return func(ctx context.Context, r *kgo.Record) error {
		var e app.TripEvent
		switch kafkax.Header(r, kafkax.HeaderType) {
		case driverAssigned:
			var m tripv1.DriverAssigned
			if err := decode(r, &m); err != nil {
				return err
			}
			e = app.TripEvent{Phase: domain.PhaseAssigned, TripID: m.GetTripId(), DriverID: m.GetDriverId(), RiderID: m.GetRiderId(),
				Round: int(m.GetSearchRound())}
		case driverArrived:
			var m tripv1.DriverArrived
			if err := decode(r, &m); err != nil {
				return err
			}
			e = app.TripEvent{Phase: domain.PhaseArrived, TripID: m.GetTripId(), DriverID: m.GetDriverId()}
		case tripStarted:
			var m tripv1.TripStarted
			if err := decode(r, &m); err != nil {
				return err
			}
			e = app.TripEvent{Phase: domain.PhaseOnTrip, TripID: m.GetTripId(), DriverID: m.GetDriverId()}
		case tripCompleted:
			var m tripv1.TripCompleted
			if err := decode(r, &m); err != nil {
				return err
			}
			e = app.TripEvent{Phase: domain.PhaseEnded, TripID: m.GetTripId(), DriverID: m.GetDriverId(), FinalSeq: m.GetFinalSeq()}
		case tripCancelled:
			var m tripv1.TripCancelled
			if err := decode(r, &m); err != nil {
				return err
			}
			e = app.TripEvent{Phase: domain.PhaseEnded, TripID: m.GetTripId(), DriverID: m.GetDriverId()}
		case driverUnassigned: // the driver cancelled; the trip searches again without them
			var m tripv1.DriverUnassigned
			if err := decode(r, &m); err != nil {
				return err
			}
			e = app.TripEvent{Phase: domain.PhaseEnded, TripID: m.GetTripId(), DriverID: m.GetDriverId(), Round: int(m.GetSearchRound())}
		case driverWentOffline:
			var m supplyv1.DriverWentOffline
			if err := decode(r, &m); err != nil {
				return err
			}
			return svc.DriverWentOffline(ctx, m.GetDriverId())
		default:
			return nil
		}
		return svc.ApplyTripEvent(ctx, e)
	}
}

// Outbound produces DriverPosition envelopes to device.outbound.v1, key rider_id,
// directly rather than through an outbox (TSD §4): positions are best effort and the
// next one follows in 2 s.
type Outbound struct {
	Producer *kgo.Client
	Source   string
	failures atomic.Int64
}

var _ app.Outbound = (*Outbound)(nil)

// DriverPosition implements app.Outbound.
func (o *Outbound) DriverPosition(ctx context.Context, riderID, tripID string, p driverstate.Position, expires time.Time) {
	payload, _ := proto.Marshal(&devicev1.DriverPosition{TripId: tripID, LatE7: p.LatE7, LngE7: p.LngE7, HeadingDeg: p.HeadingDeg, AtMs: p.At.UnixMilli()})
	now := time.Now()
	id := uuid.NewString()
	msg, _ := proto.Marshal(&devicev1.OutboundMessage{UserId: riderID, CollapseKey: "pos:" + tripID, Envelope: &devicev1.DeviceEnvelope{
		MsgId: id, Type: "DriverPosition", ServerTimeMs: now.UnixMilli(), ExpiresAtMs: expires.UnixMilli(),
		Payload: payload, Traceparent: obs.Traceparent(ctx)}})
	rec := &kgo.Record{Topic: TopicDevice, Key: []byte(riderID), Value: msg, Partition: kafkax.AutoPartition}
	kafkax.SetCloudEvent(rec, id, outboundType, o.Source, now)
	kafkax.Inject(ctx, rec)
	o.Producer.Produce(context.WithoutCancel(ctx), rec, func(_ *kgo.Record, err error) {
		if err != nil && o.failures.Add(1)%100 == 1 { // log the 1st, 101st, ... failure
			slog.WarnContext(ctx, "driver position not sent", obs.TripID(tripID), "failures", o.failures.Load(), obs.Err(err))
		}
	})
}
