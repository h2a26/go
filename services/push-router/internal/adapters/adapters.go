// Package adapters connects push-router to Kafka, the gateway pods and notification.
package adapters

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/services/push-router/internal/router"
)

// TopicOutbound is what every service sends to apps through.
const TopicOutbound = "device.outbound.v1"

// Outbound decodes device.outbound.v1 records for the router.
func Outbound(r *router.Router) kafkax.Handler {
	return func(ctx context.Context, rec *kgo.Record) error {
		var m devicev1.OutboundMessage
		if err := proto.Unmarshal(rec.Value, &m); err != nil {
			return apperr.Wrap(apperr.Invalid, "", err) // poison: straight to the DLQ
		}
		return r.Route(ctx, &m)
	}
}

// Gateways dials gateway pods' internal API, one connection per pod address.
type Gateways struct {
	mu    sync.Mutex
	conns map[string]*grpc.ClientConn
}

var _ router.Gateways = (*Gateways)(nil)

func (g *Gateways) client(pod string) (devicev1.GatewayInternalServiceClient, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.conns == nil {
		g.conns = map[string]*grpc.ClientConn{}
	}
	c := g.conns[pod]
	if c == nil {
		var err error
		if c, err = grpcx.Dial(pod, grpcx.ClientOptions{Timeout: time.Second}); err != nil {
			return nil, err
		}
		g.conns[pod] = c
	}
	return devicev1.NewGatewayInternalServiceClient(c), nil
}

// Deliver implements router.Gateways.
func (g *Gateways) Deliver(ctx context.Context, pod string, ds []*devicev1.Delivery) ([]bool, error) {
	c, err := g.client(pod)
	if err != nil {
		return nil, err
	}
	res, err := c.Deliver(ctx, &devicev1.DeliverRequest{Deliveries: ds})
	if err != nil {
		return nil, grpcx.FromStatus(err)
	}
	return res.GetDelivered(), nil
}

// Close closes every connection.
func (g *Gateways) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	var errs []error
	for _, c := range g.conns {
		errs = append(errs, c.Close())
	}
	return errors.Join(errs...)
}

// LogWaker stands in for notification.SendWakeup until the notification service exists: it
// only logs the wake-up the user would get.
type LogWaker struct{}

// Wakeup implements router.Waker.
func (LogWaker) Wakeup(ctx context.Context, user, typ string, high bool) error {
	slog.InfoContext(ctx, "wake-up push (notification not built: logged only)", "user_id", user, "type", typ, "high_priority", high)
	return nil
}
