package platform

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/tools/fleetsim/engine"
	"github.com/h2a26/go/tools/internal/geo"
)

// FromEnvelope turns a device envelope for userID into an engine event. Offers and
// withdrawals count only on driver copies; trip updates only on rider copies, so each
// update is counted once.
func FromEnvelope(userID string, env *devicev1.DeviceEnvelope) (engine.PlatformEvent, bool) {
	driver := strings.HasPrefix(userID, "drv-")
	switch env.GetType() {
	case "OfferCreated":
		var o devicev1.OfferCreated
		if !driver || proto.Unmarshal(env.GetPayload(), &o) != nil {
			return engine.PlatformEvent{}, false
		}
		ev := engine.PlatformEvent{Kind: engine.EvOfferCreated, OfferID: o.GetOfferId(), TripID: o.GetTripId(), DriverID: userID,
			Pickup: geo.FromE7(o.GetPickupLatE7(), o.GetPickupLngE7()), EtaS: float64(o.GetPickupEtaS())}
		if ms := o.GetHardCapAtMs(); ms > 0 {
			ev.HardCap = time.UnixMilli(ms)
		}
		return ev, true
	case "OfferWithdrawn":
		var o devicev1.OfferWithdrawn
		if !driver || proto.Unmarshal(env.GetPayload(), &o) != nil {
			return engine.PlatformEvent{}, false
		}
		return engine.PlatformEvent{Kind: engine.EvOfferWithdrawn, OfferID: o.GetOfferId(), DriverID: userID}, true
	case "TripUpdated":
		var t tripv1.TripUpdated
		if driver || proto.Unmarshal(env.GetPayload(), &t) != nil {
			return engine.PlatformEvent{}, false
		}
		return engine.PlatformEvent{Kind: engine.EvTripUpdated, TripID: t.GetTripId(), State: t.GetState(), DriverID: t.GetDriverId()}, true
	}
	return engine.PlatformEvent{}, false
}

// ChanSource reads outbound messages from a channel (the fake platform's output).
type ChanSource struct {
	C chan *devicev1.OutboundMessage
}

// NewChanSource returns a source with a buffered channel.
func NewChanSource() *ChanSource { return &ChanSource{C: make(chan *devicev1.OutboundMessage, 1<<16)} }

// Publish is a non-blocking send, for the fake platform's Out hook.
func (c *ChanSource) Publish(m *devicev1.OutboundMessage) {
	select {
	case c.C <- m:
	default:
	}
}

// Start implements Source.
func (c *ChanSource) Start(ctx context.Context, emit func(engine.PlatformEvent)) error {
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case m := <-c.C:
				if ev, ok := FromEnvelope(m.GetUserId(), m.GetEnvelope()); ok {
					emit(ev)
				}
			}
		}
	}()
	return nil
}

// KafkaSource consumes device.outbound.v1 directly: the shortcut for large runs, which
// skips push-router and the gateways (spike S-04 §2). It reads every partition without
// a consumer group, so it takes nothing from push-router, joins no group and leaves no
// group behind on the cluster. It starts at the first record stamped after Start (less
// StartSkew), so offers produced while the client is still loading metadata are not lost.
type KafkaSource struct {
	Opts engine.KafkaOptions // Topic defaults to device.outbound.v1
	// StartSkew allows for producer clocks behind this host's (default 1 s). Records from
	// just before the run may arrive; offers for unknown drivers or trips are counted, not used.
	StartSkew time.Duration
}

// Start implements Source.
func (k *KafkaSource) Start(ctx context.Context, emit func(engine.PlatformEvent)) error {
	topic := k.Opts.Topic
	if topic == "" {
		topic = "device.outbound.v1"
	}
	skew := k.StartSkew
	if skew <= 0 {
		skew = time.Second
	}
	opts, err := engine.KafkaClientOpts(k.Opts)
	if err != nil {
		return err
	}
	from := time.Now().Add(-skew).UnixMilli()
	opts = append(opts, kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AfterMilli(from)), kgo.FetchMaxWait(100*time.Millisecond))
	cl, err := kgo.NewClient(opts...)
	if err != nil {
		return err
	}
	if err := cl.Ping(ctx); err != nil {
		cl.Close()
		return fmt.Errorf("kafka: %w", err)
	}
	go func() {
		defer cl.Close()
		for ctx.Err() == nil {
			fs := cl.PollFetches(ctx)
			fs.EachError(func(t string, p int32, err error) {
				if ctx.Err() == nil {
					logf("fetch %s/%d: %v", t, p, err)
				}
			})
			fs.EachRecord(func(r *kgo.Record) {
				var m devicev1.OutboundMessage
				if proto.Unmarshal(r.Value, &m) != nil {
					return
				}
				user := m.GetUserId()
				if user == "" {
					user = string(r.Key)
				}
				if ev, ok := FromEnvelope(user, m.GetEnvelope()); ok {
					emit(ev)
				}
			})
		}
	}()
	return nil
}
