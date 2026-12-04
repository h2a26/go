// Package router is push-router's pipeline (gateway TSD §4.2): number each outbound envelope
// per user, keep it for replay, and hand it to the gateway pod holding the user's stream;
// users who cannot get it now get a wake-up push.
package router

import (
	"context"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/edge"
	"github.com/h2a26/go/internal/obs"
)

// Edge is valkey-edge (internal/edge.Store).
type Edge interface {
	NextSeq(ctx context.Context, user string) (uint64, error)
	AddInbox(ctx context.Context, user string, e *devicev1.DeviceEnvelope, collapseKey string) error
	SetLast(ctx context.Context, user, collapseKey string, e *devicev1.DeviceEnvelope) error
	Conn(ctx context.Context, user string) (edge.Conn, bool, error)
	InInbox(ctx context.Context, user, msgID string) (bool, error)
	WakeupAllowed(ctx context.Context, user string, every time.Duration) (bool, error)
}

// Gateways calls GatewayInternalService.Deliver on a pod; the result is index-aligned.
type Gateways interface {
	Deliver(ctx context.Context, pod string, ds []*devicev1.Delivery) ([]bool, error)
}

// Sender queues a delivery to a pod (Batcher).
type Sender interface {
	Send(ctx context.Context, pod string, d *devicev1.Delivery, done func(delivered bool))
}

// Waker sends a wake-up push through notification (notification.SendWakeup).
type Waker interface {
	Wakeup(ctx context.Context, user, typ string, high bool) error
}

const (
	// AckWait is how long a delivered must-see envelope may stay unacked before a wake-up.
	AckWait = 2 * time.Second
	// WakeEvery rate-limits wake-ups per user.
	WakeEvery = 10 * time.Second
)

// Router routes device.outbound.v1 messages.
type Router struct {
	edge   Edge
	sender Sender
	waker  Waker
	clock  clock.Clock
	// After schedules the ack check; tests replace it.
	After func(time.Duration, func())
	m     struct {
		messages, wakeups metric.Int64Counter
		delay             metric.Float64Histogram
	}
}

// New wires a router.
func New(e Edge, s Sender, w Waker, c clock.Clock) *Router {
	if c == nil {
		c = clock.System{}
	}
	r := &Router{edge: e, sender: s, waker: w, clock: c, After: func(d time.Duration, f func()) { time.AfterFunc(d, f) }}
	m := otel.Meter("github.com/h2a26/go/services/push-router")
	r.m.messages, _ = m.Int64Counter("rh_push_messages_total", metric.WithDescription("Outbound messages by type and outcome"))
	r.m.wakeups, _ = m.Int64Counter("rh_push_wakeups_total", metric.WithDescription("Wake-ups by type, reason and result"))
	r.m.delay, _ = m.Float64Histogram("rh_push_delivery_seconds", metric.WithUnit("s"),
		metric.WithDescription("From the producer's server_time to the gateway accepting the frame"),
		metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5))
	return r
}

func (r *Router) count(ctx context.Context, typ, outcome string) {
	r.m.messages.Add(ctx, 1, metric.WithAttributes(attribute.String("type", typ), attribute.String("outcome", outcome)))
}

// Route handles one message. It returns once the envelope is numbered and stored (steps 2–3),
// so the offset may be committed; delivery and wake-ups finish in the background.
func (r *Router) Route(ctx context.Context, m *devicev1.OutboundMessage) error {
	env := m.GetEnvelope()
	user := m.GetUserId()
	if user == "" || env.GetMsgId() == "" || env.GetType() == "" {
		return apperr.New(apperr.Invalid, "OUTBOUND_INVALID", "outbound message needs user_id, msg_id and type")
	}
	pol := PolicyFor(env.GetType())
	now := r.clock.Now()
	if env.GetServerTimeMs() == 0 {
		env.ServerTimeMs = now.UnixMilli()
	}
	if limit := env.GetServerTimeMs() + pol.TTL.Milliseconds(); env.GetExpiresAtMs() == 0 || env.GetExpiresAtMs() > limit {
		env.ExpiresAtMs = limit
	}
	if env.GetExpiresAtMs() <= now.UnixMilli() {
		r.count(ctx, env.GetType(), "expired")
		slog.DebugContext(ctx, "outbound message expired before routing", "type", env.GetType(), "user_id", user, "msg_id", env.GetMsgId())
		return nil
	}
	mustSee := m.GetMustSee() || pol.MustSee
	ck := m.GetCollapseKey()
	if ck == "" && pol.Collapse != nil {
		ck = pol.Collapse(env.GetPayload())
	}

	// A redelivered record gets a new seq; the app drops a msg_id it has seen.
	seq, err := r.edge.NextSeq(ctx, user)
	if err != nil {
		return apperr.Wrap(apperr.Unavailable, "", err)
	}
	env.Seq = seq
	switch {
	case mustSee:
		err = r.edge.AddInbox(ctx, user, env, ck)
	case ck != "":
		err = r.edge.SetLast(ctx, user, ck, env)
	}
	if err != nil {
		return apperr.Wrap(apperr.Unavailable, "", err)
	}

	log := slog.LevelInfo
	if !mustSee {
		log = slog.LevelDebug // DriverPosition every 2 s per rider
	}
	conn, ok, err := r.edge.Conn(ctx, user)
	if err != nil || !ok {
		reason := "not_connected"
		if err != nil {
			reason = "registry_unavailable" // treated as offline (TSD §5)
			slog.WarnContext(ctx, "connection registry read failed", "user_id", user, obs.Err(err))
		}
		r.count(ctx, env.GetType(), reason)
		slog.Log(ctx, log, "message stored; user not connected", "type", env.GetType(), "user_id", user, "seq", seq,
			"msg_id", env.GetMsgId(), "must_see", mustSee)
		r.wake(context.WithoutCancel(ctx), user, env, pol, reason)
		return nil
	}
	bg := context.WithoutCancel(ctx)
	r.sender.Send(bg, conn.Pod, &devicev1.Delivery{UserId: user, Epoch: conn.Epoch, Envelope: env}, func(delivered bool) {
		if !delivered {
			r.count(bg, env.GetType(), "not_delivered")
			slog.Log(bg, log, "message stored; delivery failed", "type", env.GetType(), "user_id", user, "seq", seq,
				"msg_id", env.GetMsgId(), "pod", conn.Pod)
			r.wake(bg, user, env, pol, "not_delivered")
			return
		}
		r.count(bg, env.GetType(), "delivered")
		r.m.delay.Record(bg, float64(r.clock.Now().UnixMilli()-env.GetServerTimeMs())/1000,
			metric.WithAttributes(attribute.String("type", env.GetType())))
		slog.Log(bg, log, "message delivered", "type", env.GetType(), "user_id", user, "seq", seq, "msg_id", env.GetMsgId(),
			"pod", conn.Pod)
		if mustSee && env.GetRequiresAck() && pol.Wake(env.GetPayload()) {
			r.After(AckWait, func() { r.checkAck(bg, user, env, pol) })
		}
	})
	return nil
}

// checkAck wakes the user when a delivered must-see envelope is still unacked: the frame may
// sit in a socket the OS froze.
func (r *Router) checkAck(ctx context.Context, user string, env *devicev1.DeviceEnvelope, pol Policy) {
	if r.clock.Now().UnixMilli() >= env.GetExpiresAtMs() {
		return
	}
	in, err := r.edge.InInbox(ctx, user, env.GetMsgId())
	if err != nil {
		slog.WarnContext(ctx, "inbox read failed", "user_id", user, obs.Err(err))
		return
	}
	if in {
		r.wake(ctx, user, env, pol, "unacked")
	}
}

func (r *Router) wake(ctx context.Context, user string, env *devicev1.DeviceEnvelope, pol Policy, reason string) {
	if pol.Wake == nil || !pol.Wake(env.GetPayload()) {
		return
	}
	result := "sent"
	defer func() {
		r.m.wakeups.Add(ctx, 1, metric.WithAttributes(attribute.String("type", env.GetType()), attribute.String("reason", reason),
			attribute.String("result", result)))
	}()
	ok, err := r.edge.WakeupAllowed(ctx, user, WakeEvery)
	switch {
	case err != nil:
		result = "error"
		slog.WarnContext(ctx, "wake-up rate limit unavailable", "user_id", user, obs.Err(err))
		return
	case !ok:
		result = "rate_limited"
		return
	}
	if err := r.waker.Wakeup(ctx, user, env.GetType(), pol.High); err != nil {
		result = "error"
		slog.WarnContext(ctx, "wake-up failed", "user_id", user, "type", env.GetType(), obs.Err(err))
	}
}
