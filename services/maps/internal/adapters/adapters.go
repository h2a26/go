// Package adapters connects the maps app to Kafka (TraceMatched) and valkey-edge (the
// route cache).
package adapters

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/valkey-io/valkey-go"
	"google.golang.org/protobuf/proto"

	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/maps/internal/app"
)

// TopicTraceMatched is maps' own topic (maps TSD §4).
const TopicTraceMatched = "maps.trace.matched.v1"

// Events produces straight to Kafka: TraceMatched is traffic input, so a lost one costs
// a sample, not money; there is no outbox (TSD §5.4 step 5).
type Events struct {
	Producer *kgo.Client
	Source   string
	failures atomic.Int64
}

var _ app.Events = (*Events)(nil)

// TraceMatched implements app.Events.
func (e *Events) TraceMatched(ctx context.Context, m *mapsv1.TraceMatched) {
	b, err := proto.Marshal(m)
	if err != nil {
		return
	}
	rec := &kgo.Record{Topic: TopicTraceMatched, Key: []byte(m.GetTripId()), Value: b, Partition: kafkax.AutoPartition}
	kafkax.SetCloudEvent(rec, uuid.NewString(), string(proto.MessageName(m)), e.Source, time.UnixMilli(m.GetMatchedAtMs()))
	kafkax.Inject(ctx, rec)
	e.Producer.Produce(context.WithoutCancel(ctx), rec, func(_ *kgo.Record, err error) {
		if err != nil && e.failures.Add(1)%100 == 1 {
			slog.WarnContext(ctx, "TraceMatched not sent", obs.TripID(m.GetTripId()), "failures", e.failures.Load(), obs.Err(err))
		}
	})
}

// Cache is the rt:* route cache in valkey-edge.
type Cache struct{ Client valkey.Client }

var _ app.RouteCache = Cache{}

// Get implements app.RouteCache.
func (c Cache) Get(ctx context.Context, key string) ([]byte, bool, error) {
	b, err := c.Client.Do(ctx, c.Client.B().Get().Key(key).Build()).AsBytes()
	if valkey.IsValkeyNil(err) {
		return nil, false, nil
	}
	return b, err == nil, err
}

// Put implements app.RouteCache.
func (c Cache) Put(ctx context.Context, key string, v []byte, ttl time.Duration) error {
	return c.Client.Do(ctx, c.Client.B().Set().Key(key).Value(valkey.BinaryString(v)).Px(ttl).Build()).Error()
}
