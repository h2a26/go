// Package adapters connects the gateway to Kafka (pings, delivery acks, session
// revocations), to the other gateway pods, and to the services Sync() reads.
package adapters

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	driversupplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	identityv1 "github.com/h2a26/go/gen/rh/identity/v1"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/device-gateway/internal/deviceapi"
	"github.com/h2a26/go/services/device-gateway/internal/hub"
)

// Topics.
const (
	TopicPings   = "location.driver.ping.v1"
	TopicAcks    = "device.delivery.acked.v1"
	TopicRevoked = "identity.session.revoked.v1"
)

func typeOf(m proto.Message) string { return string(m.ProtoReflect().Descriptor().FullName()) }

var (
	pingType    = typeOf(&locationv1.LocationPing{})
	ackType     = typeOf(&devicev1.DeliveryAcked{})
	revokedType = typeOf(&identityv1.SessionRevoked{})
)

// Producer produces the gateway's records synchronously: an answer to the app means the
// broker has them (gateway TSD §3.4 step 3).
type Producer struct {
	Client *kgo.Client
	Source string
}

var (
	_ deviceapi.Pings = Producer{}
	_ deviceapi.Acks  = Producer{}
)

func (p Producer) record(ctx context.Context, topic, key, typ string, m proto.Message, now time.Time) (*kgo.Record, error) {
	b, err := proto.Marshal(m)
	if err != nil {
		return nil, err
	}
	r := &kgo.Record{Topic: topic, Key: []byte(key), Value: b, Partition: kafkax.AutoPartition}
	kafkax.SetCloudEvent(r, uuid.NewString(), typ, p.Source, now)
	kafkax.Inject(ctx, r)
	return r, nil
}

// Produce implements deviceapi.Pings: the records of one driver keep their order (one key).
func (p Producer) Produce(ctx context.Context, pings []*locationv1.LocationPing) (int, error) {
	now := time.Now()
	recs := make([]*kgo.Record, 0, len(pings))
	for _, m := range pings {
		r, err := p.record(ctx, TopicPings, m.GetDriverId(), pingType, m, now)
		if err != nil {
			return 0, err
		}
		kafkax.SetHeader(r, "gw_received_at", strconv.FormatInt(m.GetGwReceivedAtMs(), 10))
		kafkax.SetHeader(r, "device_id", m.GetDeviceId())
		kafkax.SetHeader(r, "proto", m.GetProto())
		recs = append(recs, r)
	}
	res := p.Client.ProduceSync(ctx, recs...)
	for i, r := range res {
		if r.Err != nil {
			return i, r.Err
		}
	}
	return len(res), nil
}

// DeliveryAcked implements deviceapi.Acks.
func (p Producer) DeliveryAcked(ctx context.Context, a *devicev1.DeliveryAcked) error {
	r, err := p.record(ctx, TopicAcks, a.GetUserId(), ackType, a, time.Now())
	if err != nil {
		return err
	}
	return p.Client.ProduceSync(ctx, r).FirstErr()
}

// Revocations closes streams of revoked sessions (gateway TSD §3.2). Every pod reads the whole
// topic from its end without a consumer group, since each pod holds different streams.
func Revocations(ctx context.Context, cfg kafkax.Config, h *hub.Hub) error {
	opts, err := cfg.Opts(ctx)
	if err != nil {
		return err
	}
	cl, err := kgo.NewClient(append(opts, kgo.ConsumeTopics(TopicRevoked), kgo.ConsumeResetOffset(kgo.NewOffset().AtEnd()))...)
	if err != nil {
		return err
	}
	defer cl.Close()
	for {
		fs := cl.PollFetches(ctx)
		if ctx.Err() != nil {
			return nil
		}
		fs.EachError(func(t string, p int32, err error) {
			slog.WarnContext(ctx, "revocations fetch failed", "topic", t, "partition", p, obs.Err(err))
		})
		fs.EachRecord(func(r *kgo.Record) {
			if kafkax.Header(r, kafkax.HeaderType) != revokedType {
				return
			}
			var e identityv1.SessionRevoked
			if proto.Unmarshal(r.Value, &e) != nil {
				return
			}
			if h.Revoke(e.GetUserId(), e.GetSessionId()) {
				slog.InfoContext(kafkax.Extract(ctx, r), "stream closed: session revoked", "user_id", e.GetUserId())
			}
		})
	}
}

// Peers dials other gateway pods' internal API, one connection per pod address.
type Peers struct {
	mu    sync.Mutex
	conns map[string]*grpc.ClientConn
}

var _ deviceapi.Peers = (*Peers)(nil)

// Client returns the internal API of pod.
func (p *Peers) Client(pod string) (devicev1.GatewayInternalServiceClient, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conns == nil {
		p.conns = map[string]*grpc.ClientConn{}
	}
	c := p.conns[pod]
	if c == nil {
		var err error
		if c, err = grpcx.Dial(pod, grpcx.ClientOptions{Timeout: time.Second}); err != nil {
			return nil, err
		}
		p.conns[pod] = c
	}
	return devicev1.NewGatewayInternalServiceClient(c), nil
}

// Disconnect implements deviceapi.Peers.
func (p *Peers) Disconnect(ctx context.Context, pod, user string, epoch uint64) error {
	c, err := p.Client(pod)
	if err != nil {
		return err
	}
	_, err = c.Disconnect(ctx, &devicev1.DisconnectRequest{UserId: user, Epoch: epoch})
	return grpcx.FromStatus(err)
}

// Close closes every connection.
func (p *Peers) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	var errs []error
	for _, c := range p.conns {
		errs = append(errs, c.Close())
	}
	return errors.Join(errs...)
}

// Views reads trip, dispatch and driver-supply for Sync().
type Views struct {
	Trips  tripv1.TripServiceClient
	Offers dispatchv1.DispatchServiceClient
	Supply driversupplyv1.DriverSupplyServiceClient
}

var _ deviceapi.Views = Views{}

// ActiveTrip implements deviceapi.Views.
func (v Views) ActiveTrip(ctx context.Context, user string) (*devicev1.TripView, error) {
	r, err := v.Trips.GetActiveTrip(ctx, &tripv1.GetActiveTripRequest{UserId: user})
	if err != nil {
		return nil, grpcx.FromStatus(err)
	}
	if r.GetTrip() == nil {
		return nil, nil
	}
	return &devicev1.TripView{TripId: r.GetTrip().GetTripId(), State: r.GetTrip().GetState()}, nil
}

// ActiveOffer implements deviceapi.Views.
func (v Views) ActiveOffer(ctx context.Context, driver string) (*devicev1.ActiveOffer, error) {
	r, err := v.Offers.GetActiveOffer(ctx, &dispatchv1.GetActiveOfferRequest{DriverId: driver})
	if err != nil {
		return nil, grpcx.FromStatus(err)
	}
	if r.GetOffer() == nil {
		return nil, nil
	}
	return &devicev1.ActiveOffer{Offer: r.GetOffer(), RemainingMs: r.GetRemainingMs()}, nil
}

// Online implements deviceapi.Views.
func (v Views) Online(ctx context.Context, driver string) (bool, error) {
	r, err := v.Supply.GetOnlineStatus(ctx, &driversupplyv1.GetOnlineStatusRequest{DriverId: driver})
	if apperr.KindOf(grpcx.FromStatus(err)) == apperr.NotFound {
		return false, nil
	}
	if err != nil {
		return false, grpcx.FromStatus(err)
	}
	return r.GetOnline(), nil
}
